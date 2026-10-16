package routes

import (
	"github.com/KubeOrch/core/handlers"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
)

// Stronger required revisions and permanent receipts belong to explicit new
// operations. Historical aliases retire before membership lookup or body access.
func registerRetiredWorkspaceCredentialRoutes(workspaces *gin.RouterGroup) {
	for _, family := range []string{"registries", "notification-channels"} {
		retired := workspaces.Group("/:workspaceId/"+family, middleware.SessionIdentityOnly())
		for _, operation := range []struct{ method, path string }{
			{"GET", ""}, {"POST", ""}, {"GET", "/legacy"}, {"POST", "/migrate"},
			{"GET", "/:id"}, {"PUT", "/:id"}, {"DELETE", "/:id"}, {"POST", "/:id/test"},
		} {
			retired.Handle(operation.method, operation.path, handlers.RetiredCredentialHandler)
		}
	}
}

func registerWorkspaceCredentialRoutes(workspace *gin.RouterGroup, audit services.AuditRecorder) {
	for _, family := range []struct{ path, kind, action string }{
		{"registry-credentials", services.CredentialRegistry, "registry"},
		{"notification-destinations", services.CredentialNotification, "notification_channel"},
	} {
		handler := handlers.NewWorkspaceCredentialHandler(family.kind)
		group := workspace.Group("/"+family.path, middleware.SessionIdentityOnly())
		wrap := func(action string, handler gin.HandlerFunc) gin.HandlerFunc {
			return handlers.AuditedMutation(audit, family.action+"."+action, handler)
		}
		group.GET("", wrap("credentials_read", handler.List))
		group.GET("/legacy", wrap("legacy_read", handler.LegacyList))
		group.POST("/legacy/:id/archive", wrap("legacy_archived", handler.LegacyArchive))
		group.POST("/legacy/:id/replace", wrap("migrated", handler.LegacyReplace))
		group.POST("", wrap("created", handler.Create))
		group.GET("/:id", wrap("credentials_read", handler.Get))
		group.PUT("/:id", wrap("updated", handler.Replace))
		group.DELETE("/:id", wrap("revoked", handler.Revoke))
		group.POST("/:id/test", wrap("tested", handler.Test))
	}
}
