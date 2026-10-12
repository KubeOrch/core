package routes

import (
	"github.com/KubeOrch/core/handlers"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
)

// RegisterAgentRegistrationRoutes mounts the contract routes. The caller supplies
// workspace authorization middleware for lifecycle mutations; enrollment and
// heartbeat are intended for the outbound agent transport gateway.
func RegisterAgentRegistrationRoutes(group *gin.RouterGroup, service *services.AgentRegistrationService) {
	h := handlers.NewAgentRegistrationHandler(service)
	registrations := group.Group("/agent-registrations")
	registrations.POST("", h.Create)
	registrations.POST("/:registrationId/enroll", h.Enroll)
	registrations.POST("/:registrationId/revoke", h.Revoke)
	group.POST("/agent-sessions/:sessionId/heartbeat", h.Heartbeat)
}
