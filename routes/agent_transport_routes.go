package routes

import (
	"context"
	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/handlers"
	"github.com/KubeOrch/core/pkg/agenttransport"
	"github.com/KubeOrch/core/services"
	"github.com/KubeOrch/core/utils/config"
	"github.com/gin-gonic/gin"
	"time"
)

// NewAgentMTLSRouter exposes only enrollment, heartbeat and read-only
// observation ingestion. Each handler requires verified TLS certificate
// identity even if this router is accidentally mounted on an HTTP listener.
func NewAgentMTLSRouter(registrations *services.AgentRegistrationService, observations *services.AgentObservationService, costs ...*services.AgentCostService) *gin.Engine {
	router := gin.New()
	router.Use(gin.Recovery())
	h := handlers.NewAgentRegistrationHandler(registrations)
	evidence := services.NewAgentEventService(database.Database, []byte(config.GetJWTSecret()))
	if database.Database != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = evidence.Store.EnsureIndexes(ctx)
		cancel()
	}
	evidenceHandler := handlers.NewAgentEventHandler(evidence)
	// /v1/api is canonical; /api preserves the initial dedicated-agent endpoint.
	for _, prefix := range []string{"/api", "/v1/api"} {
		group := router.Group(prefix)
		group.POST("/agent-registrations/:registrationId/enroll", h.Enroll)
		group.GET("/agent-registrations/:registrationId/resume-info", h.ResumeInfo)
		group.POST("/agent-registrations/:registrationId/resume", h.Resume)
		group.POST("/agent-sessions/:sessionId/heartbeat", h.Heartbeat)
		group.POST("/agent-sessions/:sessionId/event-stream/v1", evidenceHandler.IngestEvents)
		group.POST("/agent-sessions/:sessionId/log-stream/v1", evidenceHandler.IngestLogs)
		RegisterAgentObservationRoutes(group, observations, agenttransport.RegistrationIdentity)
		if len(costs) > 0 && costs[0] != nil {
			costHandler := handlers.NewAgentCostHandler(costs[0])
			group.POST("/agent-sessions/:sessionId/cost-tasks/poll", costHandler.Poll)
			group.POST("/agent-sessions/:sessionId/cost-tasks/:taskId/result", costHandler.Complete)
		}
	}
	return router
}
