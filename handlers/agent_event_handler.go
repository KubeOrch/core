package handlers

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/agenttransport"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type AgentEventHandler struct {
	Service *services.AgentEventService
	Verify  AgentObservationIdentityVerifier
}
type evidenceHTTPLease struct {
	lease *services.AgentEvidenceReadLease
}

const evidenceHTTPLeaseKey = "kubeorch.agent.evidence.read-lease"
const evidenceBeforeResponseKey = "kubeorch.agent.evidence.before-response"

func AuditedAgentEvidenceRead(recorder services.AuditRecorder, action string, handler gin.HandlerFunc) gin.HandlerFunc {
	audited := AuditedMutation(recorder, action, handler)
	return func(c *gin.Context) {
		holder := &evidenceHTTPLease{}
		c.Set(evidenceHTTPLeaseKey, holder)
		defer func() {
			if holder.lease != nil {
				holder.lease.Finish(nil)
			}
		}()
		audited(c)
	}
}

func NewAgentEventHandler(service *services.AgentEventService) *AgentEventHandler {
	return &AgentEventHandler{Service: service, Verify: agenttransport.RegistrationIdentity}
}
func (h *AgentEventHandler) Events(c *gin.Context) { h.read(c, false) }
func (h *AgentEventHandler) Logs(c *gin.Context)   { h.read(c, true) }
func (h *AgentEventHandler) read(c *gin.Context, logs bool) {
	c.Header("Cache-Control", "no-store")
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok {
		agentEvidenceProblem(c, services.ErrAgentEventScope)
		return
	}
	registration, err := primitive.ObjectIDFromHex(c.Param("registrationId"))
	if err != nil || registration.IsZero() || registration.Hex() != c.Param("registrationId") {
		agentEvidenceProblem(c, services.ErrAgentEventScope)
		return
	}
	q := services.AgentEvidenceQuery{}
	values := c.Request.URL.Query()
	if len(c.Request.URL.RawQuery) > 8192 {
		agentEvidenceProblem(c, models.ErrAgentEvidenceInvalid)
		return
	}
	for key, items := range values {
		if len(items) != 1 {
			agentEvidenceProblem(c, models.ErrAgentEvidenceInvalid)
			return
		}
		switch key {
		case "environmentId", "namespace", "resourceId", "limit", "cursor", "start", "end":
		default:
			agentEvidenceProblem(c, models.ErrAgentEvidenceInvalid)
			return
		}
	}
	q.EnvironmentID, err = primitive.ObjectIDFromHex(values.Get("environmentId"))
	if err != nil || q.EnvironmentID.IsZero() || q.EnvironmentID.Hex() != values.Get("environmentId") {
		agentEvidenceProblem(c, models.ErrAgentEvidenceInvalid)
		return
	}
	q.Namespace, q.ResourceID, q.Cursor = values.Get("namespace"), values.Get("resourceId"), values.Get("cursor")
	if raw, found := values["limit"]; found {
		q.Limit, err = strconv.Atoi(raw[0])
		if err != nil || q.Limit < 1 || q.Limit > 50 {
			agentEvidenceProblem(c, models.ErrAgentEvidenceInvalid)
			return
		}
	}
	for name, target := range map[string]*time.Time{"start": &q.Start, "end": &q.End} {
		if raw, found := values[name]; found {
			*target, err = time.Parse(time.RFC3339Nano, raw[0])
			if err != nil {
				agentEvidenceProblem(c, models.ErrAgentEvidenceInvalid)
				return
			}
		}
	}
	var token *models.APIToken
	if value, present := c.Get("apiTokenIdentity"); present {
		current, valid := value.(models.APIToken)
		if !valid {
			agentEvidenceProblem(c, services.ErrAgentEventScope)
			return
		}
		token = &current
	}
	var page any
	if value, held := c.Get(evidenceHTTPLeaseKey); held {
		holder := value.(*evidenceHTTPLease)
		page, holder.lease, err = h.Service.ReadHeld(c.Request.Context(), a, token, registration, q, logs)
		if err == nil {
			c.Set(evidenceBeforeResponseKey, holder.lease.Validate)
		}
	} else if logs {
		page, err = h.Service.Logs(c.Request.Context(), a, token, registration, q)
	} else {
		page, err = h.Service.Events(c.Request.Context(), a, token, registration, q)
	}
	if err != nil {
		agentEvidenceProblem(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}
func (h *AgentEventHandler) IngestEvents(c *gin.Context) { h.ingest(c, false) }
func (h *AgentEventHandler) IngestLogs(c *gin.Context)   { h.ingest(c, true) }
func (h *AgentEventHandler) ingest(c *gin.Context, logs bool) {
	c.Header("Cache-Control", "no-store")
	if h.Verify == nil {
		api.AbortProblem(c, 401, "agent_identity_invalid", "Agent identity invalid", "A verified client certificate is required.")
		return
	}
	identity, err := h.Verify(c.Request)
	if err != nil || identity.IsZero() {
		api.AbortProblem(c, 401, "agent_identity_invalid", "Agent identity invalid", "A verified client certificate is required.")
		return
	}
	session, err := primitive.ObjectIDFromHex(c.Param("sessionId"))
	if err != nil || session.IsZero() || session.Hex() != c.Param("sessionId") {
		api.AbortProblem(c, 401, "session_invalid", "Session invalid", "A current Agent session is required.")
		return
	}
	header := c.GetHeader("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		api.AbortProblem(c, 401, "session_invalid", "Session invalid", "A current Agent session is required.")
		return
	}
	credential := strings.TrimPrefix(header, "Bearer ")
	if credential == "" || strings.ContainsAny(credential, " \r\n\t") {
		api.AbortProblem(c, 401, "session_invalid", "Session invalid", "A current Agent session is required.")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, models.AgentEvidenceMaxBytes)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		api.AbortProblem(c, 413, "agent_evidence_too_large", "Evidence too large", "Send at most 64 KiB per bounded batch.")
		return
	}
	var replayed bool
	if logs {
		replayed, err = h.Service.IngestLogs(c.Request.Context(), session, identity, credential, raw)
	} else {
		replayed, err = h.Service.IngestEvents(c.Request.Context(), session, identity, credential, raw)
	}
	if err != nil {
		agentEvidenceProblem(c, err)
		return
	}
	if replayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(200, gin.H{"accepted": true, "replayed": replayed})
}
func agentEvidenceProblem(c *gin.Context, err error) {
	status, code, title := 503, "agent_evidence_unavailable", "Agent evidence unavailable"
	switch {
	case errors.Is(err, services.ErrAgentEventScope):
		status, code, title = 404, "resource_not_found", "Resource not found"
	case errors.Is(err, services.ErrAgentEventCursor):
		status, code, title = 400, "invalid_cursor", "Invalid cursor"
	case errors.Is(err, models.ErrAgentEvidenceInvalid):
		status, code, title = 400, "invalid_agent_evidence", "Invalid agent evidence"
	case errors.Is(err, models.ErrAgentEvidenceLimit):
		status, code, title = 409, "agent_evidence_capacity", "Agent evidence capacity reached"
	case errors.Is(err, models.ErrAgentEvidenceReplay):
		status, code, title = 409, "agent_evidence_replay", "Agent evidence sequence conflict"
	case errors.Is(err, models.ErrAgentEvidenceBusy), errors.Is(err, models.ErrAgentSourceBusy):
		status, code, title = 409, "agent_evidence_busy", "Agent evidence policy busy"
	case errors.Is(err, services.ErrAgentNotFound), errors.Is(err, services.ErrAgentExpired), errors.Is(err, services.ErrAgentRevoked):
		status, code, title = 401, "session_invalid", "Session invalid"
	case errors.Is(err, services.ErrAgentCapability):
		status, code, title = 403, "agent_evidence_capability", "Agent evidence capability denied"
	}
	api.AbortProblem(c, status, code, title, "The bounded evidence operation could not be completed.")
}
