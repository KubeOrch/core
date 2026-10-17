package handlers

import (
	"errors"
	"fmt"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
)

type WorkspaceUsageHandler struct {
	Service *services.WorkspaceUsageService
}

func (h *WorkspaceUsageHandler) Get(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if len(c.Request.URL.RawQuery) > 0 {
		api.WriteProblem(c, 400, "invalid_usage_selection", "Invalid selection", "Usage accepts no filters or pagination.")
		return
	}
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok {
		api.WriteProblem(c, 404, "resource_not_found", "Resource not found", "The requested workspace was not found.")
		return
	}
	if _, token := c.Get("apiTokenIdentity"); token || !a.Role().CanManageMembers() || a.Restricted() {
		api.WriteProblem(c, 403, "usage_forbidden", "Usage unavailable", "An unrestricted owner or admin session is required.")
		return
	}
	out, lease, err := h.Service.ReadHeld(c.Request.Context(), a)
	if err != nil {
		if errors.Is(err, services.ErrCredentialAuthorization) {
			api.WriteProblem(c, 403, "usage_forbidden", "Usage unavailable", "An unrestricted owner or admin session is required.")
		} else {
			quotaProblem(c, models.ErrWorkspaceQuotaUnavailable)
		}
		return
	}
	if value, held := c.Get(evidenceHTTPLeaseKey); held {
		value.(*evidenceHTTPLease).lease = lease
		c.Set(evidenceBeforeResponseKey, lease.Validate)
	} else {
		defer lease.Finish(nil)
		if lease.Validate() != nil {
			quotaProblem(c, models.ErrWorkspaceQuotaUnavailable)
			return
		}
	}
	c.JSON(200, out)
}
func quotaProblem(c *gin.Context, err error) bool {
	var exceeded *models.WorkspaceQuotaExceeded
	switch {
	case errors.As(err, &exceeded):
		api.WriteProblem(c, 409, "workspace_quota_exceeded", "Workspace capacity reached", fmt.Sprintf("New %s admission is unavailable at the configured limit %d.", exceeded.Family, exceeded.Limit))
		return true
	case errors.Is(err, models.ErrWorkspaceQuotaConflict):
		api.WriteProblem(c, 409, "workspace_admission_conflict", "Admission conflict", "The original admission belongs to a different immutable request.")
		return true
	case errors.Is(err, models.ErrWorkspaceQuotaUnavailable):
		api.WriteProblem(c, 503, "workspace_admission_unavailable", "Workspace admission unavailable", "Current metadata admission capacity could not be confirmed.")
		return true
	}
	return false
}
