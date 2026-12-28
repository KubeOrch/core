package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func lifecycleFixture(t *testing.T, store IntegrationConnectionStore) (*IntegrationConnectionService, primitive.ObjectID, primitive.ObjectID, models.CreateIntegrationConnectionRequest, models.IntegrationConnectionResponse) {
	t.Helper()
	cipher, err := NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
	require.NoError(t, err)
	s := NewIntegrationConnectionService(store, cipher, FakeIntegrationAdapter{ProviderName: "fixture", Result: IntegrationCheckResult{Status: models.IntegrationHealthy, Capabilities: []string{"read"}}})
	w, actor := primitive.NewObjectID(), primitive.NewObjectID()
	req := models.CreateIntegrationConnectionRequest{Provider: "fixture", Name: "Costs", Credentials: map[string]string{"token": "initial-private-secret"}}
	response, err := s.Create(t.Context(), w, actor, "consumed-create", req)
	require.NoError(t, err)
	return s, w, actor, req, response
}
func verifyIntegrationLifecycle(t *testing.T, store IntegrationConnectionStore) {
	s, w, actor, create, first := lifecycleFixture(t, store)
	id, _ := primitive.ObjectIDFromHex(first.ID)
	_, err := s.Revoke(t.Context(), primitive.NewObjectID(), id, actor, "foreign", first.Revision)
	require.ErrorIs(t, err, ErrIntegrationNotFound)
	name := "Rotated"
	request := models.UpdateIntegrationConnectionRequest{Name: &name, Credentials: map[string]string{"token": "replacement-private-secret"}}
	rotated, err := s.Update(t.Context(), w, id, actor, "rotate", first.Revision, request)
	require.NoError(t, err)
	require.Equal(t, first.Revision+1, rotated.Revision)
	stored, err := store.Find(t.Context(), w, id)
	require.NoError(t, err)
	require.NotContains(t, stored.EncryptedCredentials, "private-secret")
	credentials, err := s.cipher.(CredentialDecryptor).Decrypt(stored.EncryptedCredentials)
	require.NoError(t, err)
	require.Equal(t, request.Credentials, credentials)
	s = NewIntegrationConnectionService(store, s.cipher, s.adapters["fixture"])
	replayed, err := s.Update(t.Context(), w, id, actor, "rotate", first.Revision, request)
	require.NoError(t, err)
	require.Equal(t, rotated.Revision, replayed.Revision)
	changed := request
	other := "Changed"
	changed.Name = &other
	_, err = s.Update(t.Context(), w, id, actor, "rotate", first.Revision, changed)
	require.ErrorIs(t, err, ErrIntegrationConflict)
	_, err = s.Update(t.Context(), w, id, actor, "stale", first.Revision, changed)
	require.ErrorIs(t, err, ErrIntegrationConflict)
	checked, err := s.Test(t.Context(), w, id, actor, "check", rotated.Revision)
	require.NoError(t, err)
	require.NotNil(t, checked.LastCheckedAt)
	revoked, err := s.Revoke(t.Context(), w, id, actor, "remove", checked.Revision)
	require.NoError(t, err)
	require.NotNil(t, revoked.RevokedAt)
	require.False(t, revoked.CredentialConfigured)
	replayed, err = NewIntegrationConnectionService(store, s.cipher).Revoke(t.Context(), w, id, actor, "remove", checked.Revision)
	require.NoError(t, err)
	require.Equal(t, revoked.Revision, replayed.Revision)
	recreated, err := s.Create(t.Context(), w, actor, "consumed-create", create)
	require.NoError(t, err)
	require.Equal(t, revoked.ID, recreated.ID)
	require.NotNil(t, recreated.RevokedAt)
	_, err = s.Update(t.Context(), w, id, actor, "resurrect", revoked.Revision, request)
	require.ErrorIs(t, err, ErrIntegrationRevoked)
	_, err = s.Test(t.Context(), w, id, actor, "resurrect-test", revoked.Revision)
	require.ErrorIs(t, err, ErrIntegrationRevoked)
	items, err := s.List(t.Context(), w)
	require.NoError(t, err)
	require.Empty(t, items.Items)
	stored, err = store.Find(t.Context(), w, id)
	require.NoError(t, err)
	require.Empty(t, stored.EncryptedCredentials)
	raw, err := json.Marshal(recreated)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private-secret")
	require.NotContains(t, string(raw), "mutationReceipts")
}
func TestIntegrationLifecycleMemory(t *testing.T) {
	verifyIntegrationLifecycle(t, repositories.NewIntegrationConnectionMemoryStore())
}
func TestIntegrationLifecycleMongo(t *testing.T) {
	uri := os.Getenv("KUBEORCH_INTEGRATION_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set KUBEORCH_INTEGRATION_TEST_MONGO_URI for isolated Mongo acceptance")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("integration_lifecycle_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	store := repositories.NewIntegrationConnectionRepository(db.Collection("connections"))
	verifyIntegrationLifecycle(t, store)
	verifyIntegrationMutationRace(t, store)
	// A document from the previous release has no revision field at all.
	legacy := models.IntegrationConnection{ID: primitive.NewObjectID(), WorkspaceID: primitive.NewObjectID(), Name: "Legacy", Provider: "fixture"}
	raw, err := bson.Marshal(legacy)
	require.NoError(t, err)
	var document bson.M
	require.NoError(t, bson.Unmarshal(raw, &document))
	delete(document, "revision")
	_, err = db.Collection("connections").InsertOne(t.Context(), document)
	require.NoError(t, err)
	name := "Migrated"
	migrated, err := NewIntegrationConnectionService(store, testCipher{"unused"}).Update(t.Context(), legacy.WorkspaceID, legacy.ID, primitive.NewObjectID(), "legacy-update", 0, models.UpdateIntegrationConnectionRequest{Name: &name})
	require.NoError(t, err)
	require.Equal(t, int64(1), migrated.Revision)
}
func verifyIntegrationMutationRace(t *testing.T, store IntegrationConnectionStore) {
	s, w, actor, _, first := lifecycleFixture(t, store)
	id, _ := primitive.ObjectIDFromHex(first.ID)
	var successes, conflicts atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("name-%d", i)
			worker := NewIntegrationConnectionService(store, s.cipher)
			_, err := worker.Update(t.Context(), w, id, actor, fmt.Sprintf("race-%d", i), first.Revision, models.UpdateIntegrationConnectionRequest{Name: &name})
			if err == nil {
				successes.Add(1)
			} else if errors.Is(err, ErrIntegrationConflict) {
				conflicts.Add(1)
			} else {
				t.Errorf("unexpected race outcome: %v", err)
			}
		}(i)
	}
	wg.Wait()
	require.Equal(t, int32(1), successes.Load())
	require.Equal(t, int32(7), conflicts.Load())
}
func TestIntegrationMutationRaceMemory(t *testing.T) {
	verifyIntegrationMutationRace(t, repositories.NewIntegrationConnectionMemoryStore())
}
func TestIntegrationIdempotencyDistinguishesRetainFromEmptyCredentialReplacement(t *testing.T) {
	s, w, actor, _, first := lifecycleFixture(t, repositories.NewIntegrationConnectionMemoryStore())
	id, _ := primitive.ObjectIDFromHex(first.ID)
	name := "Renamed"
	request := models.UpdateIntegrationConnectionRequest{Name: &name}
	current, err := s.Update(t.Context(), w, id, actor, "same-key", first.Revision, request)
	require.NoError(t, err)
	require.True(t, current.CredentialConfigured)
	request.Credentials = map[string]string{}
	_, err = s.Update(t.Context(), w, id, actor, "same-key", first.Revision, request)
	require.ErrorIs(t, err, ErrIntegrationConflict)
	stored, err := s.store.Find(t.Context(), w, id)
	require.NoError(t, err)
	credentials, err := s.cipher.(CredentialDecryptor).Decrypt(stored.EncryptedCredentials)
	require.NoError(t, err)
	require.Equal(t, "initial-private-secret", credentials["token"])
}

type lifecycleFailureStore struct {
	*repositories.IntegrationConnectionMemoryStore
	fail      bool
	ambiguous bool
}

func (s *lifecycleFailureStore) CompareAndSwap(ctx context.Context, revision int64, item models.IntegrationConnection) error {
	if s.fail {
		return errors.New("private persistence failure")
	}
	err := s.IntegrationConnectionMemoryStore.CompareAndSwap(ctx, revision, item)
	if err == nil && s.ambiguous {
		return errors.New("ambiguous write")
	}
	return err
}
func TestIntegrationMutationPersistenceFailureAndAmbiguousRetry(t *testing.T) {
	store := &lifecycleFailureStore{IntegrationConnectionMemoryStore: repositories.NewIntegrationConnectionMemoryStore()}
	s, w, actor, _, first := lifecycleFixture(t, store)
	id, _ := primitive.ObjectIDFromHex(first.ID)
	store.fail = true
	_, err := s.Revoke(t.Context(), w, id, actor, "remove", first.Revision)
	require.Error(t, err)
	current, err := s.Get(t.Context(), w, id)
	require.NoError(t, err)
	require.True(t, current.CredentialConfigured)
	require.Nil(t, current.RevokedAt)
	store.fail = false
	store.ambiguous = true
	_, err = s.Revoke(t.Context(), w, id, actor, "remove", first.Revision)
	require.Error(t, err)
	store.ambiguous = false
	current, err = s.Revoke(t.Context(), w, id, actor, "remove", first.Revision)
	require.NoError(t, err)
	require.NotNil(t, current.RevokedAt)
}

type failedLifecycleAdapter struct{}

func (failedLifecycleAdapter) Provider() string { return "fixture" }
func (failedLifecycleAdapter) Check(context.Context, map[string]string) (IntegrationCheckResult, error) {
	return IntegrationCheckResult{}, errors.New("secret=provider-private-secret")
}
func TestIntegrationCheckNormalizesAndRedactsProviderFailure(t *testing.T) {
	s, w, actor, _, first := lifecycleFixture(t, repositories.NewIntegrationConnectionMemoryStore())
	id, _ := primitive.ObjectIDFromHex(first.ID)
	s.adapters["fixture"] = failedLifecycleAdapter{}
	response, err := s.Test(t.Context(), w, id, actor, "failure", first.Revision)
	require.NoError(t, err)
	require.Equal(t, models.IntegrationDisconnected, response.Status)
	require.Empty(t, response.Capabilities)
	raw, _ := json.Marshal(response)
	require.NotContains(t, string(raw), "provider-private-secret")
	s.adapters["fixture"] = FakeIntegrationAdapter{ProviderName: "fixture", Result: IntegrationCheckResult{Status: "invented-success"}}
	response, err = s.Test(t.Context(), w, id, actor, "unknown", response.Revision)
	require.NoError(t, err)
	require.Equal(t, models.IntegrationDegraded, response.Status)
}
func TestIntegrationDetectDiscardsResultAfterConcurrentRotationOrRemoval(t *testing.T) {
	for _, remove := range []bool{false, true} {
		t.Run(fmt.Sprint(remove), func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var blocking atomic.Bool
			adapter, credentials := fixtureOpenCost(t, func(w http.ResponseWriter, r *http.Request) {
				if blocking.Load() {
					close(started)
					<-release
				}
				_, _ = fmt.Fprint(w, `{"version":"v1.119.0"}`)
			})
			cipher, _ := NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
			store := repositories.NewIntegrationConnectionMemoryStore()
			connections := NewIntegrationConnectionService(store, cipher, adapter)
			w, actor := primitive.NewObjectID(), primitive.NewObjectID()
			first, err := connections.Create(t.Context(), w, actor, "create", models.CreateIntegrationConnectionRequest{Provider: OpenCostProvider, Name: "Costs", Credentials: credentials})
			require.NoError(t, err)
			id, _ := primitive.ObjectIDFromHex(first.ID)
			blocking.Store(true)
			done := make(chan error, 1)
			go func() {
				_, err := NewOpenCostCostService(store, cipher, adapter).Detect(t.Context(), w, id)
				done <- err
			}()
			<-started
			if remove {
				_, err = connections.Revoke(t.Context(), w, id, actor, "remove", first.Revision)
			} else {
				// The mutation check is independently unavailable; it must still
				// invalidate the old credential's successful in-flight request.
				delete(connections.adapters, OpenCostProvider)
				replacement := map[string]string{"baseUrl": credentials["baseUrl"], "currency": "USD", "token": "replacement-private-token"}
				_, err = connections.Update(t.Context(), w, id, actor, "rotate", first.Revision, models.UpdateIntegrationConnectionRequest{Credentials: replacement})
			}
			require.NoError(t, err)
			close(release)
			if remove {
				require.ErrorIs(t, <-done, ErrIntegrationRevoked)
			} else {
				require.ErrorIs(t, <-done, ErrIntegrationConflict)
			}
		})
	}
}

type blockingLifecycleAdapter struct{ started, release chan struct{} }

func (blockingLifecycleAdapter) Provider() string { return "fixture" }
func (a blockingLifecycleAdapter) Check(context.Context, map[string]string) (IntegrationCheckResult, error) {
	close(a.started)
	<-a.release
	return IntegrationCheckResult{Status: models.IntegrationHealthy}, nil
}
func TestConcurrentHealthCheckCannotResurrectRevokedConnection(t *testing.T) {
	s, w, actor, _, first := lifecycleFixture(t, repositories.NewIntegrationConnectionMemoryStore())
	id, _ := primitive.ObjectIDFromHex(first.ID)
	adapter := blockingLifecycleAdapter{make(chan struct{}), make(chan struct{})}
	s.adapters["fixture"] = adapter
	done := make(chan error, 1)
	go func() { _, err := s.Test(t.Context(), w, id, actor, "slow-check", first.Revision); done <- err }()
	<-adapter.started
	_, err := s.Revoke(t.Context(), w, id, actor, "remove", first.Revision)
	require.NoError(t, err)
	close(adapter.release)
	require.ErrorIs(t, <-done, ErrIntegrationConflict)
	current, err := s.Get(t.Context(), w, id)
	require.NoError(t, err)
	require.NotNil(t, current.RevokedAt)
	require.False(t, current.CredentialConfigured)
	require.Equal(t, models.IntegrationDisconnected, current.Status)
}
func TestIntegrationReceiptBoundsAndExpirationDoNotRepeatMutations(t *testing.T) {
	s, w, actor, _, first := lifecycleFixture(t, repositories.NewIntegrationConnectionMemoryStore())
	id, _ := primitive.ObjectIDFromHex(first.ID)
	base := s.now()
	s.now = func() time.Time { return base }
	name := "Changed"
	request := models.UpdateIntegrationConnectionRequest{Name: &name}
	current := first
	for index := 0; index < integrationReceiptLimit; index++ {
		var err error
		current, err = s.Update(t.Context(), w, id, actor, fmt.Sprintf("bounded-%d", index), current.Revision, request)
		require.NoError(t, err)
	}
	_, err := s.Update(t.Context(), w, id, actor, "overflow", current.Revision, request)
	require.ErrorIs(t, err, ErrIntegrationMutationLimit)
	s.now = func() time.Time { return base.Add(25 * time.Hour) }
	_, err = s.Update(t.Context(), w, id, actor, "bounded-0", first.Revision, request)
	require.ErrorIs(t, err, ErrIntegrationConflict)
	current, err = s.Update(t.Context(), w, id, actor, "after-expiry", current.Revision, request)
	require.NoError(t, err)
	require.Equal(t, first.Revision+integrationReceiptLimit+1, current.Revision)
}
func TestIntegrationPrivateCompletedResultInvalidatedByRemoval(t *testing.T) {
	s, _, reg, sess, credential := costServiceFixture(t)
	store := repositories.NewIntegrationConnectionMemoryStore()
	connection := models.IntegrationConnection{ID: primitive.NewObjectID(), WorkspaceID: reg.WorkspaceID, EnvironmentID: reg.EnvironmentID, AgentRegistrationID: reg.ID, Provider: OpenCostProvider, Transport: "agent", Revision: 1}
	require.NoError(t, store.Insert(t.Context(), connection))
	s.WithConnections(store)
	s.tasks = &rotatingCostResultStore{costTestStore: s.tasks.(*costTestStore), rotate: func() {
		connections := NewIntegrationConnectionService(store, testCipher{"unused"})
		_, err := connections.Revoke(t.Context(), reg.WorkspaceID, connection.ID, primitive.NewObjectID(), "remove", 1)
		require.NoError(t, err)
	}}
	ctx, cancel := context.WithTimeout(agentCostConnectionContext(t.Context(), connection), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, _, err := s.Request(ctx, models.AgentCostRequest{Operation: "installInfo"}); done <- err }()
	task := waitCostTask(t, s, sess, credential)
	result := models.AgentCostResult{StatusCode: 200, Body: json.RawMessage(`{"version":"1.120.0"}`)}
	require.NoError(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, credential, result))
	require.ErrorIs(t, <-done, ErrOpenCostDisconnected)
	require.ErrorIs(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, credential, result), ErrOpenCostDisconnected)
}
