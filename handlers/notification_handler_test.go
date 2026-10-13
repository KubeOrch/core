package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type notificationHandlerStore struct {
	row   models.NotificationChannel
	calls int
	err   error
}

func (s *notificationHandlerStore) Insert(_ context.Context, row models.NotificationChannel) error {
	s.calls++
	s.row = row
	return s.err
}
func (s *notificationHandlerStore) Find(_ context.Context, scope models.NotificationChannelScope, id primitive.ObjectID) (models.NotificationChannel, error) {
	s.calls++
	if s.err != nil {
		return models.NotificationChannel{}, s.err
	}
	if s.row.ID != id || s.row.WorkspaceID != scope.WorkspaceID {
		return models.NotificationChannel{}, models.ErrNotificationChannelNotFound
	}
	return s.row, nil
}
func (s *notificationHandlerStore) List(_ context.Context, scope models.NotificationChannelScope) ([]models.NotificationChannel, error) {
	s.calls++
	if s.row.ID.IsZero() || s.row.WorkspaceID != scope.WorkspaceID {
		return []models.NotificationChannel{}, s.err
	}
	return []models.NotificationChannel{s.row}, s.err
}
func (s *notificationHandlerStore) Swap(context.Context, models.NotificationChannelScope, int64, models.NotificationChannel) error {
	s.calls++
	return s.err
}
func (s *notificationHandlerStore) Claim(context.Context, models.NotificationChannelScope, primitive.ObjectID, int64, string, string, time.Time) (models.NotificationChannel, error) {
	s.calls++
	return models.NotificationChannel{}, models.ErrNotificationChannelConflict
}
func (s *notificationHandlerStore) Release(context.Context, primitive.ObjectID, string) error {
	return nil
}

func notificationHandlerRouter(t *testing.T, role models.MembershipRole, token bool) (*gin.Engine, primitive.ObjectID, *notificationHandlerStore, *auditRecorderStub) {
	t.Helper()
	t.Setenv("NOTIFICATION_ALLOWED_ORIGINS", "http://127.0.0.1:12345")
	gin.SetMode(gin.TestMode)
	workspace, actor := primitive.NewObjectID(), primitive.NewObjectID()
	store := &notificationHandlerStore{}
	cipher, err := services.NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
	require.NoError(t, err)
	handler := &NotificationHandler{Service: services.NewNotificationChannelService(store, cipher)}
	audit := &auditRecorderStub{}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", actor.Hex())
		if token {
			c.Set("apiTokenId", primitive.NewObjectID().Hex())
		}
	})
	scoped := router.Group("/v1/api/workspaces/:workspaceId/notification-channels")
	scoped.Use(middleware.WorkspaceAuthorizationMiddleware(stubWorkspaceMembershipResolver{find: func(_ context.Context, w, u primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: role, Status: models.MembershipStatusActive}, true, nil
	}}), middleware.WorkspaceRoleMiddleware(), middleware.SessionIdentityOnly())
	scoped.GET("", handler.ListChannels)
	scoped.GET("/legacy", handler.LegacyChannels)
	scoped.GET("/:id", handler.GetChannel)
	scoped.POST("", AuditedMutation(audit, "notification_channel.created", handler.CreateChannel))
	scoped.POST("/migrate", AuditedMutation(audit, "notification_channel.migrated", handler.MigrateChannel))
	scoped.PUT("/:id", AuditedMutation(audit, "notification_channel.updated", handler.UpdateChannel))
	scoped.DELETE("/:id", AuditedMutation(audit, "notification_channel.revoked", handler.DeleteChannel))
	scoped.POST("/:id/test", AuditedMutation(audit, "notification_channel.tested", handler.TestChannel))
	return router, workspace, store, audit
}
func notificationHTTP(router *gin.Engine, method, path, body, revision string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "fixture-operation-key")
	req.Header.Set("If-Match", revision)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	return response
}
func TestNotificationHTTPConfidentialityAuditAndScopedDenials(t *testing.T) {
	router, w, store, audit := notificationHandlerRouter(t, models.MembershipRoleOwner, false)
	root := "/v1/api/workspaces/" + w.Hex() + "/notification-channels"
	created := notificationHTTP(router, "POST", root, `{"name":"Alerts","type":"webhook","config":{"url":"http://127.0.0.1:12345/private-secret-path","headers":{"Authorization":"Bearer private-secret"}}}`, "")
	require.Equal(t, 201, created.Code, created.Body.String())
	require.NotContains(t, created.Body.String(), "private-secret")
	require.NotContains(t, created.Body.String(), "config")
	require.Equal(t, "no-store", created.Header().Get("Cache-Control"))
	var decoded struct {
		Channel services.NotificationChannelResponse `json:"channel"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &decoded))
	path := root + "/" + decoded.Channel.ID.Hex()
	require.Equal(t, 404, notificationHTTP(router, "GET", "/v1/api/workspaces/"+primitive.NewObjectID().Hex()+"/notification-channels/"+decoded.Channel.ID.Hex(), "", "").Code)
	require.Equal(t, 428, notificationHTTP(router, "DELETE", path, "", "").Code)
	malformed := notificationHTTP(router, "PUT", path, `{"name":"Alerts","type":"webhook","private-secret-field":"secret"}`, "1")
	require.Equal(t, 400, malformed.Code)
	require.NotContains(t, malformed.Body.String(), "private-secret")
	store.err = errors.New("database provider failure at https://private-secret-url")
	failed := notificationHTTP(router, "GET", path, "", "")
	require.Equal(t, 500, failed.Code)
	require.NotContains(t, failed.Body.String(), "private-secret")
	raw, _ := json.Marshal(audit.events)
	require.NotContains(t, string(raw), "private-secret")
	require.True(t, models.ValidAuditAction("notification_channel.created"))
	require.True(t, models.ValidAuditResourceType("notification_channel"))
	require.Equal(t, decoded.Channel.ID, audit.events[1].ResourceID)
}
func TestNotificationHTTPAllManagementRequiresOwnerAdminSession(t *testing.T) {
	for _, role := range []models.MembershipRole{models.MembershipRoleViewer, models.MembershipRoleOperator, models.MembershipRoleMember} {
		router, w, store, audit := notificationHandlerRouter(t, role, false)
		root := "/v1/api/workspaces/" + w.Hex() + "/notification-channels"
		for _, target := range []struct{ method, suffix string }{{"GET", ""}, {"GET", "/legacy"}, {"GET", "/" + primitive.NewObjectID().Hex()}, {"POST", ""}, {"POST", "/migrate"}, {"PUT", "/" + primitive.NewObjectID().Hex()}, {"DELETE", "/" + primitive.NewObjectID().Hex()}, {"POST", "/" + primitive.NewObjectID().Hex() + "/test"}} {
			require.Equal(t, 403, notificationHTTP(router, target.method, root+target.suffix, `{}`, "0").Code)
		}
		require.Zero(t, store.calls)
		require.Empty(t, audit.events)
	}
	router, w, store, _ := notificationHandlerRouter(t, models.MembershipRoleAdmin, true)
	require.Equal(t, 403, notificationHTTP(router, "GET", "/v1/api/workspaces/"+w.Hex()+"/notification-channels", "", "").Code)
	require.Zero(t, store.calls)
}
