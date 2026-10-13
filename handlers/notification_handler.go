package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type NotificationHandler struct {
	Service *services.NotificationChannelService
}

func notificationProblem(c *gin.Context, status int, code, message string) {
	if c.Param("workspaceId") != "" {
		api.WriteProblem(c, status, code, message, "")
		return
	}
	c.JSON(status, gin.H{"error": message})
}

func NewNotificationHandler() *NotificationHandler {
	return &NotificationHandler{Service: services.GetAlertService().NotificationChannels()}
}
func (h *NotificationHandler) scope(c *gin.Context) (services.NotificationChannelScope, bool) {
	c.Header("Cache-Control", "no-store")
	user, err := middleware.GetUserID(c)
	if err != nil {
		notificationProblem(c, 401, "authentication_required", "Authentication required")
		return services.NotificationChannelScope{}, false
	}
	scope := services.NotificationChannelScope{UserID: user}
	if c.Param("workspaceId") != "" {
		auth, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
		if !ok {
			notificationProblem(c, 404, "channel_not_found", "Channel not found")
			return scope, false
		}
		if !auth.Role().CanManageMembers() {
			notificationProblem(c, 403, "permission_denied", "Workspace owner or admin role required")
			return scope, false
		}
		if _, token := c.Get("apiTokenIdentity"); token {
			notificationProblem(c, 403, "session_identity_required", "Session identity required")
			return scope, false
		}
		scope.WorkspaceID = auth.WorkspaceID()
	}
	return scope, true
}
func notificationRequest(c *gin.Context, destination interface{}) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64*1024)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(destination) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		notificationProblem(c, 400, "invalid_notification_request", "Invalid notification request")
		return false
	}
	return true
}
func notificationRevision(c *gin.Context) (int64, bool) {
	revision, err := strconv.ParseInt(strings.Trim(c.GetHeader("If-Match"), "\""), 10, 64)
	if err != nil || revision < 0 {
		notificationProblem(c, 428, "channel_revision_required", "Current channel revision required in If-Match")
		return 0, false
	}
	return revision, true
}
func notificationID(c *gin.Context) (primitive.ObjectID, bool) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil || id.IsZero() {
		notificationProblem(c, 400, "invalid_channel_id", "Invalid channel ID")
		return id, false
	}
	return id, true
}
func notificationError(c *gin.Context, err error) {
	status, message := 500, "Notification operation failed"
	switch {
	case errors.Is(err, services.ErrChannelNotFound):
		status, message = 404, "Channel not found"
	case errors.Is(err, services.ErrChannelConflict):
		status, message = 409, "Channel changed, busy, disabled, or delivery already attempted; refresh before retrying"
	case errors.Is(err, services.ErrChannelInvalid):
		status, message = 400, "Invalid channel configuration or destination not approved"
	case errors.Is(err, services.ErrChannelEncryption):
		status, message = 503, "Notification encryption unavailable"
	case errors.Is(err, services.ErrChannelLegacy):
		status, message = 409, "Replace legacy credentials before using this channel"
	case errors.Is(err, services.ErrChannelDelivery):
		status, message = 502, "Notification delivery failed"
	}
	notificationProblem(c, status, "notification_operation_failed", message)
}
func (h *NotificationHandler) ListChannels(c *gin.Context)   { h.list(c, false) }
func (h *NotificationHandler) LegacyChannels(c *gin.Context) { h.list(c, true) }
func (h *NotificationHandler) list(c *gin.Context, legacy bool) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	if legacy {
		scope.WorkspaceID = primitive.NilObjectID
	}
	rows, err := h.Service.List(c.Request.Context(), scope)
	if err != nil {
		notificationError(c, err)
		return
	}
	c.JSON(200, gin.H{"channels": rows})
}
func (h *NotificationHandler) GetChannel(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	id, ok := notificationID(c)
	if !ok {
		return
	}
	row, err := h.Service.Get(c.Request.Context(), scope, id)
	if err != nil {
		notificationError(c, err)
		return
	}
	c.JSON(200, row)
}
func (h *NotificationHandler) CreateChannel(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	var req services.NotificationChannelRequest
	if !notificationRequest(c, &req) {
		return
	}
	row, err := h.Service.Create(c.Request.Context(), scope, c.GetHeader("Idempotency-Key"), req)
	if err != nil {
		notificationError(c, err)
		return
	}
	if row.CreateReplayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(http.StatusCreated, gin.H{"channel": row})
}
func (h *NotificationHandler) UpdateChannel(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	id, ok := notificationID(c)
	if !ok {
		return
	}
	revision, ok := notificationRevision(c)
	if !ok {
		return
	}
	var req services.NotificationChannelRequest
	if !notificationRequest(c, &req) {
		return
	}
	row, err := h.Service.Update(c.Request.Context(), scope, id, revision, req)
	if err != nil {
		notificationError(c, err)
		return
	}
	c.JSON(200, gin.H{"channel": row})
}
func (h *NotificationHandler) DeleteChannel(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	id, ok := notificationID(c)
	if !ok {
		return
	}
	revision, ok := notificationRevision(c)
	if !ok {
		return
	}
	if err := h.Service.Revoke(c.Request.Context(), scope, id, revision); err != nil {
		notificationError(c, err)
		return
	}
	c.JSON(200, gin.H{"message": "Channel revoked"})
}
func (h *NotificationHandler) TestChannel(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	id, ok := notificationID(c)
	if !ok {
		return
	}
	revision, ok := notificationRevision(c)
	if !ok {
		return
	}
	if err := h.Service.Test(c.Request.Context(), scope, id, revision, c.GetHeader("Idempotency-Key")); err != nil {
		notificationError(c, err)
		return
	}
	c.JSON(200, gin.H{"message": "Test notification sent; refresh channel revision"})
}
func (h *NotificationHandler) MigrateChannel(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	revision, ok := notificationRevision(c)
	if !ok {
		return
	}
	var req struct {
		ID string `json:"id"`
		services.NotificationChannelRequest
	}
	if !notificationRequest(c, &req) {
		return
	}
	id, err := primitive.ObjectIDFromHex(req.ID)
	if err != nil || id.IsZero() {
		notificationProblem(c, 400, "invalid_channel_id", "Invalid channel ID")
		return
	}
	row, err := h.Service.Migrate(c.Request.Context(), scope, id, revision, req.NotificationChannelRequest)
	if err != nil {
		notificationError(c, err)
		return
	}
	c.JSON(200, gin.H{"channel": row})
}
