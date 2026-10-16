package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/utils/config"
	"github.com/google/uuid"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type credentialFixture struct {
	service *WorkspaceCredentialService
	db      *mongo.Database
	actor   importTestAccess
	members *repositories.WorkspaceRepository
	member  models.Membership
}

func credentialMongoFixture(t *testing.T, kind string) credentialFixture {
	t.Helper()
	uri := os.Getenv("REGISTRY_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set REGISTRY_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(t.Context(), nil))
	db := client.Database("credential_test_" + primitive.NewObjectID().Hex())
	previous := database.WorkspaceColl
	database.WorkspaceColl = db.Collection("workspaces")
	t.Cleanup(func() {
		database.WorkspaceColl = previous
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(cleanup)
		_ = client.Disconnect(cleanup)
	})
	a := importTestAccess{w: primitive.NewObjectID(), u: primitive.NewObjectID(), role: models.MembershipRoleOwner}
	m := models.Membership{ID: primitive.NewObjectID(), WorkspaceID: a.w, UserID: a.u, Role: a.role, Status: models.MembershipStatusActive}
	members := repositories.NewWorkspaceRepository()
	require.NoError(t, members.Create(t.Context(), &models.Workspace{ID: a.w, Memberships: []models.Membership{m}, OwnerCount: 1, CreatedBy: a.u}))
	cipher := notificationTestCipher(t)
	collection := "registries"
	if kind == CredentialNotification {
		collection = "notification_channels"
	}
	s := &WorkspaceCredentialService{Kind: kind, Collection: db.Collection(collection), Memberships: members, Cipher: cipher, Decryptor: cipher, ProbeRegistry: probeWorkspaceRegistry, SendChannel: (&AlertService{}).dispatchToChannel}
	return credentialFixture{s, db, a, members, m}
}

func credentialTestPayload(kind, origin string) any {
	if kind == CredentialRegistry {
		return workspaceRegistryRequest(origin)
	}
	return notificationFixtureRequest(origin)
}

func credentialTestMetadata(t *testing.T, result map[string]any, kind string) map[string]any {
	t.Helper()
	key := "registry"
	if kind == CredentialNotification {
		key = "channel"
	}
	encoded, err := json.Marshal(result[key])
	require.NoError(t, err)
	var metadata map[string]any
	require.NoError(t, json.Unmarshal(encoded, &metadata))
	return metadata
}

func credentialTestCreate(t *testing.T, f credentialFixture, origin string) (primitive.ObjectID, map[string]any) {
	t.Helper()
	out, replay, err := f.service.Create(t.Context(), f.actor, uuid.NewString(), 0, credentialTestPayload(f.service.Kind, origin))
	require.NoError(t, err)
	require.False(t, replay)
	metadata := credentialTestMetadata(t, out, f.service.Kind)
	id, err := primitive.ObjectIDFromHex(metadata["id"].(string))
	require.NoError(t, err)
	return id, metadata
}

func credentialSetOrigins(t *testing.T, origin string) {
	t.Helper()
	t.Setenv("REGISTRY_ALLOWED_ORIGINS", origin)
	t.Setenv("NOTIFICATION_ALLOWED_ORIGINS", origin)
}

func TestCredentialManagementRetirementHasNoCollaboratorEffects(t *testing.T) {
	ctx := t.Context()
	registry := &WorkspaceRegistryService{}
	channel := &NotificationChannelService{}
	scope := models.RegistryScope{WorkspaceID: primitive.NewObjectID(), UserID: primitive.NewObjectID()}
	id := primitive.NewObjectID()
	_, err := registry.List(ctx, scope)
	require.ErrorIs(t, err, ErrCredentialManagementRetired)
	_, err = registry.Get(ctx, scope, id)
	require.ErrorIs(t, err, ErrCredentialManagementRetired)
	_, err = registry.Create(ctx, scope, "", WorkspaceRegistryRequest{})
	require.ErrorIs(t, err, ErrCredentialManagementRetired)
	_, err = registry.Update(ctx, scope, id, 1, WorkspaceRegistryRequest{})
	require.ErrorIs(t, err, ErrCredentialManagementRetired)
	_, err = registry.Migrate(ctx, scope, id, 1, WorkspaceRegistryRequest{})
	require.ErrorIs(t, err, ErrCredentialManagementRetired)
	require.ErrorIs(t, registry.Revoke(ctx, scope, id, 1), ErrCredentialManagementRetired)
	require.ErrorIs(t, registry.Test(ctx, scope, id, 1, ""), ErrCredentialManagementRetired)
	cs := NotificationChannelScope{WorkspaceID: scope.WorkspaceID, UserID: scope.UserID}
	_, err = channel.Get(ctx, cs, id)
	require.ErrorIs(t, err, ErrCredentialManagementRetired)
	_, err = channel.List(ctx, cs)
	require.ErrorIs(t, err, ErrCredentialManagementRetired)
	_, err = channel.Create(ctx, cs, "", NotificationChannelRequest{})
	require.ErrorIs(t, err, ErrCredentialManagementRetired)
	_, err = channel.Update(ctx, cs, id, 1, NotificationChannelRequest{})
	require.ErrorIs(t, err, ErrCredentialManagementRetired)
	_, err = channel.Migrate(ctx, cs, id, 1, NotificationChannelRequest{})
	require.ErrorIs(t, err, ErrCredentialManagementRetired)
	require.ErrorIs(t, channel.Revoke(ctx, cs, id, 1), ErrCredentialManagementRetired)
	require.ErrorIs(t, channel.Test(ctx, cs, id, 1, ""), ErrCredentialManagementRetired)
	require.ErrorIs(t, channel.deliver(ctx, cs, id, 1, "", nil), ErrCredentialManagementRetired)
}

func TestMongoCredentialPermanentCreateRotationRevocationReplayAndEncryption(t *testing.T) {
	for _, kind := range []string{CredentialRegistry, CredentialNotification} {
		t.Run(kind, func(t *testing.T) {
			f := credentialMongoFixture(t, kind)
			origin := "http://127.0.0.1:12345"
			credentialSetOrigins(t, origin)
			key, request := uuid.NewString(), credentialTestPayload(kind, origin)
			first, replay, err := f.service.Create(t.Context(), f.actor, key, 0, request)
			require.NoError(t, err)
			require.False(t, replay)
			metadata := credentialTestMetadata(t, first, kind)
			id, err := primitive.ObjectIDFromHex(metadata["id"].(string))
			require.NoError(t, err)
			raw, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
			require.NoError(t, err)
			for _, secret := range []string{"private-registry-user", "private-registry-token", "fixture-secret", "secret-path", "Authorization"} {
				require.NotContains(t, string(raw), secret)
			}
			copyService := *f.service
			again, replay, err := copyService.Create(t.Context(), f.actor, key, 0, request)
			require.NoError(t, err)
			require.True(t, replay)
			firstJSON, _ := json.Marshal(first)
			againJSON, _ := json.Marshal(again)
			require.JSONEq(t, string(firstJSON), string(againJSON))
			bad := credentialTestPayload(kind, origin)
			if kind == CredentialRegistry {
				r := bad.(WorkspaceRegistryRequest)
				r.Credentials.Password = "different-secret"
				bad = r
			} else {
				r := bad.(NotificationChannelRequest)
				r.Config["headers"] = map[string]interface{}{"Authorization": "different-secret"}
				bad = r
			}
			_, _, err = copyService.Create(t.Context(), f.actor, key, 0, bad)
			require.ErrorIs(t, err, ErrCredentialConflict)
			rotateKey := uuid.NewString()
			rotated, replay, err := f.service.Mutate(t.Context(), f.actor, id, 1, rotateKey, "replace", bad)
			require.NoError(t, err)
			require.False(t, replay)
			require.Equal(t, float64(2), credentialTestMetadata(t, rotated, kind)["revision"])
			again, replay, err = copyService.Mutate(t.Context(), f.actor, id, 1, rotateKey, "replace", bad)
			require.NoError(t, err)
			require.True(t, replay)
			rotatedJSON, _ := json.Marshal(rotated)
			againJSON, _ = json.Marshal(again)
			require.JSONEq(t, string(rotatedJSON), string(againJSON))
			_, _, err = copyService.Mutate(t.Context(), f.actor, id, 1, uuid.NewString(), "replace", request)
			require.ErrorIs(t, err, ErrCredentialConflict)
			revokeKey := uuid.NewString()
			revoked, replay, err := f.service.Mutate(t.Context(), f.actor, id, 2, revokeKey, "revoke", nil)
			require.NoError(t, err)
			require.False(t, replay)
			revokedMetadata := credentialTestMetadata(t, revoked, kind)
			require.Equal(t, false, revokedMetadata["credentialsConfigured"])
			require.NotEmpty(t, revokedMetadata["revokedAt"])
			_, replay, err = copyService.Mutate(t.Context(), f.actor, id, 2, revokeKey, "revoke", nil)
			require.NoError(t, err)
			require.True(t, replay)
			_, replay, err = copyService.Create(t.Context(), f.actor, key, 0, request)
			require.NoError(t, err)
			require.True(t, replay)
			_, _, err = copyService.Mutate(t.Context(), f.actor, id, 3, uuid.NewString(), "replace", request)
			require.ErrorIs(t, err, ErrCredentialConflict)
			var stored models.WorkspaceCredentialDocument
			require.NoError(t, f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Decode(&stored))
			require.Empty(t, stored.EncryptedConfig)
			require.Len(t, stored.Receipts, 3)
			_, err = f.service.Get(t.Context(), importTestAccess{w: primitive.NewObjectID(), u: f.actor.u, role: f.actor.role}, id)
			require.ErrorIs(t, err, ErrCredentialAuthorization)
			_, _, err = f.service.Create(t.Context(), f.actor, uuid.Nil.String(), 0, request)
			require.ErrorIs(t, err, ErrCredentialInvalid)
		})
	}
}

func TestMongoCredentialCurrentRoleScopeAndMembershipRevisionAreServiceBoundaries(t *testing.T) {
	f := credentialMongoFixture(t, CredentialRegistry)
	credentialSetOrigins(t, "http://127.0.0.1:12345")
	id, _ := credentialTestCreate(t, f, "http://127.0.0.1:12345")
	for _, role := range []models.MembershipRole{models.MembershipRoleOwner, models.MembershipRoleAdmin, models.MembershipRoleOperator, models.MembershipRoleMember, models.MembershipRoleViewer} {
		t.Run(string(role), func(t *testing.T) {
			_, err := f.db.Collection("workspaces").UpdateOne(t.Context(), bson.M{"_id": f.actor.w}, bson.M{"$set": bson.M{"memberships.0.role": role, "memberships.0.access_scope": nil}})
			require.NoError(t, err)
			a := f.actor
			a.role = role
			_, err = f.service.Get(t.Context(), a, id)
			if role.CanManageMembers() {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrCredentialAuthorization)
			}
			_, err = f.service.List(t.Context(), a, 20, "", true)
			require.NoError(t, err, "original-owner legacy inventory is independently authorized")
		})
	}
	_, err := f.db.Collection("workspaces").UpdateOne(t.Context(), bson.M{"_id": f.actor.w}, bson.M{"$set": bson.M{"memberships.0.role": models.MembershipRoleOwner, "memberships.0.access_scope_revision": int64(1), "memberships.0.access_scope": &models.ResourceAccessScope{}}})
	require.NoError(t, err)
	_, err = f.service.Get(t.Context(), f.actor, id)
	require.ErrorIs(t, err, ErrCredentialAuthorization)
	a := f.actor
	a.rev = 1
	a.scope = &models.ResourceAccessScope{}
	_, err = f.service.List(t.Context(), a, 20, "", true)
	require.ErrorIs(t, err, ErrCredentialAuthorization)
	_, err = f.db.Collection("workspaces").UpdateOne(t.Context(), bson.M{"_id": f.actor.w}, bson.M{"$set": bson.M{"memberships.0.access_scope": nil}})
	require.NoError(t, err)
	_, err = f.service.Get(t.Context(), f.actor, id)
	require.ErrorIs(t, err, ErrCredentialAuthorization)
	a.scope = nil
	_, err = f.service.Get(t.Context(), a, id)
	require.NoError(t, err)
}

func TestMongoCredentialCatalogValidatesLookaheadAndBindsSignedCursors(t *testing.T) {
	f := credentialMongoFixture(t, CredentialRegistry)
	credentialSetOrigins(t, "http://127.0.0.1:12345")
	t.Setenv("KUBEORCH_JWT_SECRET", strings.Repeat("c", 32))
	// The config override is restored by the existing config-test helper.
	oldSecret := config.GetJWTSecret()
	viper.Set("JWT_SECRET", strings.Repeat("c", 32))
	t.Cleanup(func() { viper.Set("JWT_SECRET", oldSecret) })
	for range 3 {
		credentialTestCreate(t, f, "http://127.0.0.1:12345")
	}
	first, err := f.service.List(t.Context(), f.actor, 1, "", false)
	require.NoError(t, err)
	page := first["pageInfo"].(models.PageInfo)
	require.True(t, page.HasMore)
	require.NotNil(t, page.NextCursor)
	_, err = f.service.List(t.Context(), f.actor, 2, *page.NextCursor, false)
	require.ErrorIs(t, err, ErrCredentialInvalid)
	_, err = f.service.List(t.Context(), f.actor, 1, *page.NextCursor, true)
	require.ErrorIs(t, err, ErrCredentialInvalid)
	second, err := f.service.List(t.Context(), f.actor, 1, *page.NextCursor, false)
	require.NoError(t, err)
	items := second["registries"].([]any)
	require.Len(t, items, 1)
	var rows []models.WorkspaceCredentialDocument
	cur, err := f.service.Collection.Find(t.Context(), bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	require.NoError(t, err)
	require.NoError(t, cur.All(t.Context(), &rows))
	_ = cur.Close(t.Context())
	_, err = f.service.Collection.UpdateOne(t.Context(), bson.M{"_id": rows[1].ID}, bson.M{"$set": bson.M{"credential_receipts.0.encrypted_result": "broken"}})
	require.NoError(t, err)
	_, err = f.service.List(t.Context(), f.actor, 1, "", false)
	require.ErrorIs(t, err, ErrCredentialUnavailable, "invalid lookahead cannot authorize page metadata or cursor")
}

func TestMongoCredentialManualAttemptReplaysOnceAndQuarantinesUnknown(t *testing.T) {
	for _, kind := range []string{CredentialRegistry, CredentialNotification} {
		t.Run(kind, func(t *testing.T) {
			f := credentialMongoFixture(t, kind)
			var calls atomic.Int64
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if kind == CredentialRegistry {
					if _, _, ok := r.BasicAuth(); !ok {
						w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
						w.WriteHeader(401)
						return
					}
				}
				calls.Add(1)
				if kind == CredentialRegistry {
					w.WriteHeader(http.StatusOK)
				} else {
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer receiver.Close()
			credentialSetOrigins(t, receiver.URL)
			id, _ := credentialTestCreate(t, f, receiver.URL)
			key := uuid.NewString()
			out, replay, err := f.service.Mutate(t.Context(), f.actor, id, 1, key, "test", nil)
			require.NoError(t, err)
			require.False(t, replay)
			require.Equal(t, "succeeded", out["attempt"].(models.CredentialAttempt).Status)
			_, replay, err = f.service.Mutate(t.Context(), f.actor, id, 1, key, "test", nil)
			require.NoError(t, err)
			require.True(t, replay)
			require.EqualValues(t, 1, calls.Load())
			if kind == CredentialRegistry {
				f.service.ProbeRegistry = func(context.Context, models.WorkspaceRegistry, map[string]string) error {
					calls.Add(1)
					return errors.New("private-provider-body")
				}
			} else {
				f.service.SendChannel = func(context.Context, *models.NotificationChannel, *models.AlertEvent) error {
					calls.Add(1)
					return errors.New("private-provider-body")
				}
			}
			unknownKey := uuid.NewString()
			out, replay, err = f.service.Mutate(t.Context(), f.actor, id, 2, unknownKey, "test", nil)
			require.NoError(t, err)
			require.False(t, replay)
			require.Equal(t, "unknown", out["attempt"].(models.CredentialAttempt).Status)
			_, replay, err = f.service.Mutate(t.Context(), f.actor, id, 2, unknownKey, "test", nil)
			require.NoError(t, err)
			require.True(t, replay)
			require.EqualValues(t, 2, calls.Load())
			_, _, err = f.service.Mutate(t.Context(), f.actor, id, 3, uuid.NewString(), "revoke", nil)
			require.ErrorIs(t, err, ErrCredentialQuarantined)
			field := "use_until"
			if kind == CredentialNotification {
				field = "delivery_until"
			}
			_, err = f.service.Collection.UpdateOne(t.Context(), bson.M{"_id": id}, bson.M{"$set": bson.M{field: time.Now().Add(-time.Hour)}})
			require.NoError(t, err)
			before, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
			require.NoError(t, err)
			_, _, err = f.service.Mutate(t.Context(), f.actor, id, 3, uuid.NewString(), "replace", credentialTestPayload(kind, receiver.URL))
			require.ErrorIs(t, err, ErrCredentialQuarantined)
			after, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

func TestMongoCredentialLegacyReplacementAdvancesRevisionAndArchiveErasesOldMaterial(t *testing.T) {
	for _, kind := range []string{CredentialRegistry, CredentialNotification} {
		t.Run(kind, func(t *testing.T) {
			f := credentialMongoFixture(t, kind)
			origin := "http://127.0.0.1:12345"
			credentialSetOrigins(t, origin)
			ownerField := "created_by"
			if kind == CredentialNotification {
				ownerField = "user_id"
			}
			now := time.Now().UTC().Truncate(time.Millisecond)
			id := primitive.NewObjectID()
			legacy := bson.M{"_id": id, ownerField: f.actor.u, "workspace_id": f.actor.w, "revision": int64(7), "created_at": now, "updated_at": now, "name": "PRIVATE_LEGACY_NAME", "config": bson.M{"url": "PRIVATE_LEGACY_URL"}, "credentials": bson.M{"password": "PRIVATE_LEGACY_PASSWORD"}, "encrypted_config": "old-not-reused", "create_receipt": "old-not-reused", "is_default": true}
			_, err := f.service.Collection.InsertOne(t.Context(), legacy)
			require.NoError(t, err)
			listed, err := f.service.List(t.Context(), f.actor, 20, "", false)
			require.NoError(t, err)
			listKey := "registries"
			if kind == CredentialNotification {
				listKey = "channels"
			}
			require.Empty(t, listed[listKey])
			legacyList, err := f.service.List(t.Context(), f.actor, 20, "", true)
			require.NoError(t, err)
			encoded, err := json.Marshal(legacyList)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), "PRIVATE_")
			key := uuid.NewString()
			out, replay, err := f.service.LegacyReplace(t.Context(), f.actor, id, 7, key, credentialTestPayload(kind, origin))
			require.NoError(t, err)
			require.False(t, replay)
			require.Equal(t, float64(8), credentialTestMetadata(t, out, kind)["revision"])
			_, replay, err = f.service.LegacyReplace(t.Context(), f.actor, id, 7, key, credentialTestPayload(kind, origin))
			require.NoError(t, err)
			require.True(t, replay)
			raw, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
			require.NoError(t, err)
			require.NotContains(t, string(raw), "PRIVATE_")
			require.NotContains(t, string(raw), "old-not-reused")
			var stored models.WorkspaceCredentialDocument
			require.NoError(t, bson.Unmarshal(raw, &stored))
			require.EqualValues(t, 7, stored.BaseRevision)
			require.EqualValues(t, 8, stored.CredentialRevision)
			require.Len(t, stored.Receipts, 1)
			archiveID := primitive.NewObjectID()
			legacy["_id"], legacy["workspace_id"] = archiveID, primitive.NilObjectID
			_, err = f.service.Collection.InsertOne(t.Context(), legacy)
			require.NoError(t, err)
			viewer := f.actor
			viewer.role = models.MembershipRoleViewer
			_, err = f.db.Collection("workspaces").UpdateOne(t.Context(), bson.M{"_id": f.actor.w}, bson.M{"$set": bson.M{"memberships.0.role": viewer.role}})
			require.NoError(t, err)
			archiveKey := uuid.NewString()
			out, replay, err = f.service.LegacyArchive(t.Context(), viewer, archiveID, 7, archiveKey)
			require.NoError(t, err)
			require.False(t, replay)
			_, replay, err = f.service.LegacyArchive(t.Context(), viewer, archiveID, 7, archiveKey)
			require.NoError(t, err)
			require.True(t, replay)
			broken := *f.service
			broken.Decryptor = nil
			_, _, err = broken.LegacyArchive(t.Context(), viewer, archiveID, 7, archiveKey)
			require.ErrorIs(t, err, ErrCredentialUnavailable)
			raw, err = f.service.Collection.FindOne(t.Context(), bson.M{"_id": archiveID}).Raw()
			require.NoError(t, err)
			require.NotContains(t, string(raw), "PRIVATE_")
			require.NotContains(t, string(raw), "old-not-reused")
			foreign := legacy
			foreign["_id"], foreign["workspace_id"] = primitive.NewObjectID(), primitive.NewObjectID()
			_, err = f.service.Collection.InsertOne(t.Context(), foreign)
			require.NoError(t, err)
			_, _, err = f.service.LegacyArchive(t.Context(), viewer, foreign["_id"].(primitive.ObjectID), 7, uuid.NewString())
			require.ErrorIs(t, err, mongo.ErrNoDocuments)
		})
	}
}

func TestMongoCredentialMalformedLegacyClaimsArePreservedByteForByte(t *testing.T) {
	f := credentialMongoFixture(t, CredentialRegistry)
	origin := "http://127.0.0.1:12345"
	credentialSetOrigins(t, origin)
	for _, claim := range []bson.M{{"use_token": "no-deadline"}, {"use_token": "expired-ambiguous", "use_until": time.Now().Add(-time.Hour)}, {"use_until": time.Now().Add(time.Hour)}, {"migration_pending": true}, {"legacy_read_leases": bson.A{primitive.NewObjectID()}}} {
		id := primitive.NewObjectID()
		row := bson.M{"_id": id, "created_by": f.actor.u, "revision": int64(0), "created_at": time.Now().UTC(), "PRIVATE_RAW": "untouched"}
		for key, value := range claim {
			row[key] = value
		}
		_, err := f.service.Collection.InsertOne(t.Context(), row)
		require.NoError(t, err)
		before, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
		require.NoError(t, err)
		_, _, err = f.service.LegacyReplace(t.Context(), f.actor, id, 0, uuid.NewString(), workspaceRegistryRequest(origin))
		require.ErrorIs(t, err, ErrCredentialQuarantined)
		_, _, err = f.service.LegacyArchive(t.Context(), f.actor, id, 0, uuid.NewString())
		require.ErrorIs(t, err, ErrCredentialQuarantined)
		after, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
		require.NoError(t, err)
		require.Equal(t, before, after)
	}
}

func TestMongoCredentialLifetimeAndPermanentReceiptTerminalReserves(t *testing.T) {
	f := credentialMongoFixture(t, CredentialRegistry)
	origin := "http://127.0.0.1:12345"
	credentialSetOrigins(t, origin)
	id, _ := credentialTestCreate(t, f, origin)
	var row models.WorkspaceCredentialDocument
	require.NoError(t, f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Decode(&row))
	// Construct distinct legitimate permanent metadata receipts efficiently; the
	// terminal boundary is storage, not an HTTP rate-limit benchmark.
	for len(row.Receipts) < models.WorkspaceCredentialReceiptLimit-1 {
		r, digest, err := credentialRequest(f.actor, uuid.NewString(), "replace", id, row.Revision, workspaceRegistryRequest(origin))
		require.NoError(t, err)
		row.Revision++
		row.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
		require.NoError(t, f.service.sealReceipt(row, &r, digest, f.service.result(row, nil)))
		row.Receipts = append(row.Receipts, r)
	}
	_, err := f.service.Collection.ReplaceOne(t.Context(), bson.M{"_id": id}, row)
	require.NoError(t, err)
	_, _, err = f.service.Mutate(t.Context(), f.actor, id, row.Revision, uuid.NewString(), "replace", workspaceRegistryRequest(origin))
	require.ErrorIs(t, err, ErrCredentialLimit)
	_, _, err = f.service.Mutate(t.Context(), f.actor, id, row.Revision, uuid.NewString(), "revoke", nil)
	require.NoError(t, err)
	for range models.WorkspaceCredentialLifetimeLimit - 1 {
		_, err = f.service.Collection.InsertOne(t.Context(), bson.M{"_id": primitive.NewObjectID(), "workspace_id": f.actor.w, "revoked_at": time.Now()})
		require.NoError(t, err)
	}
	_, _, err = f.service.Create(t.Context(), f.actor, uuid.NewString(), 0, workspaceRegistryRequest(origin))
	require.ErrorIs(t, err, ErrCredentialLimit)
}

func TestMongoCredentialPolicyClaimBlocksOtherCoreAndMembershipMutation(t *testing.T) {
	f := credentialMongoFixture(t, CredentialRegistry)
	origin := "http://127.0.0.1:12345"
	credentialSetOrigins(t, origin)
	id, _ := credentialTestCreate(t, f, origin)
	entered, resume := make(chan struct{}), make(chan struct{})
	f.service.ProbeRegistry = func(context.Context, models.WorkspaceRegistry, map[string]string) error {
		close(entered)
		<-resume
		return nil
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := f.service.Mutate(t.Context(), f.actor, id, 1, uuid.NewString(), "test", nil)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("outbound test not started")
	}
	other := *f.service
	_, err := other.Get(t.Context(), f.actor, id)
	require.ErrorIs(t, err, ErrCredentialBusy)
	_, _, err = other.Mutate(t.Context(), f.actor, id, 2, uuid.NewString(), "revoke", nil)
	require.ErrorIs(t, err, ErrCredentialBusy)
	_, err = f.members.SetMembershipAccessScope(t.Context(), f.actor.w, f.actor.u, f.member.ID, &models.ResourceAccessScope{}, 0)
	require.Error(t, err)
	close(resume)
	require.NoError(t, <-done)
	_, err = other.Get(t.Context(), f.actor, id)
	require.NoError(t, err)
}

func TestMongoCredentialByteHeadroomKeepsTerminalRevocationAvailable(t *testing.T) {
	f := credentialMongoFixture(t, CredentialRegistry)
	origin := "http://" + strings.Repeat("a", 2000) + ":12345"
	credentialSetOrigins(t, origin)
	request := workspaceRegistryRequest(origin)
	request.Name = strings.Repeat(`"`, 120)
	out, _, err := f.service.Create(t.Context(), f.actor, uuid.NewString(), 0, request)
	require.NoError(t, err)
	id, _ := primitive.ObjectIDFromHex(credentialTestMetadata(t, out, CredentialRegistry)["id"].(string))
	var row models.WorkspaceCredentialDocument
	require.NoError(t, f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Decode(&row))
	for {
		candidate := row
		candidate.Receipts = append([]models.WorkspaceCredentialReceipt{}, row.Receipts...)
		r, digest, e := credentialRequest(f.actor, uuid.NewString(), "replace", id, row.Revision, request)
		require.NoError(t, e)
		candidate.Revision++
		candidate.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
		require.NoError(t, f.service.configure(&candidate, request))
		require.NoError(t, f.service.sealReceipt(candidate, &r, digest, f.service.result(candidate, nil)))
		candidate.Receipts = append(candidate.Receipts, r)
		if e = f.service.validate(candidate); errors.Is(e, ErrCredentialLimit) {
			break
		} else {
			require.NoError(t, e)
		}
		row = candidate
		require.Less(t, len(row.Receipts), models.WorkspaceCredentialReceiptLimit-1, "byte boundary must precede count boundary")
	}
	encoded, err := bson.Marshal(row)
	require.NoError(t, err)
	require.Greater(t, len(encoded), repositories.WorkspaceCredentialBSONLimit-repositories.WorkspaceCredentialTerminalReserve-16<<10)
	_, err = f.service.Collection.ReplaceOne(t.Context(), bson.M{"_id": id}, row)
	require.NoError(t, err)
	_, _, err = f.service.Mutate(t.Context(), f.actor, id, row.Revision, uuid.NewString(), "replace", request)
	require.ErrorIs(t, err, ErrCredentialLimit)
	_, _, err = f.service.Mutate(t.Context(), f.actor, id, row.Revision, uuid.NewString(), "revoke", nil)
	require.NoError(t, err)
	stored, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
	require.NoError(t, err)
	require.LessOrEqual(t, len(stored), repositories.WorkspaceCredentialBSONLimit)
}

func TestMongoCredentialStartupUpgradeDropsOnlyProvenGlobalNameIndex(t *testing.T) {
	f := credentialMongoFixture(t, CredentialRegistry)
	origin := "http://127.0.0.1:12345"
	credentialSetOrigins(t, origin)
	_, err := f.service.Collection.Indexes().CreateOne(t.Context(), mongo.IndexModel{Keys: bson.D{{Key: "name", Value: 1}}, Options: options.Index().SetName("unique_name").SetUnique(true)})
	require.NoError(t, err)
	_, err = f.service.Collection.Indexes().CreateOne(t.Context(), mongo.IndexModel{Keys: bson.D{{Key: "workspace_id", Value: 1}}, Options: options.Index().SetName("preserve_workspace_index")})
	require.NoError(t, err)
	require.NoError(t, repositories.EnsureWorkspaceCredentialIndexes(t.Context(), f.db))
	credentialTestCreate(t, f, origin)
	other := f.actor
	other.w = primitive.NewObjectID()
	require.NoError(t, f.members.Create(t.Context(), &models.Workspace{ID: other.w, CreatedBy: other.u, OwnerCount: 1, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: other.w, UserID: other.u, Role: other.role, Status: models.MembershipStatusActive}}}))
	_, _, err = f.service.Create(t.Context(), other, uuid.NewString(), 0, workspaceRegistryRequest(origin))
	require.NoError(t, err)
	for index := range 2 {
		id := primitive.NewObjectID()
		_, err = f.service.Collection.InsertOne(t.Context(), bson.M{"_id": id, "created_by": f.actor.u, "name": fmt.Sprintf("Legacy %d", index), "created_at": time.Now().UTC()})
		require.NoError(t, err)
		_, _, err = f.service.LegacyArchive(t.Context(), f.actor, id, 0, uuid.NewString())
		require.NoError(t, err)
	}
	indexes, err := f.service.Collection.Indexes().List(t.Context())
	require.NoError(t, err)
	defer func() { _ = indexes.Close(t.Context()) }()
	names := []string{}
	for indexes.Next(t.Context()) {
		names = append(names, indexes.Current.Lookup("name").StringValue())
	}
	require.NoError(t, indexes.Err())
	require.Contains(t, names, "preserve_workspace_index")
	require.NotContains(t, names, "unique_name")
	_, err = f.service.Collection.Indexes().CreateOne(t.Context(), mongo.IndexModel{Keys: bson.D{{Key: "unrelated", Value: 1}}, Options: options.Index().SetName("unique_name").SetUnique(true).SetSparse(true)})
	require.NoError(t, err)
	require.ErrorIs(t, repositories.EnsureWorkspaceCredentialIndexes(t.Context(), f.db), ErrCredentialUnavailable)
}

func TestMongoCredentialConsumerCleanupCannotClearPersonalMalformedOrManualClaims(t *testing.T) {
	for _, kind := range []string{CredentialRegistry, CredentialNotification} {
		t.Run(kind, func(t *testing.T) {
			f := credentialMongoFixture(t, kind)
			tokenField, untilField := "use_token", "use_until"
			if kind == CredentialNotification {
				tokenField, untilField = "delivery_token", "delivery_until"
			}
			registry := repositories.NewWorkspaceRegistryRepositoryWithCollection(f.service.Collection)
			channel := repositories.NewNotificationChannelRepositoryWithCollection(f.service.Collection)
			release := func(id primitive.ObjectID, token string) error {
				if kind == CredentialRegistry {
					return registry.Release(t.Context(), id, token, "", false)
				}
				return channel.Release(t.Context(), id, token)
			}
			for _, assignment := range []any{nil, primitive.NilObjectID, "malformed-workspace", bson.A{f.actor.w}} {
				id, token := primitive.NewObjectID(), uuid.NewString()
				row := bson.M{"_id": id, tokenField: token, untilField: time.Now().Add(-time.Hour), "PRIVATE_RAW": "unchanged"}
				if assignment != nil {
					row["workspace_id"] = assignment
				}
				_, err := f.service.Collection.InsertOne(t.Context(), row)
				require.NoError(t, err)
				before, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
				require.NoError(t, err)
				require.NoError(t, release(id, token))
				after, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
				require.NoError(t, err)
				require.Equal(t, before, after)
			}
			for _, token := range []string{"", "malformed-token", "manual:" + uuid.NewString(), uuid.Nil.String()} {
				id := primitive.NewObjectID()
				_, err := f.service.Collection.InsertOne(t.Context(), bson.M{"_id": id, "workspace_id": f.actor.w, tokenField: token, untilField: time.Now().Add(time.Hour)})
				require.NoError(t, err)
				before, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
				require.NoError(t, err)
				require.Error(t, release(id, token))
				after, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
				require.NoError(t, err)
				require.Equal(t, before, after)
			}
			id, token := primitive.NewObjectID(), uuid.NewString()
			_, err := f.service.Collection.InsertOne(t.Context(), bson.M{"_id": id, "workspace_id": f.actor.w, tokenField: token, untilField: time.Now().Add(time.Hour)})
			require.NoError(t, err)
			require.NoError(t, release(id, token))
			stored, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
			require.NoError(t, err)
			_, err = stored.LookupErr(tokenField)
			require.Error(t, err)
			_, err = stored.LookupErr(untilField)
			require.Error(t, err)
		})
	}
}

func TestMongoCredentialLegacyOwnerAndWorkspaceMustBeExactScalarObjectIDs(t *testing.T) {
	for _, kind := range []string{CredentialRegistry, CredentialNotification} {
		t.Run(kind, func(t *testing.T) {
			f := credentialMongoFixture(t, kind)
			origin := "http://127.0.0.1:12345"
			credentialSetOrigins(t, origin)
			owner := "created_by"
			if kind == CredentialNotification {
				owner = "user_id"
			}
			for _, malformed := range []bson.M{
				{owner: bson.A{f.actor.u, primitive.NewObjectID()}, "workspace_id": f.actor.w},
				{owner: f.actor.u, "workspace_id": bson.A{f.actor.w, primitive.NewObjectID()}},
				{owner: f.actor.u, "workspace_id": bson.A{primitive.NilObjectID}},
				{owner: f.actor.u.Hex(), "workspace_id": f.actor.w},
			} {
				id := primitive.NewObjectID()
				malformed["_id"], malformed["created_at"], malformed["revision"], malformed["PRIVATE_RAW"] = id, time.Now().UTC(), int64(1), "untouched"
				_, err := f.service.Collection.InsertOne(t.Context(), malformed)
				require.NoError(t, err)
				before, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
				require.NoError(t, err)
				_, _, err = f.service.LegacyReplace(t.Context(), f.actor, id, 1, uuid.NewString(), credentialTestPayload(kind, origin))
				require.ErrorIs(t, err, mongo.ErrNoDocuments)
				_, _, err = f.service.LegacyArchive(t.Context(), f.actor, id, 1, uuid.NewString())
				require.ErrorIs(t, err, mongo.ErrNoDocuments)
				after, err := f.service.Collection.FindOne(t.Context(), bson.M{"_id": id}).Raw()
				require.NoError(t, err)
				require.Equal(t, before, after)
			}
			listed, err := f.service.List(t.Context(), f.actor, 20, "", true)
			require.NoError(t, err)
			key := "registries"
			if kind == CredentialNotification {
				key = "channels"
			}
			require.Empty(t, listed[key], "malformed ownership cannot enter metadata catalog")
		})
	}
}
