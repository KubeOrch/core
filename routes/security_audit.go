package routes

import (
	"github.com/KubeOrch/core/handlers"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
)

// This boundary has no workspace ID. A session's current active account grants
// self access; only its current database platform role grants platform access.
func registerSecurityAudit(r *gin.Engine) {
	service := services.NewSecurityAuditService(repositories.NewConfiguredSecurityAuditRepository())
	r.Use(handlers.SecurityAuditMiddleware(service))
	r.GET("/v1/api/account/security-events", handlers.SecurityAuditListHandler(service, false))
	r.GET("/v1/api/platform/security-events", handlers.SecurityAuditListHandler(service, true))
}
