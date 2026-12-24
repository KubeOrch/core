package services

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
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
		http.Redirect(w, r, downstream.URL+"/private-response", http.StatusFound)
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

func TestNotificationMongoLegacyDeliveryCannotReadClaimOrSend(t *testing.T) {
	s, coll := notificationMongoFixture(t)
	owner, workflow := primitive.NewObjectID(), primitive.NewObjectID()
	workflows := coll.Database().Collection("workflows")
	lease := primitive.NewObjectID()
	original := bson.D{{Key: "_id", Value: workflow}, {Key: "owner_id", Value: owner}, {Key: "legacy_read_leases", Value: bson.A{lease}}, {Key: "private", Value: "old-graph-must-not-be-read"}}
	_, err := workflows.InsertOne(t.Context(), original)
	require.NoError(t, err)
	before, err := workflows.FindOne(t.Context(), bson.M{"_id": workflow}).Raw()
	require.NoError(t, err)
	var sourceCalls atomic.Int64
	s.legacySource = func(context.Context, primitive.ObjectID, models.AlertRuleType, map[string]interface{}) (func(), error) {
		sourceCalls.Add(1)
		return nil, errors.New("must not consult legacy authority")
	}
	// Even a nil store/event cannot cause a lookup or old source lease acquisition.
	s.store = nil
	require.ErrorIs(t, s.deliverLegacy(t.Context(), owner, primitive.NewObjectID(), nil), ErrAlertSourceUnauthorized)
	release, err := acquireLegacyAlertSourceCollections(t.Context(), workflows, nil, owner, models.AlertRuleTypeWorkflow, map[string]interface{}{"workflow_id": workflow.Hex()})
	require.ErrorIs(t, err, ErrAlertSourceUnauthorized)
	require.Nil(t, release)
	after, err := workflows.FindOne(t.Context(), bson.M{"_id": workflow}).Raw()
	require.NoError(t, err)
	require.Equal(t, before, after, "old read leases and raw graph must remain unchanged")
	require.Zero(t, sourceCalls.Load())
}
