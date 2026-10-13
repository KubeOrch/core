package handlers

import (
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
)

type ReadOnlyContextHandler struct {
	Service *services.ReadOnlyContextService
	Audit   services.AuditRecorder
}

func (h *ReadOnlyContextHandler) Context(c *gin.Context)  { h.read(c, "context") }
func (h *ReadOnlyContextHandler) Explain(c *gin.Context)  { h.read(c, "explain") }
func (h *ReadOnlyContextHandler) Diagnose(c *gin.Context) { h.read(c, "diagnose") }
func (h *ReadOnlyContextHandler) read(c *gin.Context, mode string) {
	c.Header("Cache-Control", "no-store")
	auth, id, ok := domainResourceAuthorization(c, "applicationId")
	if !ok {
		return
	}
	for key, values := range c.Request.URL.Query() {
		if key != "componentId" || len(values) != 1 || values[0] == "" || len(values[0]) > 1024 {
			api.WriteProblem(c, 400, "invalid_context_selection", "Invalid context selection", "Only one bounded componentId selection is supported.")
			return
		}
	}
	var result any
	var err error
	if mode == "context" {
		result, err = h.Service.Context(c.Request.Context(), auth, id, c.Query("componentId"))
	} else {
		result, err = h.Service.Insights(c.Request.Context(), auth, id, c.Query("componentId"), mode)
	}
	if err != nil {
		switch {
		case errors.Is(err, services.ErrApplicationNotFound), errors.Is(err, services.ErrEnvironmentNotFound), errors.Is(err, services.ErrInventoryNotFound):
			api.WriteProblem(c, 404, "resource_not_found", "Resource not found", "The authorized application or component was not found.")
		case errors.Is(err, services.ErrReadOnlyContextLimit):
			api.WriteProblem(c, 503, "context_limit_exceeded", "Context limit exceeded", "Select a smaller application or component; a complete bounded context cannot be returned.")
		default:
			api.WriteProblem(c, 503, "context_unavailable", "Context unavailable", "The current authorized context cannot be read.")
		}
		return
	}
	action := map[string]string{"context": "application.context_read", "explain": "application.explained", "diagnose": "application.diagnosed"}[mode]
	event := models.AuditEvent{WorkspaceID: auth.WorkspaceID(), ActorID: auth.UserID(), OperationID: primitive.NewObjectID(), ResourceID: id, RequestID: api.RequestID(c), Action: action, Outcome: "succeeded"}
	if token, ok := c.Get("apiTokenId"); ok {
		if raw, ok := token.(string); ok {
			event.TokenID, _ = primitive.ObjectIDFromHex(raw)
		}
	}
	if h.Audit == nil || recordAudit(c, h.Audit, event) != nil {
		api.WriteProblem(c, 503, "audit_unavailable", "Audit unavailable", "Context was not disclosed because its read audit could not be persisted.")
		return
	}
	c.JSON(http.StatusOK, result)
}
