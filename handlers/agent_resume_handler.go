package handlers

import (
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/agenttransport"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"golang.org/x/time/rate"
	"net/http"
)

var agentResumeLimiter = rate.NewLimiter(20, 40)

func resumeIdentity(c *gin.Context) (primitive.ObjectID, bool) {
	identity, err := agenttransport.RegistrationIdentity(c.Request)
	id, pathErr := primitive.ObjectIDFromHex(c.Param("registrationId"))
	if err != nil || pathErr != nil || identity != id {
		writeAgentProblem(c, 401, "client_certificate_required", "Verified registration certificate required")
		return primitive.NilObjectID, false
	}
	return id, true
}
func resumeRateAllowed(c *gin.Context) bool {
	if agentResumeLimiter.Allow() {
		return true
	}
	c.Header("Retry-After", "1")
	writeAgentProblem(c, 429, "rate_limited", "Resume rate exceeded")
	return false
}
func resumeProblem(c *gin.Context, err error) {
	if errors.Is(err, models.ErrAgentSourceBusy) {
		c.Header("Retry-After", "1")
		writeAgentProblem(c, 409, "agent_source_busy", "Source is in a bounded alert operation; retry")
		return
	}
	if errors.Is(err, services.ErrAgentPersistence) {
		writeAgentProblem(c, 500, "internal_error", "Agent persistence unavailable")
		return
	}
	if errors.Is(err, services.ErrAgentReplay) {
		writeAgentProblem(c, 409, "session_changed", "Session changed; fetch resume information again")
		return
	}
	writeAgentProblem(c, 401, "resume_denied", "Active registration required")
}
func (h *AgentRegistrationHandler) ResumeInfo(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := resumeIdentity(c)
	if !ok {
		return
	}
	if !resumeRateAllowed(c) {
		return
	}
	r, err := h.Service.ResumeInfoContext(c.Request.Context(), id)
	if err != nil {
		resumeProblem(c, err)
		return
	}
	current := ""
	if r.CurrentSessionID != primitive.NilObjectID {
		current = r.CurrentSessionID.Hex()
	}
	c.JSON(http.StatusOK, gin.H{"currentSessionId": current, "registration": r})
}
func (h *AgentRegistrationHandler) Resume(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := resumeIdentity(c)
	if !ok {
		return
	}
	if !resumeRateAllowed(c) {
		return
	}
	var req struct {
		ExpectedSessionID *string `json:"expectedSessionId"`
	}
	if err := decodeAgent(c, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeAgentProblem(c, 413, "request_too_large", "Request too large")
			return
		}
		writeAgentProblem(c, 400, "invalid_request", "Invalid resume request")
		return
	}
	if req.ExpectedSessionID == nil {
		writeAgentProblem(c, 400, "invalid_request", "expectedSessionId is required")
		return
	}
	expected := primitive.NilObjectID
	if *req.ExpectedSessionID != "" {
		var err error
		expected, err = primitive.ObjectIDFromHex(*req.ExpectedSessionID)
		if err != nil {
			writeAgentProblem(c, 400, "invalid_request", "Invalid expected session")
			return
		}
	}
	s, credential, err := h.Service.ResumeCredentialContext(c.Request.Context(), id, expected)
	if err != nil {
		resumeProblem(c, err)
		return
	}
	c.JSON(200, gin.H{"session": s, "credential": credential})
}
