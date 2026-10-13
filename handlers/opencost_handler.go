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

type OpenCostApplication interface {
	Query(context.Context, primitive.ObjectID, primitive.ObjectID, services.OpenCostQuery) (models.OpenCostCostResponse, error)
	Detect(context.Context, primitive.ObjectID, primitive.ObjectID) (models.OpenCostDiscoveryResponse, error)
}

type OpenCostHandler struct {
	application OpenCostApplication
	now         func() time.Time
}

func NewOpenCostHandler(application OpenCostApplication) *OpenCostHandler {
	return &OpenCostHandler{application: application, now: func() time.Time { return time.Now().UTC() }}
}

func (h *OpenCostHandler) Detect(c *gin.Context) {
	authorization, integrationID, ok := domainResourceAuthorization(c, "integrationId")
	if !ok {
		return
	}
	response, err := h.application.Detect(c.Request.Context(), authorization.WorkspaceID(), integrationID)
	if err != nil {
		writeOpenCostError(c, err)
		return
	}
	c.JSON(http.StatusOK, response)
}

// Costs uses explicit RFC3339 bounds or a bounded last-24-hour default. The
// sevenDay comparison compares an equal-length window seven days earlier.
func (h *OpenCostHandler) Costs(c *gin.Context) {
	authorization, integrationID, ok := domainResourceAuthorization(c, "integrationId")
	if !ok {
		return
	}
	for key, values := range c.Request.URL.Query() {
		switch key {
		case "start", "end", "limit", "sevenDay":
		default:
			writeOpenCostError(c, services.ErrOpenCostInvalidWindow)
			return
		}
		if len(values) != 1 || values[0] == "" {
			writeOpenCostError(c, services.ErrOpenCostInvalidWindow)
			return
		}
	}
	end := h.now().UTC().Truncate(time.Second)
	start := end.Add(-24 * time.Hour)
	var err error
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
	response, err := h.application.Query(c.Request.Context(), authorization.WorkspaceID(), integrationID, services.OpenCostQuery{Start: start, End: end, Limit: limit, IncludeSevenDay: sevenDay})
	if err != nil {
		writeOpenCostError(c, err)
		return
	}
	c.JSON(http.StatusOK, response)
}

func writeOpenCostError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, services.ErrIntegrationConflict):
		api.WriteProblem(c, http.StatusConflict, "integration_changed", "Integration changed", "Retry using the current integration.")
	case errors.Is(err, services.ErrIntegrationRevoked):
		api.WriteProblem(c, http.StatusGone, "integration_revoked", "Integration removed", "")
	case errors.Is(err, services.ErrIntegrationNotFound):
		api.WriteProblem(c, http.StatusNotFound, "not_found", "Integration not found", "")
	case errors.Is(err, services.ErrOpenCostInvalidWindow):
		api.WriteProblem(c, http.StatusBadRequest, "invalid_cost_window", "Invalid cost query window", "Use RFC3339 bounds spanning at most seven days, and a limit from 1 to 1000.")
	case errors.Is(err, services.ErrOpenCostInvalidConfig):
		api.WriteProblem(c, http.StatusBadRequest, "invalid_opencost_config", "Invalid OpenCost configuration", "Use an allowed HTTPS endpoint or a workspace/environment-scoped Agent integration, with an explicit currency.")
	case errors.Is(err, services.ErrOpenCostUnauthorized):
		api.WriteProblem(c, http.StatusBadGateway, "opencost_unauthorized", "OpenCost authorization failed", "The provider rejected the integration credential.")
	case errors.Is(err, services.ErrOpenCostUnsupported):
		api.WriteProblem(c, http.StatusBadGateway, "opencost_unsupported", "OpenCost API is unsupported", "")
	case errors.Is(err, services.ErrOpenCostDisconnected), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		api.WriteProblem(c, http.StatusServiceUnavailable, "opencost_disconnected", "OpenCost is unavailable", "")
	case errors.Is(err, services.ErrOpenCostCredentialStore):
		api.WriteProblem(c, http.StatusServiceUnavailable, "integration_credentials_unavailable", "Integration credentials are unavailable", "")
	case errors.Is(err, services.ErrOpenCostUnavailable):
		api.WriteProblem(c, http.StatusBadGateway, "opencost_data_unavailable", "OpenCost data is unavailable", "")
	default:
		api.WriteProblem(c, http.StatusInternalServerError, "internal_error", "Internal server error", "")
	}
}
