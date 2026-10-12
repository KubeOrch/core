package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// AgentObservationIdentityVerifier must return a registration identity from
// verified client-certificate chains. A nil verifier fails closed.
type AgentObservationIdentityVerifier func(*http.Request) (primitive.ObjectID, error)
type AgentObservationHandler struct {
	service *services.AgentObservationService
	verify  AgentObservationIdentityVerifier
}

func NewAgentObservationHandler(service *services.AgentObservationService, verify AgentObservationIdentityVerifier) *AgentObservationHandler {
	return &AgentObservationHandler{service: service, verify: verify}
}
func (h *AgentObservationHandler) Ingest(c *gin.Context) {
	if h.verify == nil {
		writeAgentProblem(c, 401, "agent_identity_invalid", "Agent identity invalid")
		return
	}
	registrationID, err := h.verify(c.Request)
	if err != nil {
		writeAgentProblem(c, 401, "agent_identity_invalid", "Agent identity invalid")
		return
	}
	sessionID, err := primitive.ObjectIDFromHex(c.Param("sessionId"))
	if err != nil {
		writeAgentProblem(c, 401, "session_invalid", "Session invalid")
		return
	}
	auth := c.GetHeader("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		writeAgentProblem(c, 401, "session_invalid", "Session invalid")
		return
	}
	credential := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	session, _, err := h.service.AuthenticateContext(c.Request.Context(), sessionID, registrationID, credential)
	if errors.Is(err, services.ErrAgentPersistence) {
		writeAgentProblem(c, 503, "observation_unavailable", "Observation unavailable")
		return
	}
	if err != nil || session.RegistrationID != registrationID {
		writeAgentProblem(c, 401, "session_invalid", "Session invalid")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)
	d := json.NewDecoder(c.Request.Body)
	d.DisallowUnknownFields()
	var batch models.AgentObservationBatch
	if err := d.Decode(&batch); err != nil {
		writeAgentProblem(c, 400, "invalid_observation", "Invalid observation")
		return
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		writeAgentProblem(c, 400, "invalid_observation", "Invalid observation")
		return
	}
	state, err := h.service.IngestMTLS(c.Request.Context(), sessionID, registrationID, credential, batch)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrAgentNotFound), errors.Is(err, services.ErrAgentExpired), errors.Is(err, services.ErrAgentRevoked):
			writeAgentProblem(c, 401, "session_invalid", "Session invalid")
		case errors.Is(err, services.ErrObservationScope), errors.Is(err, services.ErrAgentCapability):
			writeAgentProblem(c, 403, "observation_scope_denied", "Observation scope denied")
		case errors.Is(err, services.ErrAgentReplay):
			writeAgentProblem(c, 409, "observation_replay", "Observation replay")
		case errors.Is(err, services.ErrObservationInvalid), errors.Is(err, services.ErrObservationLimit):
			writeAgentProblem(c, 400, "invalid_observation", "Invalid observation")
		default:
			writeAgentProblem(c, 503, "observation_unavailable", "Observation unavailable")
		}
		return
	}
	// Do not echo object data or any session credential to the transport response.
	c.JSON(200, gin.H{"accepted": true, "receivedAt": state.ReceivedAt, "objectCount": len(state.Objects)})
}
