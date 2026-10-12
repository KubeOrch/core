package handlers

import (
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"io"
	"net/http"
	"strings"
)

type AgentRegistrationHandler struct {
	Service *services.AgentRegistrationService
}

func NewAgentRegistrationHandler(s *services.AgentRegistrationService) *AgentRegistrationHandler {
	return &AgentRegistrationHandler{Service: s}
}

type agentCreateRequest struct {
	Name          string   `json:"name"`
	EnvironmentID string   `json:"environmentId"`
	Namespace     string   `json:"namespace"`
	Capabilities  []string `json:"capabilities"`
}

func (h *AgentRegistrationHandler) Create(c *gin.Context) {
	var req agentCreateRequest
	if err := decodeAgent(c, &req); err != nil {
		writeAgentProblem(c, 400, "invalid_request", "Invalid request")
		return
	}
	w, err := primitive.ObjectIDFromHex(c.Param("workspaceId"))
	if err != nil {
		writeAgentProblem(c, 404, "not_found", "Not found")
		return
	}
	env := primitive.NilObjectID
	if req.EnvironmentID != "" {
		env, err = primitive.ObjectIDFromHex(req.EnvironmentID)
		if err != nil {
			writeAgentProblem(c, 400, "invalid_environment", "Invalid environment")
			return
		}
	}
	r, secret, err := h.Service.Create(w, env, req.Namespace, req.Name, req.Capabilities)
	if err != nil {
		writeAgentProblem(c, 400, "invalid_capabilities", "At least one capability is required")
		return
	}
	c.JSON(201, gin.H{"registration": r, "enrollmentSecret": secret})
}

type agentEnrollRequest struct {
	Secret string `json:"secret"`
}

func (h *AgentRegistrationHandler) Enroll(c *gin.Context) {
	var req agentEnrollRequest
	if err := decodeAgent(c, &req); err != nil {
		writeAgentProblem(c, 400, "invalid_request", "Invalid request")
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("registrationId"))
	if err != nil {
		writeAgentProblem(c, 404, "not_found", "Not found")
		return
	}
	s, credential, err := h.Service.EnrollCredential(id, req.Secret)
	if err != nil {
		writeAgentProblem(c, 401, "enrollment_failed", "Enrollment failed")
		return
	}
	c.JSON(200, gin.H{"session": s, "credential": credential})
}

type heartbeatRequest struct {
	Sequence uint64 `json:"sequence"`
}

func (h *AgentRegistrationHandler) Heartbeat(c *gin.Context) {
	var req heartbeatRequest
	if err := decodeAgent(c, &req); err != nil {
		writeAgentProblem(c, 400, "invalid_request", "Invalid request")
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("sessionId"))
	if err != nil {
		writeAgentProblem(c, 404, "not_found", "Not found")
		return
	}
	auth := strings.TrimSpace(c.GetHeader("Authorization"))
	credential := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	s, err := h.Service.HeartbeatAuthenticated(id, credential, req.Sequence)
	if err != nil {
		writeAgentProblem(c, 401, "session_invalid", "Session invalid")
		return
	}
	c.JSON(200, gin.H{"session": s})
}
func (h *AgentRegistrationHandler) Revoke(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("registrationId"))
	if err != nil || h.Service.Revoke(id) != nil {
		writeAgentProblem(c, 404, "not_found", "Not found")
		return
	}
	c.Status(204)
}
func decodeAgent(c *gin.Context, v any) error {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	d := jsonNewDecoder(c.Request.Body)
	if err := d.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}
func writeAgentProblem(c *gin.Context, code int, typ, title string) {
	c.AbortWithStatusJSON(code, gin.H{"type": typ, "title": title, "status": code})
}

// indirection keeps strict decoder construction easy to test without exposing encoding details.
var jsonNewDecoder = func(r io.Reader) *json.Decoder { return json.NewDecoder(r) }
