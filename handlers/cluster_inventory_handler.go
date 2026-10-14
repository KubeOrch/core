package handlers

import (
	"errors"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
	"strconv"
)

type ClusterInventoryHandler struct {
	Service *services.ClusterInventoryService
	Agents  *services.AgentRegistrationService
}

func inventoryID(c *gin.Context, name string) (primitive.ObjectID, bool) {
	id, err := primitive.ObjectIDFromHex(c.Param(name))
	if err != nil || id.IsZero() {
		api.WriteProblem(c, 404, "resource_not_found", "Resource not found", "The observation source or resource was not found.")
		return id, false
	}
	return id, true
}
func inventoryError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, models.ErrAgentSourceBusy):
		c.Header("Retry-After", "1")
		api.WriteProblem(c, 409, "agent_source_busy", "Source is in a bounded alert operation; retry", "")
	case errors.Is(err, services.ErrInventoryNotFound), errors.Is(err, services.ErrAgentNotFound), errors.Is(err, repositories.ErrEnvironmentNotFound), errors.Is(err, repositories.ErrApplicationNotFound):
		api.WriteProblem(c, 404, "resource_not_found", "Resource not found", "The observation source or resource was not found.")
	case errors.Is(err, services.ErrInventoryInvalid):
		api.WriteProblem(c, 400, "invalid_inventory_selection", "Invalid inventory selection", "Use an ObjectID environment/cursor and a limit from 1 to 100.")
	default:
		api.WriteProblem(c, 503, "inventory_unavailable", "Inventory unavailable", "The observation source cannot be read right now.")
	}
}
func (h *ClusterInventoryHandler) List(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	limit := 25
	if raw, exists := c.GetQuery("limit"); exists {
		var err error
		limit, err = strconv.Atoi(raw)
		if err != nil {
			inventoryError(c, services.ErrInventoryInvalid)
			return
		}
	}
	environment := primitive.NilObjectID
	if raw, exists := c.GetQuery("environmentId"); exists {
		var err error
		environment, err = primitive.ObjectIDFromHex(raw)
		if err != nil || environment.IsZero() {
			inventoryError(c, services.ErrInventoryInvalid)
			return
		}
	}
	result, err := h.Service.List(c.Request.Context(), auth, environment, c.Query("cursor"), limit)
	if err != nil {
		inventoryError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}
func (h *ClusterInventoryHandler) Get(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	id, ok := inventoryID(c, "clusterId")
	if !ok {
		return
	}
	result, err := h.Service.Get(c.Request.Context(), auth, id)
	if err != nil {
		inventoryError(c, err)
		return
	}
	c.JSON(200, result.Cluster)
}
func (h *ClusterInventoryHandler) Resources(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	id, ok := inventoryID(c, "clusterId")
	if !ok {
		return
	}
	if raw, exists := c.GetQuery("applicationId"); exists {
		app, err := primitive.ObjectIDFromHex(raw)
		if err != nil || app.IsZero() {
			inventoryError(c, services.ErrInventoryInvalid)
			return
		}
		result, err := h.Service.Application(c.Request.Context(), auth, id, app)
		if err != nil {
			inventoryError(c, err)
			return
		}
		c.JSON(200, result)
		return
	}
	result, err := h.Service.Get(c.Request.Context(), auth, id)
	if err != nil {
		inventoryError(c, err)
		return
	}
	c.JSON(200, result)
}
func (h *ClusterInventoryHandler) Resource(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	id, ok := inventoryID(c, "clusterId")
	if !ok {
		return
	}
	result, err := h.Service.Resource(c.Request.Context(), auth, id, c.Param("resourceId"))
	if err != nil {
		inventoryError(c, err)
		return
	}
	c.JSON(200, result)
}
func (h *ClusterInventoryHandler) Disconnect(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	if !auth.Role().CanManageMembers() {
		api.WriteProblem(c, 403, "permission_denied", "Permission denied", "Workspace owner or admin role is required.")
		return
	}
	if _, token := c.Get("apiTokenId"); token {
		api.WriteProblem(c, 403, "session_required", "Session required", "Use an interactive user session.")
		return
	}
	id, ok := inventoryID(c, "clusterId")
	if !ok {
		return
	}
	if err := h.Service.Disconnect(c.Request.Context(), auth, id, h.Agents); err != nil {
		inventoryError(c, err)
		return
	}
	c.Status(204)
}

// Compile-time assertion documents the namespace policy contract.
var _ services.InventoryAccess = middleware.WorkspaceAuthorization{}
