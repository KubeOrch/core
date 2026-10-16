package middleware

import (
	"github.com/KubeOrch/core/pkg/api"
	"github.com/gin-gonic/gin"
	"net/http"
)

// WorkflowOwnershipMiddleware no longer resolves a personal graph before a
// retired version handler. Canonical workspace routes use current authority.
func WorkflowOwnershipMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		api.WriteProblem(c, http.StatusGone, "legacy_workflow_surface_retired", "Use current workspace workflow definitions", "")
		c.Abort()
	}
}
