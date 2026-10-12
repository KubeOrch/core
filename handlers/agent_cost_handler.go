package handlers

import (
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/agenttransport"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"io"
	"net/http"
	"strings"
)

type AgentCostHandler struct{ service *services.AgentCostService }

func NewAgentCostHandler(s *services.AgentCostService) *AgentCostHandler { return &AgentCostHandler{s} }
func costIdentity(c *gin.Context) (primitive.ObjectID, primitive.ObjectID, string, bool) {
	c.Header("Cache-Control", "no-store")
	identity, err := agenttransport.RegistrationIdentity(c.Request)
	if err != nil {
		writeAgentProblem(c, 401, "client_certificate_required", "Verified agent certificate required")
		return primitive.NilObjectID, primitive.NilObjectID, "", false
	}
	id, err := primitive.ObjectIDFromHex(c.Param("sessionId"))
	auth := strings.Fields(c.GetHeader("Authorization"))
	if err != nil || len(auth) != 2 || auth[0] != "Bearer" {
		writeAgentProblem(c, 401, "session_invalid", "Session invalid")
		return id, identity, "", false
	}
	return id, identity, auth[1], true
}
func writeCostTaskError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, services.ErrAgentCostInvalid):
		writeAgentProblem(c, 400, "invalid_cost_result", "Invalid cost result")
	case errors.Is(err, repositories.ErrAgentCostTaskNotFound):
		writeAgentProblem(c, 404, "task_not_found", "Task not found")
	case errors.Is(err, repositories.ErrAgentCostResultConflict):
		writeAgentProblem(c, 409, "result_conflict", "Cost result conflict")
	case errors.Is(err, services.ErrAgentCapability):
		writeAgentProblem(c, 403, "cost_scope_denied", "Cost scope denied")
	case errors.Is(err, services.ErrAgentNotFound), errors.Is(err, services.ErrAgentExpired), errors.Is(err, services.ErrAgentRevoked):
		writeAgentProblem(c, 401, "session_invalid", "Session invalid")
	default:
		writeAgentProblem(c, 503, "cost_transport_unavailable", "Cost transport unavailable")
	}
}
func (h *AgentCostHandler) Poll(c *gin.Context) {
	id, identity, credential, ok := costIdentity(c)
	if !ok {
		return
	}
	var req struct{}
	if err := decodeAgent(c, &req); err != nil {
		writeCostTaskError(c, services.ErrAgentCostInvalid)
		return
	}
	task, err := h.service.Poll(c.Request.Context(), id, identity, credential)
	if err != nil {
		writeCostTaskError(c, err)
		return
	}
	c.JSON(200, models.AgentCostPollResponse{Task: task})
}
func (h *AgentCostHandler) Complete(c *gin.Context) {
	id, identity, credential, ok := costIdentity(c)
	if !ok {
		return
	}
	taskID, err := primitive.ObjectIDFromHex(c.Param("taskId"))
	if err != nil {
		writeAgentProblem(c, 404, "task_not_found", "Task not found")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, models.MaxAgentCostResponse+64<<10)
	d := json.NewDecoder(c.Request.Body)
	d.DisallowUnknownFields()
	var result models.AgentCostResult
	if err = d.Decode(&result); err != nil {
		writeCostTaskError(c, services.ErrAgentCostInvalid)
		return
	}
	var trailing any
	if d.Decode(&trailing) != io.EOF {
		writeCostTaskError(c, services.ErrAgentCostInvalid)
		return
	}
	if err = h.service.Complete(c.Request.Context(), id, identity, taskID, credential, result); err != nil {
		writeCostTaskError(c, err)
		return
	}
	c.Status(204)
}
