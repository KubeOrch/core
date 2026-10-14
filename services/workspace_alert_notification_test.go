package services

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestWorkspaceAlertAutomaticChannelRevisionAndSharedFence(t *testing.T) {
	if os.Getenv("NOTIFICATION_TEST_MONGO_URI") == "" && os.Getenv("ALERT_TEST_MONGO_URI") != "" {
		t.Setenv("NOTIFICATION_TEST_MONGO_URI", os.Getenv("ALERT_TEST_MONGO_URI"))
	}
	s, _ := notificationMongoFixture(t)
	var calls atomic.Int64
	entered := make(chan struct{}, 1)
	resume := make(chan struct{})
	var release sync.Once
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, "Bearer fixture-secret", r.Header.Get("Authorization"))
		var payload map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
		require.Equal(t, "An observed Pod has phase Failed.", payload["message"])
		if calls.Load() == 1 {
			entered <- struct{}{}
			<-resume
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	defer release.Do(func() { close(resume) })
	t.Setenv("NOTIFICATION_ALLOWED_ORIGINS", receiver.URL)
	scope := NotificationChannelScope{WorkspaceID: primitive.NewObjectID(), UserID: primitive.NewObjectID()}
	channel, err := s.Create(t.Context(), scope, "automatic-create-key", notificationFixtureRequest(receiver.URL))
	require.NoError(t, err)
	rule, object, at := workspaceAlertFactFixture()
	rule.WorkspaceID = scope.WorkspaceID
	event, _, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	event.FiredAt = at
	payload, err := workspaceAlertNotification(event)
	require.NoError(t, err)
	completed := make(chan error, 1)
	go func() { completed <- s.deliverAutomatic(t.Context(), scope, channel.ID, channel.Revision, payload) }()
	select {
	case <-entered:
	case err := <-completed:
		t.Fatalf("automatic send did not reach fixture: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("automatic send did not reach fixture before its deadline")
	}
	enabled := true
	_, err = s.Update(t.Context(), scope, channel.ID, channel.Revision, NotificationChannelRequest{Name: "renamed", Type: models.NotifChannelWebhook, Enabled: &enabled})
	require.ErrorIs(t, err, ErrChannelConflict)
	require.ErrorIs(t, s.Test(t.Context(), scope, channel.ID, channel.Revision, "manual-conflict"), ErrChannelConflict)
	require.ErrorIs(t, s.deliverAutomatic(t.Context(), scope, channel.ID, channel.Revision, payload), ErrChannelConflict)
	release.Do(func() { close(resume) })
	require.NoError(t, <-completed)
	current, err := s.Get(t.Context(), scope, channel.ID)
	require.NoError(t, err)
	require.Equal(t, channel.Revision, current.Revision, "automatic delivery is not a credential revision")
	object.UID = "32e75967-8b4d-41bc-8757-d7a4786ecc37"
	second, _, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	second.FiredAt = at
	payload, err = workspaceAlertNotification(second)
	require.NoError(t, err)
	require.NoError(t, s.deliverAutomatic(t.Context(), scope, channel.ID, channel.Revision, payload))
	require.Equal(t, int64(2), calls.Load())
	_, err = s.Update(t.Context(), scope, channel.ID, channel.Revision, NotificationChannelRequest{Name: "renamed", Type: models.NotifChannelWebhook, Enabled: &enabled})
	require.NoError(t, err)
	require.ErrorIs(t, s.deliverAutomatic(t.Context(), scope, channel.ID, channel.Revision, payload), ErrChannelConflict)
	require.Equal(t, int64(2), calls.Load(), "a rotated channel must not silently accept an old reference")
	wrong := scope
	wrong.WorkspaceID = primitive.NewObjectID()
	require.ErrorIs(t, s.deliverAutomatic(t.Context(), wrong, channel.ID, current.Revision, payload), ErrChannelConflict)
	require.Equal(t, int64(2), calls.Load())
}
