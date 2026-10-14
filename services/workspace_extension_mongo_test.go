package services

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type extensionTestMemberships struct {
	mu          sync.Mutex
	memberships map[ExtensionScope]models.Membership
	busy        map[primitive.ObjectID]primitive.ObjectID
	fenceDenied bool
}

func (m *extensionTestMemberships) FindMembership(_ context.Context, w, u primitive.ObjectID) (models.Membership, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.memberships[ExtensionScope{w, u}]
	return row, ok, nil
}
func (m *extensionTestMemberships) AcquireBuildPublicationPolicy(_ context.Context, w, u, c primitive.ObjectID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.memberships[ExtensionScope{w, u}]
	if !ok || !row.Role.CanManageMembers() || row.AccessScope != nil || row.Status != models.MembershipStatusActive || !m.busy[w].IsZero() || m.fenceDenied {
		return repositories.ErrBuildPublicationConflict
	}
	m.busy[w] = c
	return nil
}
func (m *extensionTestMemberships) ReleaseBuildPublicationPolicy(_ context.Context, w, c primitive.ObjectID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.busy[w] == c {
		delete(m.busy, w)
	}
	return nil
}

func TestExtensionPolicyFenceRetainsAmbiguousOutcomes(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		cancel   bool
		outcome  error
		retained bool
	}{
		{"completed", false, nil, false},
		{"definitive CAS conflict", false, models.ErrExtensionConflict, false},
		{"cancelled", true, context.Canceled, true},
		{"disconnected write", false, errors.New("network outcome unknown"), true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			scope := ExtensionScope{primitive.NewObjectID(), primitive.NewObjectID()}
			m := &extensionTestMemberships{memberships: map[ExtensionScope]models.Membership{scope: {ID: primitive.NewObjectID(), WorkspaceID: scope.WorkspaceID, UserID: scope.UserID, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}}, busy: map[primitive.ObjectID]primitive.ObjectID{}}
			s := WorkspaceExtensionService{Memberships: m}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, release, err := s.begin(ctx, scope)
			require.NoError(t, err)
			if scenario.cancel {
				cancel()
			}
			release(scenario.outcome)
			require.Equal(t, scenario.retained, !m.busy[scope.WorkspaceID].IsZero())
		})
	}
}
func extensionMongo(t *testing.T) (*WorkspaceExtensionService, *mongo.Collection, *extensionTestMemberships, ExtensionScope, ExtensionScope) {
	t.Helper()
	uri := os.Getenv("EXTENSION_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set EXTENSION_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("extension_test_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	coll := db.Collection("user_plugins")
	a := ExtensionScope{primitive.NewObjectID(), primitive.NewObjectID()}
	b := ExtensionScope{primitive.NewObjectID(), a.UserID}
	m := &extensionTestMemberships{memberships: map[ExtensionScope]models.Membership{}, busy: map[primitive.ObjectID]primitive.ObjectID{}}
	for _, scope := range []ExtensionScope{a, b} {
		m.memberships[scope] = models.Membership{ID: primitive.NewObjectID(), WorkspaceID: scope.WorkspaceID, UserID: scope.UserID, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}
	}
	return &WorkspaceExtensionService{Store: repositories.NewWorkspaceExtensionRepository(t.Context(), coll), Memberships: m}, coll, m, a, b
}

func TestMongoExtensionsWorkspaceCASReplayAndHistoryNeverEvict(t *testing.T) {
	s, coll, _, a, b := extensionMongo(t)
	rows, err := s.List(t.Context(), a)
	require.NoError(t, err)
	require.Len(t, rows, len(models.BuiltInPlugins))
	for _, row := range rows {
		require.False(t, row.Enabled)
		require.Zero(t, row.Revision)
	}
	key := uuid.NewString()
	first, err := s.Set(t.Context(), a, "kubevirt", key, 0, true)
	require.NoError(t, err)
	require.True(t, first.Extension.Enabled)
	require.Equal(t, int64(1), first.Extension.Revision)
	_, err = s.Set(t.Context(), b, "kubevirt", uuid.NewString(), 0, false)
	require.NoError(t, err) // same creator, same plugin, independent workspace
	_, err = s.Set(t.Context(), a, "kubevirt", uuid.NewString(), 0, false)
	require.ErrorIs(t, err, models.ErrExtensionConflict)
	replayed, err := s.Set(t.Context(), a, "kubevirt", key, 0, true)
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, first.Extension, replayed.Extension)
	_, err = s.Set(t.Context(), a, "kubevirt", key, 1, false)
	require.ErrorIs(t, err, models.ErrExtensionConflict)
	for revision := int64(1); revision < 128; revision++ {
		_, err = s.Set(t.Context(), a, "kubevirt", uuid.NewString(), revision, revision%2 == 0)
		require.NoError(t, err)
	}
	_, err = s.Set(t.Context(), a, "kubevirt", uuid.NewString(), 128, true)
	require.ErrorIs(t, err, ErrExtensionHistoryFull)
	_, err = s.Set(t.Context(), a, "kubevirt", key, 128, true)
	require.ErrorIs(t, err, models.ErrExtensionConflict)
	replayed, err = s.Set(t.Context(), a, "kubevirt", key, 0, true)
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, int64(1), replayed.Extension.Revision)
	var persisted models.WorkspaceExtension
	require.NoError(t, coll.FindOne(t.Context(), bson.M{"workspace_id": a.WorkspaceID, "plugin_id": "kubevirt"}).Decode(&persisted))
	require.Len(t, persisted.Receipts, 128)
	require.Equal(t, int64(128), persisted.Revision)
}

func TestMongoExtensionsUpgradeAndAtomicOriginalOwnerMigration(t *testing.T) {
	s, coll, _, a, b := extensionMongo(t)
	// Reproduce the actual historical unique constraint and missing-workspace BSON.
	_, err := coll.Indexes().DropOne(t.Context(), "unique_legacy_extension")
	require.NoError(t, err)
	_, err = coll.Indexes().CreateOne(t.Context(), mongo.IndexModel{Keys: bson.D{{Key: "user_id", Value: 1}, {Key: "plugin_id", Value: 1}}, Options: options.Index().SetUnique(true).SetName("unique_user_plugin")})
	require.NoError(t, err)
	legacy, foreign, disabled, unknown := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	_, err = coll.InsertMany(t.Context(), []any{models.UserPlugin{ID: legacy, UserID: a.UserID, PluginID: "kubevirt", Status: models.PluginStatusEnabled, EnabledAt: time.Now().UTC()}, models.UserPlugin{ID: foreign, UserID: primitive.NewObjectID(), PluginID: "kubevirt", Status: models.PluginStatusEnabled}, models.UserPlugin{ID: disabled, UserID: a.UserID, PluginID: "istio", Status: models.PluginStatusDisabled}, models.UserPlugin{ID: unknown, UserID: a.UserID, PluginID: "unknown-extension", Status: models.PluginStatusDisabled}})
	require.NoError(t, err)
	s.Store = repositories.NewWorkspaceExtensionRepository(t.Context(), coll)
	legacyRows, err := s.Legacy(t.Context(), a)
	require.NoError(t, err)
	require.Len(t, legacyRows, 3)
	indexes, err := coll.Indexes().ListSpecifications(t.Context())
	require.NoError(t, err)
	for _, index := range indexes {
		require.NotEqual(t, "unique_user_plugin", index.Name)
	}
	_, err = s.Migrate(t.Context(), a, "kubevirt", uuid.NewString(), foreign, 0)
	require.ErrorIs(t, err, models.ErrExtensionNotFound)
	_, err = s.Migrate(t.Context(), a, "unknown-extension", uuid.NewString(), unknown, 0)
	require.ErrorIs(t, err, models.ErrExtensionNotFound)
	_, err = s.Migrate(t.Context(), a, "kubevirt", uuid.NewString(), legacy, 1)
	require.ErrorIs(t, err, models.ErrExtensionConflict)
	key := uuid.NewString()
	moved, err := s.Migrate(t.Context(), a, "kubevirt", key, legacy, 0)
	require.NoError(t, err)
	require.True(t, moved.Extension.Enabled)
	require.Equal(t, legacy.Hex(), moved.Extension.PreferenceID)
	_, err = s.Migrate(t.Context(), b, "kubevirt", uuid.NewString(), legacy, 0)
	require.ErrorIs(t, err, models.ErrExtensionNotFound)
	_, err = s.Set(t.Context(), a, "kubevirt", uuid.NewString(), 1, false)
	require.NoError(t, err)
	replay, err := s.Migrate(t.Context(), a, "kubevirt", key, legacy, 0)
	require.NoError(t, err)
	require.True(t, replay.Replayed)
	require.True(t, replay.Extension.Enabled)
	require.Equal(t, int64(1), replay.Extension.Revision)
	disabledMove, err := s.Migrate(t.Context(), a, "istio", uuid.NewString(), disabled, 0)
	require.NoError(t, err)
	require.False(t, disabledMove.Extension.Enabled)
	legacyRows, err = s.Legacy(t.Context(), a)
	require.NoError(t, err)
	require.Len(t, legacyRows, 1)
	require.Equal(t, unknown, legacyRows[0].ID)
	_, err = s.Set(t.Context(), b, "kubevirt", uuid.NewString(), 0, true)
	require.NoError(t, err)
	var original models.WorkspaceExtension
	require.NoError(t, coll.FindOne(t.Context(), bson.M{"_id": legacy}).Decode(&original))
	require.Equal(t, a.UserID, original.UserID)
	require.Equal(t, a.WorkspaceID, original.WorkspaceID)
	require.NotNil(t, original.MigrationReceipt)
}

func TestMongoExtensionsCurrentRoleFenceAndInitialCreationRace(t *testing.T) {
	s, coll, m, a, _ := extensionMongo(t)
	for _, role := range []models.MembershipRole{models.MembershipRoleViewer, models.MembershipRoleOperator, models.MembershipRoleMember} {
		member := m.memberships[a]
		member.Role = role
		m.memberships[a] = member
		_, err := s.List(t.Context(), a)
		require.NoError(t, err)
		_, err = s.Set(t.Context(), a, "kubevirt", uuid.NewString(), 0, true)
		require.ErrorIs(t, err, ErrExtensionForbidden)
		_, err = s.Legacy(t.Context(), a)
		require.ErrorIs(t, err, ErrExtensionForbidden)
	}
	member := m.memberships[a]
	member.Role = models.MembershipRoleAdmin
	member.AccessScope = &models.ResourceAccessScope{}
	m.memberships[a] = member
	_, err := s.List(t.Context(), a)
	require.ErrorIs(t, err, ErrExtensionForbidden)
	member.AccessScope = nil
	member.Status = models.MembershipStatusDisabled
	m.memberships[a] = member
	_, err = s.Set(t.Context(), a, "kubevirt", uuid.NewString(), 0, true)
	require.ErrorIs(t, err, ErrExtensionForbidden)
	member.Status = models.MembershipStatusActive
	m.memberships[a] = member
	m.fenceDenied = true
	_, err = s.Set(t.Context(), a, "kubevirt", uuid.NewString(), 0, true)
	require.ErrorIs(t, err, models.ErrExtensionConflict)
	count, err := coll.CountDocuments(t.Context(), bson.M{})
	require.NoError(t, err)
	require.Zero(t, count)
	m.fenceDenied = false
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Set(t.Context(), a, "kubevirt", uuid.NewString(), 0, true)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		} else {
			require.True(t, errors.Is(err, models.ErrExtensionConflict))
		}
	}
	require.Equal(t, 1, success)
}

func TestMongoExtensionsDuplicateIndexAndMalformedRowsFailClosed(t *testing.T) {
	s, coll, _, a, _ := extensionMongo(t)
	_, err := coll.Indexes().DropOne(t.Context(), "unique_workspace_extension")
	require.NoError(t, err)
	for range 2 {
		_, err = coll.InsertOne(t.Context(), models.WorkspaceExtension{ID: primitive.NewObjectID(), WorkspaceID: a.WorkspaceID, UserID: a.UserID, PluginID: "kubevirt", Status: models.PluginStatusEnabled, Revision: 1})
		require.NoError(t, err)
	}
	s.Store = repositories.NewWorkspaceExtensionRepository(t.Context(), coll)
	_, err = s.List(t.Context(), a)
	require.ErrorIs(t, err, models.ErrExtensionUnavailable)
	_, err = s.Set(t.Context(), a, "kubevirt", uuid.NewString(), 1, false)
	require.ErrorIs(t, err, models.ErrExtensionUnavailable)
}

func TestMongoExtensionsConcurrentMigrationClaimsOneWorkspace(t *testing.T) {
	s, coll, _, a, b := extensionMongo(t)
	legacy := primitive.NewObjectID()
	_, err := coll.InsertOne(t.Context(), bson.M{"_id": legacy, "user_id": a.UserID, "workspace_id": primitive.NilObjectID, "plugin_id": "kubevirt", "status": models.PluginStatusEnabled})
	require.NoError(t, err)
	var wg sync.WaitGroup
	outcomes := make(chan error, 2)
	for _, scope := range []ExtensionScope{a, b} {
		wg.Add(1)
		go func(scope ExtensionScope) {
			defer wg.Done()
			_, err := s.Migrate(t.Context(), scope, "kubevirt", uuid.NewString(), legacy, 0)
			outcomes <- err
		}(scope)
	}
	wg.Wait()
	close(outcomes)
	succeeded := 0
	for err := range outcomes {
		if err == nil {
			succeeded++
		} else {
			require.True(t, errors.Is(err, models.ErrExtensionConflict) || errors.Is(err, models.ErrExtensionNotFound))
		}
	}
	require.Equal(t, 1, succeeded)
	var row models.WorkspaceExtension
	require.NoError(t, coll.FindOne(t.Context(), bson.M{"_id": legacy}).Decode(&row))
	require.True(t, row.WorkspaceID == a.WorkspaceID || row.WorkspaceID == b.WorkspaceID)
	require.Equal(t, a.UserID, row.UserID)
	require.NotNil(t, row.MigrationReceipt)
	for _, scope := range []ExtensionScope{a, b} {
		rows, err := s.Legacy(t.Context(), scope)
		require.NoError(t, err)
		require.Empty(t, rows)
	}
}

func TestMongoExtensionsOccupiedTargetsOversizedAndMalformedOwners(t *testing.T) {
	s, coll, _, a, _ := extensionMongo(t)
	legacy, malformed := primitive.NewObjectID(), primitive.NewObjectID()
	_, err := coll.InsertMany(t.Context(), []any{bson.M{"_id": legacy, "user_id": a.UserID, "workspace_id": primitive.NilObjectID, "plugin_id": "kubevirt", "status": "enabled"}, bson.M{"_id": malformed, "user_id": a.UserID, "workspace_id": nil, "plugin_id": "istio", "status": "enabled"}})
	require.NoError(t, err)
	_, err = s.Set(t.Context(), a, "kubevirt", uuid.NewString(), 0, false)
	require.NoError(t, err)
	_, err = s.Migrate(t.Context(), a, "kubevirt", uuid.NewString(), legacy, 0)
	require.ErrorIs(t, err, models.ErrExtensionConflict)
	_, err = s.Migrate(t.Context(), a, "istio", uuid.NewString(), malformed, 0)
	require.ErrorIs(t, err, models.ErrExtensionConflict)
	_, err = coll.InsertOne(t.Context(), bson.M{"_id": primitive.NewObjectID(), "user_id": a.UserID, "workspace_id": a.WorkspaceID, "plugin_id": "istio", "status": "enabled", "revision": 1, "unknown_huge_field": strings.Repeat("x", 65536)})
	require.NoError(t, err)
	_, err = s.List(t.Context(), a)
	require.ErrorIs(t, err, models.ErrExtensionUnavailable)
	_, err = s.Set(t.Context(), a, "istio", uuid.NewString(), 0, true)
	require.ErrorIs(t, err, models.ErrExtensionConflict)
	_, err = coll.DeleteOne(t.Context(), bson.M{"workspace_id": a.WorkspaceID, "plugin_id": "istio"})
	require.NoError(t, err)
	_, err = coll.UpdateOne(t.Context(), bson.M{"workspace_id": a.WorkspaceID, "plugin_id": "kubevirt"}, bson.M{"$set": bson.M{"revision": 0}})
	require.NoError(t, err)
	_, err = s.List(t.Context(), a)
	require.ErrorIs(t, err, models.ErrExtensionUnavailable)
	_, err = s.Set(t.Context(), a, "kubevirt", uuid.NewString(), 0, true)
	require.ErrorIs(t, err, models.ErrExtensionUnavailable)
}
