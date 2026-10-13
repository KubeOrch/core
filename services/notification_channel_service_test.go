package services

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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

func notificationTestCipher(t *testing.T) *AESCredentialCipher {
	t.Helper()
	c, err := NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
	require.NoError(t, err)
	return c
}
func TestNotificationEncryptionAndBinding(t *testing.T) {
	s := NewNotificationChannelService(nil, notificationTestCipher(t))
	ch := models.NotificationChannel{ID: primitive.NewObjectID(), UserID: primitive.NewObjectID(), WorkspaceID: primitive.NewObjectID(), Type: models.NotifChannelWebhook}
	values := map[string]interface{}{"url": "https://private-url/secret-path", "headers": map[string]interface{}{"Authorization": "Bearer private-token"}}
	enc, err := s.seal(ch, values)
	require.NoError(t, err)
	require.NotContains(t, enc, "private-token")
	ch.EncryptedConfig = enc
	raw, err := s.open(ch)
	require.NoError(t, err)
	require.Equal(t, values, raw)
	rawJSON, err := json.Marshal(ch)
	require.NoError(t, err)
	require.NotContains(t, string(rawJSON), "config")
	require.NotContains(t, string(rawJSON), enc)
	copied := ch
	copied.WorkspaceID = primitive.NewObjectID()
	_, err = s.open(copied)
	require.ErrorIs(t, err, ErrChannelEncryption)
	copied = ch
	copied.UserID = primitive.NewObjectID()
	_, err = s.open(copied)
	require.ErrorIs(t, err, ErrChannelEncryption)
	copied = ch
	copied.ID = primitive.NewObjectID()
	_, err = s.open(copied)
	require.ErrorIs(t, err, ErrChannelEncryption)
	copied = ch
	copied.Type = models.NotifChannelSlack
	_, err = s.open(copied)
	require.ErrorIs(t, err, ErrChannelEncryption)
	_, err = NewNotificationChannelService(nil, UnconfiguredCredentialCipher{}).seal(ch, values)
	require.ErrorIs(t, err, ErrChannelEncryption)
	_, err = NewNotificationChannelService(nil, UnconfiguredCredentialCipher{}).open(ch)
	require.ErrorIs(t, err, ErrChannelEncryption)
	ch.Config = values
	require.True(t, channelDTO(ch).RequiresCredentialReplacement)
	require.False(t, channelDTO(ch).CredentialsConfigured)
	_, err = s.open(ch)
	require.ErrorIs(t, err, ErrChannelLegacy)
	ch.EncryptedConfig = ""
	_, err = s.open(ch)
	require.ErrorIs(t, err, ErrChannelLegacy)
}

func TestNotificationApprovedTransportRedactsAndRejectsRedirects(t *testing.T) {
	var calls atomic.Int64
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(200) }))
	defer downstream.Close()
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer fixture-secret", r.Header.Get("Authorization"))
		data, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.Contains(t, string(data), "test")
		http.Redirect(w, r, downstream.URL+"/private-response", 302)
	}))
	defer receiver.Close()
	t.Setenv("NOTIFICATION_ALLOWED_ORIGINS", receiver.URL+","+downstream.URL)
	err := notificationPostJSON(t.Context(), receiver.URL+"/secret-path?token=fixture-secret", map[string]interface{}{"test": true}, map[string]string{"Authorization": "Bearer fixture-secret"})
	require.ErrorIs(t, err, ErrChannelDelivery)
	require.NotContains(t, err.Error(), "fixture-secret")
	require.Zero(t, calls.Load())
	for _, endpoint := range []string{"file:///etc/passwd", "http://169.254.169.254/latest", "https://user:pass@hooks.slack.com/service", "http://127.0.0.1:1/", "https://example.com/"} {
		_, _, err := notificationOriginPolicy(endpoint)
		require.ErrorIs(t, err, ErrChannelInvalid, endpoint)
	}
	for _, headers := range []map[string]interface{}{{"Host": "localhost"}, {"X-Forwarded-Host": "localhost"}, {"Authorization": "secret\r\nOther: value"}, {"X-Original-URL": "file:///secret"}} {
		_, err := notificationHeaders(headers)
		require.ErrorIs(t, err, ErrChannelInvalid)
	}
	require.ErrorIs(t, validateNotificationConfig("email", map[string]interface{}{}), ErrChannelInvalid)
	require.ErrorIs(t, validateNotificationConfig(models.NotifChannelTelegram, map[string]interface{}{"bot_token": "x/../secret", "chat_id": "123"}), ErrChannelInvalid)
}

func notificationMongoFixture(t *testing.T) (*NotificationChannelService, *mongo.Collection) {
	t.Helper()
	uri := os.Getenv("NOTIFICATION_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set NOTIFICATION_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("notification_test_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	coll := db.Collection("notification_channels")
	return NewNotificationChannelService(repositories.NewNotificationChannelRepositoryWithCollection(coll), notificationTestCipher(t)), coll
}
func notificationFixtureRequest(url string) NotificationChannelRequest {
	return NotificationChannelRequest{Name: "Fixture", Type: models.NotifChannelWebhook, Config: map[string]interface{}{"url": url + "/secret-path", "headers": map[string]interface{}{"Authorization": "Bearer fixture-secret"}}}
}

func TestNotificationMongoSecretCRUDAndCAS(t *testing.T) {
	s, coll := notificationMongoFixture(t)
	t.Setenv("NOTIFICATION_ALLOWED_ORIGINS", "http://127.0.0.1:12345")
	scope := NotificationChannelScope{WorkspaceID: primitive.NewObjectID(), UserID: primitive.NewObjectID()}
	req := notificationFixtureRequest("http://127.0.0.1:12345")
	first, err := s.Create(t.Context(), scope, "fixture-create-key", req)
	require.NoError(t, err)
	again, err := NewNotificationChannelService(s.store, s.cipher).Create(t.Context(), scope, "fixture-create-key", req)
	require.NoError(t, err)
	require.True(t, again.CreateReplayed)
	again.CreateReplayed = false
	require.Equal(t, first, again)
	changed := req
	changed.Name = "Different"
	_, err = s.Create(t.Context(), scope, "fixture-create-key", changed)
	require.ErrorIs(t, err, ErrChannelConflict)
	var raw bson.M
	require.NoError(t, coll.FindOne(t.Context(), bson.M{"_id": first.ID}).Decode(&raw))
	require.NotContains(t, raw, "config")
	data, _ := json.Marshal(raw)
	require.NotContains(t, string(data), "fixture-secret")
	require.NotContains(t, string(data), "secret-path")
	dto, _ := json.Marshal(first)
	require.NotContains(t, string(dto), "config")
	require.NotContains(t, string(dto), "fixture-secret")
	_, err = s.Get(t.Context(), NotificationChannelScope{UserID: scope.UserID}, first.ID)
	require.ErrorIs(t, err, ErrChannelNotFound)
	_, err = s.Get(t.Context(), NotificationChannelScope{WorkspaceID: primitive.NewObjectID(), UserID: scope.UserID}, first.ID)
	require.ErrorIs(t, err, ErrChannelNotFound)
	metadata := req
	metadata.Config = nil
	metadata.Name = "Metadata only"
	updated, err := s.Update(t.Context(), scope, first.ID, first.Revision, metadata)
	require.NoError(t, err)
	stored, err := s.store.Find(t.Context(), scope, first.ID)
	require.NoError(t, err)
	config, err := s.open(stored)
	require.NoError(t, err)
	require.Equal(t, req.Config, config)
	metadata.Config = map[string]interface{}{}
	_, err = s.Update(t.Context(), scope, first.ID, updated.Revision, metadata)
	require.ErrorIs(t, err, ErrChannelInvalid)
	var won atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := s.Update(t.Context(), scope, first.ID, updated.Revision, req)
			if e == nil {
				won.Add(1)
			} else {
				require.ErrorIs(t, e, ErrChannelConflict)
			}
		}()
	}
	wg.Wait()
	require.Equal(t, int64(1), won.Load())
	_, err = NewNotificationChannelService(s.store, UnconfiguredCredentialCipher{}).Update(t.Context(), scope, first.ID, updated.Revision+1, req)
	require.ErrorIs(t, err, ErrChannelEncryption)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.Update(canceled, scope, first.ID, updated.Revision+1, req)
	require.Error(t, err)
}

func TestNotificationMongoDeliveryFencingAndMigration(t *testing.T) {
	s, coll := notificationMongoFixture(t)
	var calls atomic.Int64
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		entered <- struct{}{}
		<-release
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	t.Setenv("NOTIFICATION_ALLOWED_ORIGINS", receiver.URL)
	scope := NotificationChannelScope{UserID: primitive.NewObjectID()}
	req := notificationFixtureRequest(receiver.URL)
	first, err := s.Create(t.Context(), scope, "fixture-delivery-key", req)
	require.NoError(t, err)
	sent := make(chan error, 1)
	go func() { sent <- s.Test(t.Context(), scope, first.ID, first.Revision, "fixture-test-key") }()
	<-entered
	current, err := s.Get(t.Context(), scope, first.ID)
	require.NoError(t, err)
	require.Equal(t, first.Revision+1, current.Revision)
	_, err = s.Update(t.Context(), scope, first.ID, current.Revision, req)
	require.ErrorIs(t, err, ErrChannelConflict)
	require.ErrorIs(t, s.Revoke(t.Context(), scope, first.ID, current.Revision), ErrChannelConflict)
	target := NotificationChannelScope{WorkspaceID: primitive.NewObjectID(), UserID: scope.UserID}
	_, err = s.Migrate(t.Context(), target, first.ID, current.Revision, req)
	require.ErrorIs(t, err, ErrChannelConflict)
	close(release)
	require.NoError(t, <-sent)
	restarted := NewNotificationChannelService(s.store, s.cipher)
	require.ErrorIs(t, restarted.Test(t.Context(), scope, first.ID, first.Revision, "fixture-test-key"), ErrChannelConflict)
	require.Equal(t, int64(1), calls.Load())
	migrated, err := s.Migrate(t.Context(), target, first.ID, current.Revision, req)
	require.NoError(t, err)
	require.False(t, migrated.Enabled)
	require.ErrorIs(t, s.Test(t.Context(), target, first.ID, migrated.Revision, "disabled-test-key"), ErrChannelConflict)
	_, err = s.Get(t.Context(), scope, first.ID)
	require.ErrorIs(t, err, ErrChannelNotFound)
	require.ErrorIs(t, s.deliverLegacy(t.Context(), scope.UserID, first.ID, &models.AlertEvent{ID: primitive.NewObjectID()}), ErrChannelNotFound)
	require.NoError(t, s.Revoke(t.Context(), target, first.ID, migrated.Revision))
	_, err = s.Create(t.Context(), scope, "fixture-delivery-key", req)
	require.ErrorIs(t, err, ErrChannelConflict)
	var raw bson.M
	require.NoError(t, coll.FindOne(t.Context(), bson.M{"_id": first.ID}).Decode(&raw))
	require.Equal(t, "", raw["encrypted_config"])
	require.NotContains(t, raw, "config")
	// Legacy plaintext cannot send or be silently re-used, and only its original
	// owner can atomically claim it into a workspace with replacement credentials.
	legacy := models.NotificationChannel{ID: primitive.NewObjectID(), UserID: scope.UserID, Type: models.NotifChannelWebhook, Name: "Legacy", Config: req.Config, Enabled: true}
	_, err = coll.InsertOne(t.Context(), legacy)
	require.NoError(t, err)
	dto, err := s.Get(t.Context(), scope, legacy.ID)
	require.NoError(t, err)
	require.True(t, dto.RequiresCredentialReplacement)
	require.ErrorIs(t, s.Test(t.Context(), scope, legacy.ID, 0, "legacy-test-key"), ErrChannelConflict)
	stranger := target
	stranger.UserID = primitive.NewObjectID()
	_, err = s.Migrate(t.Context(), stranger, legacy.ID, 0, req)
	require.ErrorIs(t, err, ErrChannelNotFound)
	missing := req
	missing.Config = nil
	_, err = s.Migrate(t.Context(), target, legacy.ID, 0, missing)
	require.ErrorIs(t, err, ErrChannelInvalid)
	_, err = s.Migrate(t.Context(), target, legacy.ID, 0, req)
	require.NoError(t, err)
	require.NoError(t, coll.FindOne(t.Context(), bson.M{"_id": legacy.ID}).Decode(&raw))
	require.NotContains(t, raw, "config")
	require.Equal(t, int64(1), calls.Load())
}

type notificationFailingStore struct {
	NotificationChannelStore
	insertErr error
	claimErr  error
}

func (s notificationFailingStore) Insert(context.Context, models.NotificationChannel) error {
	return s.insertErr
}
func (s notificationFailingStore) Claim(context.Context, NotificationChannelScope, primitive.ObjectID, int64, string, string, time.Time) (models.NotificationChannel, error) {
	return models.NotificationChannel{}, s.claimErr
}
func TestNotificationMongoPersistenceFailureDoesNotSend(t *testing.T) {
	s, _ := notificationMongoFixture(t)
	var calls atomic.Int64
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(204) }))
	defer receiver.Close()
	t.Setenv("NOTIFICATION_ALLOWED_ORIGINS", receiver.URL)
	scope := NotificationChannelScope{UserID: primitive.NewObjectID()}
	req := notificationFixtureRequest(receiver.URL)
	first, err := s.Create(t.Context(), scope, "persistence-create-key", req)
	require.NoError(t, err)
	failure := errors.New("fixture database unavailable with secret-data")
	broken := NewNotificationChannelService(notificationFailingStore{NotificationChannelStore: s.store, insertErr: failure, claimErr: failure}, s.cipher)
	_, err = broken.Create(t.Context(), scope, "another-create-key", req)
	require.ErrorIs(t, err, failure)
	require.ErrorIs(t, broken.Test(t.Context(), scope, first.ID, first.Revision, "failed-send-key"), failure)
	require.Zero(t, calls.Load())
	missingKey := NewNotificationChannelService(s.store, UnconfiguredCredentialCipher{})
	require.ErrorIs(t, missingKey.Test(t.Context(), scope, first.ID, first.Revision, "missing-key-test"), ErrChannelEncryption)
	require.Zero(t, calls.Load())
}

func TestNotificationMongoAutomaticDeliveryProvesCanonicalSourceAndFencesMigration(t *testing.T) {
	s, coll := notificationMongoFixture(t)
	workflows := coll.Database().Collection("workflows")
	clusters := coll.Database().Collection("clusters")
	owner, foreignOwner := primitive.NewObjectID(), primitive.NewObjectID()
	workflow := primitive.NewObjectID()
	_, err := workflows.InsertOne(t.Context(), bson.M{"_id": workflow, "owner_id": owner})
	require.NoError(t, err)
	source := map[string]interface{}{"workflow_id": workflow.Hex()}
	release, err := acquireLegacyAlertSourceCollections(t.Context(), workflows, clusters, owner, models.AlertRuleTypeWorkflow, source)
	require.NoError(t, err)
	// The same canonical migration condition as workspace workflows cannot claim
	// a definition while notification delivery has a shared read lease.
	result, err := workflows.UpdateOne(t.Context(), LegacyWorkflowFilter(bson.M{"_id": workflow, "legacy_read_leases.0": bson.M{"$exists": false}}), bson.M{"$set": bson.M{"workspace_id": primitive.NewObjectID()}})
	require.NoError(t, err)
	require.Zero(t, result.MatchedCount)
	release()
	_, err = acquireLegacyAlertSourceCollections(t.Context(), workflows, clusters, foreignOwner, models.AlertRuleTypeWorkflow, source)
	require.ErrorIs(t, err, ErrAlertSourceUnauthorized)
	_, err = acquireLegacyAlertSourceCollections(t.Context(), workflows, clusters, owner, models.AlertRuleTypeWorkflow, map[string]interface{}{})
	require.ErrorIs(t, err, ErrAlertSourceUnauthorized)
	var calls atomic.Int64
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(204) }))
	defer receiver.Close()
	t.Setenv("NOTIFICATION_ALLOWED_ORIGINS", receiver.URL)
	s.legacySource = func(ctx context.Context, owner primitive.ObjectID, kind models.AlertRuleType, details map[string]interface{}) (func(), error) {
		return acquireLegacyAlertSourceCollections(ctx, workflows, clusters, owner, kind, details)
	}
	channel, err := s.Create(t.Context(), NotificationChannelScope{UserID: owner}, "source-create-key", notificationFixtureRequest(receiver.URL))
	require.NoError(t, err)
	event := &models.AlertEvent{ID: primitive.NewObjectID(), RuleType: models.AlertRuleTypeWorkflow, WorkflowID: workflow.Hex(), Message: "Authorized fixture event", FiredAt: time.Now().UTC()}
	require.NoError(t, s.deliverLegacy(t.Context(), owner, channel.ID, event))
	require.Equal(t, int64(1), calls.Load())
	foreignWorkflow := primitive.NewObjectID()
	_, err = workflows.InsertOne(t.Context(), bson.M{"_id": foreignWorkflow, "owner_id": foreignOwner})
	require.NoError(t, err)
	event.WorkflowID = foreignWorkflow.Hex()
	event.ID = primitive.NewObjectID()
	require.ErrorIs(t, s.deliverLegacy(t.Context(), owner, channel.ID, event), ErrAlertSourceUnauthorized)
	_, err = workflows.UpdateOne(t.Context(), bson.M{"_id": workflow}, bson.M{"$set": bson.M{"workspace_id": primitive.NewObjectID()}})
	require.NoError(t, err)
	event.WorkflowID = workflow.Hex()
	require.ErrorIs(t, s.deliverLegacy(t.Context(), owner, channel.ID, event), ErrAlertSourceUnauthorized)
	require.Equal(t, int64(1), calls.Load())
	cluster := primitive.NewObjectID()
	_, err = clusters.InsertOne(t.Context(), bson.M{"_id": cluster, "user_id": owner, "name": "fixture-cluster"})
	require.NoError(t, err)
	source = map[string]interface{}{"cluster_id": cluster.Hex()}
	release, err = acquireLegacyAlertSourceCollections(t.Context(), workflows, clusters, owner, models.AlertRuleTypeCluster, source)
	require.NoError(t, err)
	release()
	_, err = acquireLegacyAlertSourceCollections(t.Context(), workflows, clusters, foreignOwner, models.AlertRuleTypeCluster, source)
	require.ErrorIs(t, err, ErrAlertSourceUnauthorized)
	_, err = clusters.UpdateOne(t.Context(), bson.M{"_id": cluster}, bson.M{"$set": bson.M{"workspace_id": primitive.NewObjectID()}})
	require.NoError(t, err)
	_, err = acquireLegacyAlertSourceCollections(t.Context(), workflows, clusters, owner, models.AlertRuleTypeCluster, source)
	require.ErrorIs(t, err, ErrAlertSourceUnauthorized)
}
