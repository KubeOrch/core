package handlers

import (
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"unicode/utf8"
)

type AgentRolloutHandler struct{ Service *services.AgentEventService }

func (h *AgentRolloutHandler) Get(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok {
		agentEvidenceProblem(c, services.ErrAgentEventScope)
		return
	}
	reg, err := primitive.ObjectIDFromHex(c.Param("registrationId"))
	if err != nil || reg.IsZero() || reg.Hex() != c.Param("registrationId") {
		agentEvidenceProblem(c, services.ErrAgentEventScope)
		return
	}
	values := c.Request.URL.Query()
	if len(c.Request.URL.RawQuery) > 2048 {
		agentEvidenceProblem(c, models.ErrAgentEvidenceInvalid)
		return
	}
	for key, v := range values {
		if len(v) != 1 || key != "environmentId" && key != "namespace" && key != "resourceUid" {
			agentEvidenceProblem(c, models.ErrAgentEvidenceInvalid)
			return
		}
	}
	env, err := primitive.ObjectIDFromHex(values.Get("environmentId"))
	uid := values.Get("resourceUid")
	if err != nil || env.IsZero() || env.Hex() != values.Get("environmentId") || len(uid) == 0 || len(uid) > 128 || !utf8.ValidString(uid) || values.Get("namespace") == "" {
		agentEvidenceProblem(c, models.ErrAgentEvidenceInvalid)
		return
	}
	var token *models.APIToken
	if value, present := c.Get("apiTokenIdentity"); present {
		t, valid := value.(models.APIToken)
		if !valid {
			agentEvidenceProblem(c, services.ErrAgentEventScope)
			return
		}
		token = &t
	}
	page, lease, err := h.Service.RolloutHeld(c.Request.Context(), a, token, reg, services.AgentEvidenceQuery{EnvironmentID: env, Namespace: values.Get("namespace"), ResourceID: c.Param("resourceId")}, uid)
	if err != nil {
		agentEvidenceProblem(c, err)
		return
	}
	if value, held := c.Get(evidenceHTTPLeaseKey); held {
		value.(*evidenceHTTPLease).lease = lease
		c.Set(evidenceBeforeResponseKey, lease.Validate)
	} else {
		defer lease.Finish(nil)
		if lease.Validate() != nil {
			agentEvidenceProblem(c, models.ErrAgentEvidenceUnavailable)
			return
		}
	}
	c.JSON(200, page)
}
