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
)

type IntegrationConnectionApplication interface {
	Create(context.Context, primitive.ObjectID, primitive.ObjectID, string, models.CreateIntegrationConnectionRequest) (models.IntegrationConnectionResponse, error)
	Get(context.Context, primitive.ObjectID, primitive.ObjectID) (models.IntegrationConnectionResponse, error)
	List(context.Context, primitive.ObjectID) (models.IntegrationConnectionListResponse, error)
}
type IntegrationConnectionHandler struct {
	app IntegrationConnectionApplication
}

func NewIntegrationConnectionHandler(a IntegrationConnectionApplication) *IntegrationConnectionHandler {
	return &IntegrationConnectionHandler{app: a}
}
func (h *IntegrationConnectionHandler) List(c *gin.Context) {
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
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	if _, ok := requiredIdempotencyKey(c); !ok {
		return
	}
	var req models.CreateIntegrationConnectionRequest
	if !decodeRequest(c, &req) {
		return
	}
	actor, _ := authenticatedUserID(c)
	key, _ := requiredIdempotencyKey(c)
	r, e := h.app.Create(c.Request.Context(), auth.WorkspaceID(), actor, key, req)
	if e != nil {
		h.err(c, e)
		return
	}
	c.JSON(http.StatusCreated, r)
}
func (h *IntegrationConnectionHandler) err(c *gin.Context, e error) {
	switch {
	case errors.Is(e, services.ErrIntegrationNotFound):
		api.WriteProblem(c, 404, "not_found", "Integration not found", "")
	case errors.Is(e, services.ErrInvalidIntegration):
		api.WriteProblem(c, 400, "invalid_integration", "Invalid integration connection", "")
	case errors.Is(e, services.ErrOpenCostInvalidConfig):
		writeOpenCostError(c, e)
	default:
		api.WriteProblem(c, 500, "internal_error", "Internal server error", "")
	}
}
