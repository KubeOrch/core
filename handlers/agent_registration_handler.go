package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/agenttransport"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"io"
	"net/http"
	"strings"
)

type AgentRegistrationHandler struct {
	Service      *services.AgentRegistrationService
	Environments AgentEnvironmentResolver
}

type AgentEnvironmentResolver interface {
	GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error)
}

func NewAgentRegistrationHandler(s *services.AgentRegistrationService) *AgentRegistrationHandler {
	return &AgentRegistrationHandler{Service: s}
}

type agentCreateRequest struct {
	Name          string                 `json:"name"`
	EnvironmentID string                 `json:"environmentId"`
	Namespace     string                 `json:"namespace"`
	Capabilities  []string               `json:"capabilities"`
	Resources     []models.AgentResource `json:"resources"`
}

func (h *AgentRegistrationHandler) Create(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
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
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok {
		writeAgentProblem(c, 401, "authentication_required", "Authentication required")
		return
	}
	if a.WorkspaceID() != w {
		writeAgentProblem(c, 404, "not_found", "Not found")
		return
	}
	if !a.Role().CanManageMembers() {
		writeAgentProblem(c, 403, "forbidden", "Owner or admin role required")
		return
	}
	env := primitive.NilObjectID
	if req.EnvironmentID != "" {
		env, err = primitive.ObjectIDFromHex(req.EnvironmentID)
		if err != nil {
			writeAgentProblem(c, 400, "invalid_environment", "Invalid environment")
			return
		}
		if h.Environments == nil {
			writeAgentProblem(c, 500, "internal_error", "Environment lookup unavailable")
			return
		}
		resolved, err := h.Environments.GetEnvironment(c.Request.Context(), w, env)
		if err != nil || resolved == nil || resolved.WorkspaceID != w || resolved.ID != env {
			writeAgentProblem(c, 404, "not_found", "Environment not found")
			return
		}
	}
	r, secret, err := h.Service.CreateScopedContext(c.Request.Context(), w, env, req.Namespace, req.Name, req.Capabilities, req.Resources)
	if err != nil {
		if quotaProblem(c, err) {
			return
		}
		if errors.Is(err, services.ErrAgentPersistence) {
			writeAgentProblem(c, 500, "internal_error", "Agent persistence unavailable")
			return
		}
		writeAgentProblem(c, 400, "invalid_capabilities", "At least one capability is required")
		return
	}
	c.JSON(201, gin.H{"registration": r, "enrollmentSecret": secret})
}

type agentEnrollRequest struct {
	Secret string `json:"secret"`
}

func (h *AgentRegistrationHandler) Enroll(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	identity, err := agenttransport.RegistrationIdentity(c.Request)
	if err != nil {
		writeAgentProblem(c, 401, "client_certificate_required", "Verified agent certificate required")
		return
	}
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
	if id != identity {
		writeAgentProblem(c, 401, "client_certificate_identity_mismatch", "Agent certificate identity mismatch")
		return
	}
	s, credential, err := h.Service.EnrollCredentialContext(c.Request.Context(), id, req.Secret)
	if err != nil {
		if errors.Is(err, services.ErrAgentPersistence) {
			writeAgentProblem(c, 500, "internal_error", "Agent persistence unavailable")
			return
		}
		writeAgentProblem(c, 401, "enrollment_failed", "Enrollment failed")
		return
	}
	c.JSON(200, gin.H{"session": s, "credential": credential})
}

type heartbeatRequest struct {
	Sequence uint64 `json:"sequence"`
}

func (h *AgentRegistrationHandler) Heartbeat(c *gin.Context) {
	identity, err := agenttransport.RegistrationIdentity(c.Request)
	if err != nil {
		writeAgentProblem(c, 401, "client_certificate_required", "Verified agent certificate required")
		return
	}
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
	if !strings.HasPrefix(auth, "Bearer ") || len(strings.Fields(auth)) != 2 {
		writeAgentProblem(c, 401, "session_invalid", "Session invalid")
		return
	}
	credential := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	s, err := h.Service.HeartbeatMTLSContext(c.Request.Context(), id, identity, credential, req.Sequence)
	if err != nil {
		if errors.Is(err, services.ErrAgentPersistence) {
			writeAgentProblem(c, 500, "internal_error", "Agent persistence unavailable")
			return
		}
		writeAgentProblem(c, 401, "session_invalid", "Session invalid")
		return
	}
	c.JSON(200, gin.H{"session": s})
}
func (h *AgentRegistrationHandler) Revoke(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	w, err := primitive.ObjectIDFromHex(c.Param("workspaceId"))
	if err != nil {
		writeAgentProblem(c, 404, "not_found", "Not found")
		return
	}
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok {
		writeAgentProblem(c, 401, "authentication_required", "Authentication required")
		return
	}
	if a.WorkspaceID() != w {
		writeAgentProblem(c, 404, "not_found", "Not found")
		return
	}
	if !a.Role().CanManageMembers() {
		writeAgentProblem(c, 403, "forbidden", "Owner or admin role required")
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("registrationId"))
	if err != nil {
		writeAgentProblem(c, 404, "not_found", "Not found")
		return
	}
	err = h.Service.RevokeScopedContext(c.Request.Context(), w, id)
	if errors.Is(err, models.ErrAgentSourceBusy) {
		c.Header("Retry-After", "1")
		writeAgentProblem(c, 409, "agent_source_busy", "Source is in a bounded alert operation; retry")
		return
	}
	if errors.Is(err, services.ErrAgentPersistence) {
		writeAgentProblem(c, 500, "internal_error", "Agent persistence unavailable")
		return
	}
	if err != nil {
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
	api.AbortProblem(c, code, typ, title, title)
}

// indirection keeps strict decoder construction easy to test without exposing encoding details.
var jsonNewDecoder = func(r io.Reader) *json.Decoder { d := json.NewDecoder(r); d.DisallowUnknownFields(); return d }
