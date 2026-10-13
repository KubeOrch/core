package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type ApplicationDelivery interface {
	Manifests(context.Context, primitive.ObjectID, primitive.ObjectID) (models.ApplicationManifestResponse, error)
	Costs(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, services.OpenCostQuery) (models.ApplicationCostResponse, error)
}
type ApplicationDeliveryHandler struct {
	application ApplicationDelivery
	now         func() time.Time
}

func NewApplicationDeliveryHandler(application ApplicationDelivery) *ApplicationDeliveryHandler {
	return &ApplicationDeliveryHandler{application: application, now: func() time.Time { return time.Now().UTC() }}
}
func (h *ApplicationDeliveryHandler) Manifests(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	authorization, id, ok := domainResourceAuthorization(c, "applicationId")
	if !ok {
		return
	}
	if len(c.Request.URL.Query()) != 0 {
		api.WriteProblem(c, http.StatusBadRequest, "invalid_request", "Invalid request", "Manifest identities come from the saved application.")
		return
	}
	response, err := h.application.Manifests(c.Request.Context(), authorization.WorkspaceID(), id)
	if err != nil {
		writeDomainError(c, err)
		return
	}
	if authorization.NamespaceRestricted() {
		environment, err := primitive.ObjectIDFromHex(response.EnvironmentID)
		if err != nil {
			api.WriteProblem(c, 403, "resource_scope_restricted", "Resource scope restricted", "Manifest attribution is unavailable.")
			return
		}
		for _, manifest := range response.Manifests {
			metadata, ok := manifest["metadata"].(map[string]any)
			if !ok {
				api.WriteProblem(c, 403, "resource_scope_restricted", "Resource scope restricted", "Manifest attribution is unavailable.")
				return
			}
			namespace := "default"
			if value, present := metadata["namespace"]; present {
				namespace, _ = value.(string)
			}
			if !authorization.AllowsNamespace(environment, namespace) {
				api.WriteProblem(c, 403, "resource_scope_restricted", "Resource scope restricted", "Generated manifest is outside the current grants.")
				return
			}
		}
	}
	c.JSON(http.StatusOK, response)
}
func (h *ApplicationDeliveryHandler) Costs(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	authorization, id, ok := domainResourceAuthorization(c, "applicationId")
	if !ok {
		return
	}
	for key, values := range c.Request.URL.Query() {
		if len(values) != 1 || values[0] == "" {
			writeOpenCostError(c, services.ErrOpenCostInvalidWindow)
			return
		}
		switch key {
		case "integrationId", "start", "end", "limit", "sevenDay":
		default:
			writeOpenCostError(c, services.ErrOpenCostInvalidWindow)
			return
		}
	}
	integrationID, err := primitive.ObjectIDFromHex(c.Query("integrationId"))
	if err != nil {
		api.WriteProblem(c, http.StatusBadRequest, "invalid_integration", "Invalid integration", "A workspace OpenCost integrationId is required.")
		return
	}
	end := h.now().UTC().Truncate(time.Second)
	start := end.Add(-24 * time.Hour)
	if raw := c.Query("start"); raw != "" {
		start, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			writeOpenCostError(c, services.ErrOpenCostInvalidWindow)
			return
		}
	}
	if raw := c.Query("end"); raw != "" {
		end, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			writeOpenCostError(c, services.ErrOpenCostInvalidWindow)
			return
		}
	}
	if !end.After(start) || end.Sub(start) > 7*24*time.Hour || end.After(h.now().Add(time.Minute)) {
		writeOpenCostError(c, services.ErrOpenCostInvalidWindow)
		return
	}
	limit := 500
	if raw := c.Query("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 1000 {
			writeOpenCostError(c, services.ErrOpenCostInvalidWindow)
			return
		}
	}
	sevenDay := true
	if raw := c.Query("sevenDay"); raw != "" {
		sevenDay, err = strconv.ParseBool(raw)
		if err != nil {
			writeOpenCostError(c, services.ErrOpenCostInvalidWindow)
			return
		}
	}
	response, err := h.application.Costs(c.Request.Context(), authorization.WorkspaceID(), id, integrationID, services.OpenCostQuery{Start: start, End: end, Limit: limit, IncludeSevenDay: sevenDay})
	if err != nil {
		if errors.Is(err, services.ErrApplicationNotFound) || errors.Is(err, services.ErrEnvironmentNotFound) || errors.Is(err, services.ErrInvalidApplicationData) {
			writeDomainError(c, err)
		} else {
			writeOpenCostError(c, err)
		}
		return
	}
	c.JSON(http.StatusOK, response)
}
