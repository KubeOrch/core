package handlers

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
	"strconv"
	"strings"
)

type IntegrationConnectionApplication interface {
	Create(context.Context, primitive.ObjectID, primitive.ObjectID, string, models.CreateIntegrationConnectionRequest) (models.IntegrationConnectionResponse, error)
	Get(context.Context, primitive.ObjectID, primitive.ObjectID) (models.IntegrationConnectionResponse, error)
	List(context.Context, primitive.ObjectID) (models.IntegrationConnectionListResponse, error)
	Update(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, string, int64, models.UpdateIntegrationConnectionRequest) (models.IntegrationConnectionResponse, error)
	Test(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, string, int64) (models.IntegrationConnectionResponse, error)
	Revoke(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, string, int64) (models.IntegrationConnectionResponse, error)
}
type IntegrationConnectionHandler struct {
	app IntegrationConnectionApplication
}

func NewIntegrationConnectionHandler(a IntegrationConnectionApplication) *IntegrationConnectionHandler {
	return &IntegrationConnectionHandler{app: a}
}
func (h *IntegrationConnectionHandler) List(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	r, e := h.app.List(c.Request.Context(), auth.WorkspaceID())
	if e != nil {
		h.err(c, e)
		return
	}
	c.JSON(http.StatusOK, r)
}
func (h *IntegrationConnectionHandler) Get(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	id, e := primitive.ObjectIDFromHex(c.Param("integrationId"))
	if e != nil {
		api.WriteProblem(c, 400, "invalid_id", "Invalid integration id", "")
		return
	}
	r, e := h.app.Get(c.Request.Context(), auth.WorkspaceID(), id)
	if e != nil {
		h.err(c, e)
		return
	}
	c.JSON(http.StatusOK, r)
}
func (h *IntegrationConnectionHandler) Create(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	if !auth.Role().CanManageMembers() {
		api.WriteProblem(c, 403, "forbidden", "Owner or admin role required", "")
		return
	}
	if _, ok := requiredIdempotencyKey(c); !ok {
		return
	}
	var req models.CreateIntegrationConnectionRequest
	if !decodeRequest(c, &req) {
		return
	}
	actor, ok := authenticatedUserID(c)
	if !ok {
		return
	}
	key, _ := requiredIdempotencyKey(c)
	r, e := h.app.Create(c.Request.Context(), auth.WorkspaceID(), actor, key, req)
	if e != nil {
		h.err(c, e)
		return
	}
	c.JSON(http.StatusCreated, r)
}
func (h *IntegrationConnectionHandler) Update(c *gin.Context) { h.mutate(c, "update") }
func (h *IntegrationConnectionHandler) Test(c *gin.Context)   { h.mutate(c, "test") }
func (h *IntegrationConnectionHandler) Revoke(c *gin.Context) { h.mutate(c, "revoke") }
func (h *IntegrationConnectionHandler) mutate(c *gin.Context, action string) {
	c.Header("Cache-Control", "no-store")
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	if !auth.Role().CanManageMembers() {
		api.WriteProblem(c, 403, "forbidden", "Owner or admin role required", "")
		return
	}
	actor, ok := authenticatedUserID(c)
	if !ok {
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("integrationId"))
	if err != nil {
		api.WriteProblem(c, 400, "invalid_id", "Invalid integration id", "")
		return
	}
	key, ok := requiredIdempotencyKey(c)
	if !ok {
		return
	}
	revision, err := strconv.ParseInt(strings.Trim(c.GetHeader("If-Match"), "\""), 10, 64)
	if err != nil || revision < 0 {
		api.WriteProblem(c, 400, "invalid_revision", "Connection revision required", "Supply its current numeric revision in If-Match.")
		return
	}
	var result models.IntegrationConnectionResponse
	switch action {
	case "update":
		var request models.UpdateIntegrationConnectionRequest
		if !decodeRequest(c, &request) {
			return
		}
		result, err = h.app.Update(c.Request.Context(), auth.WorkspaceID(), id, actor, key, revision, request)
	case "test":
		result, err = h.app.Test(c.Request.Context(), auth.WorkspaceID(), id, actor, key, revision)
	case "revoke":
		result, err = h.app.Revoke(c.Request.Context(), auth.WorkspaceID(), id, actor, key, revision)
	}
	if err != nil {
		h.err(c, err)
		return
	}
	c.JSON(200, result)
}
func (h *IntegrationConnectionHandler) err(c *gin.Context, e error) {
	if quotaProblem(c, e) {
		return
	}
	switch {
	case errors.Is(e, services.ErrIntegrationConflict):
		api.WriteProblem(c, 409, "integration_changed", "Integration changed", "Refresh the connection before making another change.")
	case errors.Is(e, services.ErrIntegrationRevoked):
		api.WriteProblem(c, 410, "integration_revoked", "Integration removed", "")
	case errors.Is(e, services.ErrIntegrationMutationLimit):
		api.WriteProblem(c, 429, "integration_mutation_limit", "Too many integration changes", "Retry after existing 24-hour mutation receipts expire.")
	case errors.Is(e, services.ErrIntegrationNotFound):
		api.WriteProblem(c, 404, "not_found", "Integration not found", "")
	case errors.Is(e, services.ErrInvalidIntegration):
		api.WriteProblem(c, 400, "invalid_integration", "Invalid integration connection", "")
	case errors.Is(e, services.ErrOpenCostInvalidConfig):
		writeOpenCostError(c, e)
	case errors.Is(e, services.ErrOpenCostCredentialStore):
		writeOpenCostError(c, e)
	default:
		api.WriteProblem(c, 500, "internal_error", "Internal server error", "")
	}
}
