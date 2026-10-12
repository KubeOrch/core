package routes

import (
	"github.com/KubeOrch/core/handlers"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
)

// RegisterAgentObservationRoutes belongs on the dedicated mTLS agent listener.
// Passing a nil verified-certificate identity function leaves it fail-closed.
func RegisterAgentObservationRoutes(group *gin.RouterGroup, service *services.AgentObservationService, verify handlers.AgentObservationIdentityVerifier) {
	h := handlers.NewAgentObservationHandler(service, verify)
	group.POST("/agent-sessions/:sessionId/observations", h.Ingest)
}
