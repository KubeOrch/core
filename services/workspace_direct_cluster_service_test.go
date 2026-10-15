package services

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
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

type directCipherCounter struct {
	CredentialCipher
	CredentialDecryptor
	decrypts atomic.Int32
}

func (c *directCipherCounter) Decrypt(value string) (map[string]string, error) {
	c.decrypts.Add(1)
	return c.CredentialDecryptor.Decrypt(value)
}

type directReadFunc func(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, string, string, string, string) ([]models.ObservedResource, error)

func (f directReadFunc) Read(ctx context.Context, w, e, id primitive.ObjectID, ns, origin, token, ca string) ([]models.ObservedResource, error) {
	return f(ctx, w, e, id, ns, origin, token, ca)
}

type directCrudFixture struct {
	alertCrudFixture
	service *WorkspaceDirectClusterService
	request models.CreateDirectClusterRequest
	cipher  *directCipherCounter
	calls   atomic.Int32
}

func directCRUD(t *testing.T) *directCrudFixture {
	t.Helper()
	uri := os.Getenv("DIRECT_CLUSTER_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set DIRECT_CLUSTER_TEST_MONGO_URI to disposable MongoDB")
	}
	t.Setenv("ALERT_TEST_MONGO_URI", uri)
	f := &directCrudFixture{alertCrudFixture: workspaceAlertCRUD(t)}
	server, ca := directTestTLS(t, func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		for _, kind := range directClusterKinds("apps") {
			if r.URL.Path == kind.path {
				require.Equal(t, "Bearer private.fixture.token", r.Header.Get("Authorization"))
				_ = json.NewEncoder(w).Encode(directTestList(kind, []map[string]any{directTestObject("fixture", "apps", kind.resource+"-uid")}))
				return
			}
		}
		w.WriteHeader(404)
	}, "127.0.0.1")
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL)
	cipher, err := NewAESCredentialCipher([]byte(strings.Repeat("d", 32)))
	require.NoError(t, err)
	f.cipher = &directCipherCounter{CredentialCipher: cipher, CredentialDecryptor: cipher}
	f.service = &WorkspaceDirectClusterService{Store: repositories.NewWorkspaceDirectClusterRepository(f.db), Memberships: f.s.Memberships.(DirectClusterMemberships), Environments: f.s.Environments, Cipher: f.cipher, Decryptor: f.cipher, Reader: NewDirectClusterReader(), Enabled: DirectClusterTransportConfigured}
	f.request = models.CreateDirectClusterRequest{EnvironmentID: f.e.Hex(), Namespace: "apps", Name: "Direct fixture", Origin: server.URL, Credentials: models.DirectClusterCredentials{Token: "private.fixture.token", CAData: ca}}
	return f
}
func directCreated(t *testing.T, f *directCrudFixture) (models.DirectClusterResponse, primitive.ObjectID) {
	t.Helper()
	row, replay, err := f.service.Create(t.Context(), f.a, f.request, uuid.NewString(), primitive.NilObjectID)
	require.NoError(t, err)
	require.False(t, replay)
	id, err := primitive.ObjectIDFromHex(row.ID)
	require.NoError(t, err)
	return row, id
}
func TestWorkspaceDirectClusterMongoEncryptedCASReplayAndPositiveReads(t *testing.T) {
	f := directCRUD(t)
	key := uuid.NewString()
	row, replay, err := f.service.Create(t.Context(), f.a, f.request, key, primitive.NilObjectID)
	require.NoError(t, err)
	require.False(t, replay)
	id, _ := primitive.ObjectIDFromHex(row.ID)
	raw, err := f.db.Collection("clusters").FindOne(t.Context(), bson.M{"_id": id}).Raw()
	require.NoError(t, err)
	require.NotContains(t, string(raw), f.request.Credentials.Token)
	require.NotContains(t, string(raw), "BEGIN CERTIFICATE")
	_, replay, err = f.service.Create(t.Context(), f.a, f.request, key, primitive.NilObjectID)
	require.NoError(t, err)
	require.True(t, replay)
	wrong := f.request
	wrong.Namespace = "different"
	_, _, err = f.service.Create(t.Context(), f.a, wrong, key, primitive.NilObjectID)
	require.ErrorIs(t, err, models.ErrDirectClusterConflict)
	_, err = f.service.Get(t.Context(), f.b, id)
	require.ErrorIs(t, err, models.ErrDirectClusterNotFound)
	_, err = f.service.List(t.Context(), f.a)
	require.NoError(t, err)
	_, err = f.service.Get(t.Context(), f.a, id)
	require.NoError(t, err)
	require.Zero(t, f.cipher.decrypts.Load(), "metadata must never decrypt")
	inventory, err := f.service.Resources(t.Context(), f.a, id)
	require.NoError(t, err)
	require.Len(t, inventory.Items, 4)
	require.EqualValues(t, 4, f.calls.Load())
	encoded, err := json.Marshal(inventory)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "must-never-be-returned")
	require.NotContains(t, string(encoded), "private.fixture")
	second := *f.service
	second.Store = repositories.NewWorkspaceDirectClusterRepository(f.db)
	var wg sync.WaitGroup
	wins := atomic.Int32{}
	for _, s := range []*WorkspaceDirectClusterService{f.service, &second} {
		wg.Add(1)
		go func(s *WorkspaceDirectClusterService) {
			defer wg.Done()
			_, _, e := s.Mutate(t.Context(), f.a, id, "update", uuid.NewString(), 1, "Renamed", models.DirectClusterCredentials{})
			if e == nil {
				wins.Add(1)
			} else {
				require.ErrorIs(t, e, models.ErrDirectClusterConflict)
			}
		}(s)
	}
	wg.Wait()
	require.EqualValues(t, 1, wins.Load())
	current, err := f.service.Get(t.Context(), f.a, id)
	require.NoError(t, err)
	require.EqualValues(t, 2, current.Revision)
	_, err = f.service.Resources(t.Context(), f.a, id)
	require.NoError(t, err, "metadata edit reseals revision binding")
	rotateKey := uuid.NewString()
	creds := f.request.Credentials
	creds.Token = "rotated.fixture.token"
	_, _, err = f.service.Mutate(t.Context(), f.a, id, "rotate", rotateKey, 2, "", creds)
	require.NoError(t, err)
	_, replay, err = f.service.Mutate(t.Context(), f.a, id, "rotate", rotateKey, 2, "", creds)
	require.NoError(t, err)
	require.True(t, replay)
	creds.Token = "different"
	_, _, err = f.service.Mutate(t.Context(), f.a, id, "rotate", rotateKey, 2, "", creds)
	require.ErrorIs(t, err, models.ErrDirectClusterConflict)
	// Removing an origin never strands the terminal credential-removal operation.
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", "https://127.0.0.1:65534")
	revokeKey := uuid.NewString()
	revoked, replay, err := f.service.Mutate(t.Context(), f.a, id, "revoke", revokeKey, 3, "", models.DirectClusterCredentials{})
	require.NoError(t, err)
	require.False(t, replay)
	require.Equal(t, "revoked", revoked.Status)
	_, replay, err = f.service.Mutate(t.Context(), f.a, id, "revoke", revokeKey, 3, "", models.DirectClusterCredentials{})
	require.NoError(t, err)
	require.True(t, replay)
	_, err = f.service.Resources(t.Context(), f.a, id)
	require.ErrorIs(t, err, models.ErrDirectClusterNotFound)
	stored, err := f.service.Store.Find(t.Context(), f.a.w, id)
	require.NoError(t, err)
	require.Empty(t, stored.EncryptedConfig)
}
func TestWorkspaceDirectClusterMongoCurrentNamespaceAndLeases(t *testing.T) {
	f := directCRUD(t)
	_, id := directCreated(t, f)
	viewer := importTestAccess{w: f.a.w, u: primitive.NewObjectID(), role: models.MembershipRoleViewer, scope: &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: f.e.Hex(), Namespaces: []string{"apps"}}}}}
	member := models.Membership{ID: primitive.NewObjectID(), WorkspaceID: viewer.w, UserID: viewer.u, Role: viewer.role, Status: models.MembershipStatusActive, AccessScope: viewer.scope}
	_, err := f.db.Collection("workspaces").UpdateOne(t.Context(), bson.M{"_id": f.a.w}, bson.M{"$push": bson.M{"memberships": member}})
	require.NoError(t, err)
	_, err = f.service.Resources(t.Context(), viewer, id)
	require.NoError(t, err)
	_, _, err = f.service.Mutate(t.Context(), viewer, id, "revoke", uuid.NewString(), 1, "", models.DirectClusterCredentials{})
	require.ErrorIs(t, err, ErrDirectClusterAuthorization)
	denied := viewer
	denied.scope = &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: f.e.Hex(), Namespaces: []string{"other"}}}}
	_, err = f.service.Get(t.Context(), denied, id)
	require.ErrorIs(t, err, models.ErrDirectClusterNotFound)
	_, err = f.service.Store.Claim(t.Context(), f.a.w, id, 1, "other-core")
	require.NoError(t, err)
	_, err = f.service.Resources(t.Context(), f.a, id)
	require.ErrorIs(t, err, models.ErrDirectClusterConflict)
	require.NoError(t, f.service.Store.Release(t.Context(), f.a.w, id, "other-core"))
	started, release := make(chan struct{}), make(chan struct{})
	f.service.Reader = directReadFunc(func(ctx context.Context, w, e, s primitive.ObjectID, ns, origin, token, ca string) ([]models.ObservedResource, error) {
		close(started)
		select {
		case <-release:
			return []models.ObservedResource{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	result := make(chan error, 1)
	go func() { _, e := f.service.Resources(t.Context(), viewer, id); result <- e }()
	<-started
	_, _, err = f.service.Mutate(t.Context(), f.a, id, "rotate", uuid.NewString(), 1, "", f.request.Credentials)
	require.ErrorIs(t, err, models.ErrDirectClusterConflict, "cross-Core policy protects active read")
	// Controlled storage fault bypasses the public grant fence; final authorization
	// still discards the projection instead of returning an old namespace response.
	_, err = f.db.Collection("workspaces").UpdateOne(t.Context(), bson.M{"_id": viewer.w, "memberships._id": member.ID}, bson.M{"$set": bson.M{"memberships.$.access_scope_revision": int64(1)}})
	require.NoError(t, err)
	close(release)
	require.ErrorIs(t, <-result, ErrDirectClusterAuthorization)
}
func TestWorkspaceDirectClusterMongoLegacyPrimaryReplacementAndArchive(t *testing.T) {
	f := directCRUD(t)
	legacy, foreign, resource := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	for _, pair := range []struct{ id, user primitive.ObjectID }{{legacy, f.a.u}, {foreign, primitive.NewObjectID()}} {
		_, err := f.db.Collection("clusters").InsertOne(t.Context(), bson.M{"_id": pair.id, "user_id": pair.user, "name": "PRIVATE_NAME", "credentials": bson.M{"kubeconfig": "PRIVATE_KUBECONFIG"}, "shared_with": []primitive.ObjectID{f.a.u}, "default": true, "created_at": now, "updated_at": now})
		require.NoError(t, err)
	}
	_, err := f.db.Collection("resources").InsertOne(t.Context(), bson.M{"_id": resource, "userId": f.a.u, "createdAt": now, "lastSyncedAt": now, "spec": bson.M{"private": "PRIVATE_RESOURCE"}, "workflowId": foreign})
	require.NoError(t, err)
	rows, page, err := f.service.Legacy(t.Context(), f.a, "clusters", 25, "")
	require.NoError(t, err)
	require.False(t, page.HasMore)
	require.Len(t, rows, 1)
	require.Equal(t, legacy, rows[0].ID)
	public, err := json.Marshal(rows)
	require.NoError(t, err)
	require.NotContains(t, string(public), "PRIVATE_")
	_, _, err = f.service.Create(t.Context(), f.a, f.request, uuid.NewString(), foreign)
	require.ErrorIs(t, err, models.ErrDirectClusterNotFound)
	key := uuid.NewString()
	migrated, replay, err := f.service.Create(t.Context(), f.a, f.request, key, legacy)
	require.NoError(t, err)
	require.False(t, replay)
	require.Equal(t, legacy.Hex(), migrated.ID)
	_, replay, err = f.service.Create(t.Context(), f.a, f.request, key, legacy)
	require.NoError(t, err)
	require.True(t, replay)
	raw, err := f.db.Collection("clusters").FindOne(t.Context(), bson.M{"_id": legacy}).Raw()
	require.NoError(t, err)
	require.NotContains(t, string(raw), "PRIVATE_")
	require.Equal(t, byte(0), byte(raw.Lookup("credentials").Type))
	require.Equal(t, byte(0), byte(raw.Lookup("shared_with").Type))
	require.Equal(t, byte(0), byte(raw.Lookup("default").Type))
	// Any current unrestricted original owner may archive their legacy metadata.
	viewer := f.a
	viewer.role = models.MembershipRoleViewer
	_, err = f.db.Collection("workspaces").UpdateOne(t.Context(), bson.M{"_id": viewer.w, "memberships.user_id": viewer.u}, bson.M{"$set": bson.M{"memberships.$.role": viewer.role}})
	require.NoError(t, err)
	archiveKey := uuid.NewString()
	archived, replay, err := f.service.ArchiveLegacy(t.Context(), viewer, "resources", resource, archiveKey, 0)
	require.NoError(t, err)
	require.False(t, replay)
	require.EqualValues(t, 1, archived.Revision)
	_, replay, err = f.service.ArchiveLegacy(t.Context(), viewer, "resources", resource, archiveKey, 0)
	require.NoError(t, err)
	require.True(t, replay)
	raw, err = f.db.Collection("resources").FindOne(t.Context(), bson.M{"_id": resource}).Raw()
	require.NoError(t, err)
	require.NotContains(t, string(raw), "PRIVATE_RESOURCE")
	require.Equal(t, byte(0), byte(raw.Lookup("spec").Type))
	require.Equal(t, byte(0), byte(raw.Lookup("deletedAt").Type))
	require.Equal(t, byte(0), byte(raw.Lookup("workflowId").Type))
}
func TestWorkspaceDirectClusterMongoBoundedRowsLifetimeAndTerminalReceipt(t *testing.T) {
	f := directCRUD(t)
	_, id := directCreated(t, f)
	stored, err := f.service.Store.Find(t.Context(), f.a.w, id)
	require.NoError(t, err)
	// Seed the permanent history near its exact boundary; this is a quota state
	// fixture rather than511 copies of the same mutation test.
	for len(stored.Receipts) < models.DirectClusterReceiptLimit-1 {
		revision := int64(len(stored.Receipts) + 1)
		r, e := directOperation(uuid.NewString(), f.a, "update", id, revision-1, "history")
		require.NoError(t, e)
		r.Revision = revision
		stored.Receipts = append(stored.Receipts, r)
	}
	stored.Revision = models.DirectClusterReceiptLimit - 1
	stored.EncryptedConfig, err = f.service.seal(stored, f.request.Credentials)
	require.NoError(t, err)
	_, err = f.db.Collection("clusters").ReplaceOne(t.Context(), bson.M{"_id": id}, stored)
	require.NoError(t, err)
	_, _, err = f.service.Mutate(t.Context(), f.a, id, "update", uuid.NewString(), stored.Revision, "Denied", models.DirectClusterCredentials{})
	require.ErrorIs(t, err, models.ErrDirectClusterLimit)
	key := uuid.NewString()
	_, _, err = f.service.Mutate(t.Context(), f.a, id, "revoke", key, stored.Revision, "", models.DirectClusterCredentials{})
	require.NoError(t, err)
	_, replay, err := f.service.Mutate(t.Context(), f.a, id, "revoke", key, stored.Revision, "", models.DirectClusterCredentials{})
	require.NoError(t, err)
	require.True(t, replay)
	for count := 1; count < models.DirectClusterLifetimeLimit; count++ {
		_, _, err = f.service.Create(t.Context(), f.a, f.request, uuid.NewString(), primitive.NilObjectID)
		require.NoError(t, err)
	}
	_, _, err = f.service.Create(t.Context(), f.a, f.request, uuid.NewString(), primitive.NilObjectID)
	require.ErrorIs(t, err, models.ErrDirectClusterLimit, "revoked tombstones consume lifetime quota")
	_, err = f.db.Collection("clusters").UpdateOne(t.Context(), bson.M{"_id": id}, bson.M{"$set": bson.M{"unexpected": strings.Repeat("x", 300*1024)}})
	require.NoError(t, err)
	_, err = f.service.Get(t.Context(), f.a, id)
	require.ErrorIs(t, err, models.ErrDirectClusterUnavailable, "oversize rows are quarantined, not absent")
	_, err = f.service.List(t.Context(), f.a)
	require.ErrorIs(t, err, models.ErrDirectClusterUnavailable)
}

func TestWorkspaceDirectClusterMongoLegacyArchivesPreserveUpgradedUniqueIndex(t *testing.T) {
	f := directCRUD(t)
	resources := f.db.Collection("resources")
	indexName, err := resources.Indexes().CreateOne(t.Context(), mongo.IndexModel{
		Keys:    bson.D{{Key: "userId", Value: 1}, {Key: "clusterName", Value: 1}, {Key: "namespace", Value: 1}, {Key: "name", Value: 1}, {Key: "type", Value: 1}},
		Options: options.Index().SetUnique(true),
	})
	require.NoError(t, err)
	require.Equal(t, "userId_1_clusterName_1_namespace_1_name_1_type_1", indexName)
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	ids := []primitive.ObjectID{primitive.NewObjectID(), primitive.NewObjectID()}
	keys := []string{uuid.NewString(), uuid.NewString()}
	archiveDates := make([]time.Time, len(ids))
	foreign := importTestAccess{w: f.a.w, u: primitive.NewObjectID(), role: models.MembershipRoleViewer}
	_, err = f.db.Collection("workspaces").UpdateOne(t.Context(), bson.M{"_id": f.a.w}, bson.M{"$push": bson.M{"memberships": models.Membership{ID: primitive.NewObjectID(), WorkspaceID: foreign.w, UserID: foreign.u, Role: foreign.role, Status: models.MembershipStatusActive}}})
	require.NoError(t, err)
	for i, id := range ids {
		_, err = resources.InsertOne(t.Context(), bson.M{"_id": id, "userId": f.a.u, "clusterName": "PRIVATE_CLUSTER", "namespace": "PRIVATE_NAMESPACE", "name": "PRIVATE_NAME_" + id.Hex(), "type": "PRIVATE_TYPE", "spec": bson.M{"secret": "PRIVATE_SPEC"}, "createdAt": now, "lastSyncedAt": now})
		require.NoError(t, err)
		before, readErr := resources.FindOne(t.Context(), bson.M{"_id": id}).Raw()
		require.NoError(t, readErr)
		_, _, deniedErr := f.service.ArchiveLegacy(t.Context(), foreign, "resources", id, uuid.NewString(), 0)
		require.ErrorIs(t, deniedErr, models.ErrDirectClusterNotFound)
		after, readErr := resources.FindOne(t.Context(), bson.M{"_id": id}).Raw()
		require.NoError(t, readErr)
		require.Equal(t, before, after, "a current member who is not the original owner cannot replace the primary row")
		archived, replay, archiveErr := f.service.ArchiveLegacy(t.Context(), f.a, "resources", id, keys[i], 0)
		require.NoError(t, archiveErr, "each original-owner archive must work with the retained upgrade index")
		require.False(t, replay)
		require.Equal(t, id, archived.ID)
		require.EqualValues(t, 1, archived.Revision)
		require.NotNil(t, archived.ArchivedAt)
		archiveDates[i] = *archived.ArchivedAt
	}
	for i, id := range ids {
		archived, replay, replayErr := f.service.ArchiveLegacy(t.Context(), f.a, "resources", id, keys[i], 0)
		require.NoError(t, replayErr)
		require.True(t, replay, "the first receipt remains replayable after another archive")
		require.Equal(t, now, archived.CreatedAt)
		require.Equal(t, archiveDates[i], archived.UpdatedAt)
		require.NotNil(t, archived.ArchivedAt)
		require.Equal(t, archiveDates[i], *archived.ArchivedAt)
		_, _, changedErr := f.service.ArchiveLegacy(t.Context(), f.a, "resources", id, uuid.NewString(), 0)
		require.ErrorIs(t, changedErr, models.ErrDirectClusterConflict)
		var tombstone bson.M
		require.NoError(t, resources.FindOne(t.Context(), bson.M{"_id": id}).Decode(&tombstone))
		require.Len(t, tombstone, 8)
		for field := range tombstone {
			require.Contains(t, []string{"_id", "userId", "createdAt", "lastSyncedAt", "direct_legacy_revision", "direct_archived_at", "direct_archive_receipt", "name"}, field)
		}
		require.Equal(t, "kubeorch-archived-"+id.Hex(), tombstone["name"])
		encoded, marshalErr := json.Marshal(tombstone)
		require.NoError(t, marshalErr)
		require.NotContains(t, string(encoded), "PRIVATE_")
	}
	// Archiving never drops or weakens the original index for remaining legacy
	// rows. A duplicate of an indexed archive is still rejected by MongoDB.
	_, err = resources.InsertOne(t.Context(), bson.M{"_id": primitive.NewObjectID(), "userId": f.a.u, "name": "kubeorch-archived-" + ids[0].Hex()})
	require.True(t, mongo.IsDuplicateKeyError(err), "the legacy unique index must remain enforced")
}
