package handlers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type AuditEventApplication interface {
	List(context.Context, primitive.ObjectID, models.AuditQuery) (models.AuditEventListResponse, error)
}
type AuditEventHandler struct{ application AuditEventApplication }

func NewAuditEventHandler(application AuditEventApplication) *AuditEventHandler {
	return &AuditEventHandler{application: application}
}
func (h *AuditEventHandler) List(c *gin.Context) {
	auth, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	if auth.Role() != models.MembershipRoleOwner && auth.Role() != models.MembershipRoleAdmin {
		api.WriteProblem(c, 403, "permission_denied", "Permission denied", "Workspace owner or admin role is required.")
		return
	}
	q, err := parseAuditQuery(c)
	if err != nil {
		api.WriteProblem(c, 400, "invalid_audit_query", "Invalid audit query", "Use bounded pagination, a supported action/outcome, an actor ID and RFC3339 time bounds.")
		return
	}
	response, err := h.application.List(c.Request.Context(), auth.WorkspaceID(), q)
	if err != nil {
		if errors.Is(err, repositories.ErrInvalidAuditQuery) || errors.Is(err, repositories.ErrInvalidCursor) {
			api.WriteProblem(c, 400, "invalid_audit_query", "Invalid audit query", "Invalid query or cursor.")
		} else {
			api.WriteProblem(c, 503, "audit_unavailable", "Audit unavailable", "Audit events cannot be queried at this time.")
		}
		return
	}
	c.JSON(200, response)
}
func parseAuditQuery(c *gin.Context) (models.AuditQuery, error) {
	q := models.AuditQuery{}
	for key, values := range c.Request.URL.Query() {
		switch key {
		case "limit", "cursor", "action", "outcome", "actorId", "from", "to", "actorType", "resourceType", "resourceId":
		default:
			return q, repositories.ErrInvalidAuditQuery
		}
		if len(values) != 1 || values[0] == "" {
			return q, repositories.ErrInvalidAuditQuery
		}
	}
	q.Limit = 20
	if raw := c.Query("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			return q, repositories.ErrInvalidAuditQuery
		}
		q.Limit = limit
	}
	q.Cursor = c.Query("cursor")
	if len(q.Cursor) > 1024 {
		return q, repositories.ErrInvalidAuditQuery
	}
	q.ActorType = c.Query("actorType")
	q.ResourceType = c.Query("resourceType")
	if raw := c.Query("resourceId"); raw != "" {
		id, err := primitive.ObjectIDFromHex(raw)
		if err != nil || id.IsZero() {
			return q, repositories.ErrInvalidAuditQuery
		}
		q.ResourceID = id
	}
	q.Action = c.Query("action")
	q.Outcome = c.Query("outcome")
	if raw := c.Query("actorId"); raw != "" {
		id, err := primitive.ObjectIDFromHex(raw)
		if err != nil || id.IsZero() {
			return q, repositories.ErrInvalidAuditQuery
		}
		q.ActorID = id
	}
	for _, bound := range []struct {
		key    string
		target *time.Time
	}{{"from", &q.From}, {"to", &q.To}} {
		raw := c.Query(bound.key)
		target := bound.target
		if raw != "" {
			value, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return q, repositories.ErrInvalidAuditQuery
			}
			*target = value.UTC()
		}
	}
	_, err := repositories.BuildAuditFilter(primitive.NewObjectID(), models.AuditQuery{Limit: q.Limit, Action: q.Action, Outcome: q.Outcome, ActorID: q.ActorID, ActorType: q.ActorType, ResourceType: q.ResourceType, ResourceID: q.ResourceID, From: q.From, To: q.To})
	return q, err
}

const maxAuditResponseBytes = 1 << 20

// AuditedMutation is only for finite Beta JSON mutations, never streaming routes.
// The operation and audit writes are not a Mongo transaction; a completion
// failure is explicitly ambiguous and must be reconciled by clients.
func AuditedMutation(recorder services.AuditRecorder, action string, handler gin.HandlerFunc) gin.HandlerFunc {
	return auditedMutationWithLimit(recorder, action, handler, maxAuditResponseBytes)
}

// Scoped workflows have a 12 MiB aggregate BSON budget. A history page can
// include 50 snapshots. JSON can encode each stored string byte as six bytes
// (control characters and HTML escaping), so allow that bounded expansion plus
// envelope overhead. This budget applies only to the finite workflow family;
// ordinary audited responses retain their independent 1 MiB limit.
const maxWorkflowAuditResponseBytes = 80 << 20

func AuditedWorkflowMutation(recorder services.AuditRecorder, action string, handler gin.HandlerFunc) gin.HandlerFunc {
	return auditedMutationWithLimit(recorder, action, handler, maxWorkflowAuditResponseBytes)
}

func auditedMutationWithLimit(recorder services.AuditRecorder, action string, handler gin.HandlerFunc, responseLimit int) gin.HandlerFunc {
	return func(c *gin.Context) {
		actor, ok := authenticatedUserID(c)
		if !ok {
			return
		}
		event := models.AuditEvent{RequestID: api.RequestID(c), ActorID: actor, OperationID: primitive.NewObjectID(), Action: action, Outcome: "attempted"}
		if auth, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context()); ok {
			event.WorkspaceID = auth.WorkspaceID()
		}
		if token, ok := c.Get("apiTokenId"); ok {
			if value, ok := token.(string); ok {
				event.TokenID, _ = primitive.ObjectIDFromHex(value)
			}
		}
		for _, key := range []string{"memberId", "environmentId", "releaseId", "planId", "tokenId", "applicationId", "integrationId", "registrationId", "clusterId", "importId", "ruleId", "eventId", "legacyId", "id"} {
			if raw := c.Param(key); raw != "" {
				event.ResourceID, _ = primitive.ObjectIDFromHex(raw)
				break
			}
		}
		if err := recordAudit(c, recorder, event); err != nil {
			api.WriteProblem(c, 503, "audit_unavailable", "Audit unavailable", "The action was not started because its audit record could not be persisted.")
			return
		}
		original := c.Writer
		buffered := &auditResponseWriter{ResponseWriter: original, headers: original.Header().Clone(), status: 200, size: -1, limit: responseLimit}
		c.Writer = buffered
		defer func() { c.Writer = original }()
		handler(c)
		c.Writer = original
		event.Outcome = "failed"
		if buffered.status < 400 && !buffered.overflow {
			event.Outcome = "succeeded"
		}
		if event.Outcome == "succeeded" {
			var response struct {
				ID   string `json:"id"`
				Rule struct {
					ID string `json:"id"`
				} `json:"rule"`
				Event struct {
					ID string `json:"id"`
				} `json:"event"`
				Import struct {
					ID string `json:"id"`
				} `json:"import"`
				Channel struct {
					ID string `json:"id"`
				} `json:"channel"`
				Extension struct {
					PreferenceID string `json:"preferenceId"`
				} `json:"extension"`
				Registry struct {
					ID string `json:"id"`
				} `json:"registry"`
				Token struct {
					ID string `json:"id"`
				} `json:"token"`
			}
			if json.Unmarshal(buffered.body.Bytes(), &response) == nil {
				if response.ID == "" {
					response.ID = response.Token.ID
				}
				if response.ID == "" && strings.HasPrefix(action, "notification_channel.") {
					response.ID = response.Channel.ID
				}
				if response.ID == "" && strings.HasPrefix(action, "registry.") {
					response.ID = response.Registry.ID
				}
				if response.ID == "" && strings.HasPrefix(action, "import.") {
					response.ID = response.Import.ID
				}
				if response.ID == "" && strings.HasPrefix(action, "alert_rule.") {
					response.ID = response.Rule.ID
				}
				if response.ID == "" && strings.HasPrefix(action, "alert_event.") {
					response.ID = response.Event.ID
				}
				if response.ID == "" && strings.HasPrefix(action, "extension.") {
					response.ID = response.Extension.PreferenceID
				}
				if id, err := primitive.ObjectIDFromHex(response.ID); err == nil {
					event.ResourceID = id
					if action == "workspace.created" {
						event.WorkspaceID = id
					}
				}
			}
		}
		if err := recordAudit(c, recorder, event); err != nil {
			api.WriteProblem(c, 503, "audit_completion_unavailable", "Audit completion unavailable", "The action may already have been committed. Read its current state before retrying; reuse the original idempotency key for supported creates.")
			return
		}
		if buffered.overflow {
			api.WriteProblem(c, 500, "audit_response_too_large", "Response too large", "The action may have completed, but its response exceeded the supported size. Read its current state before retrying.")
			return
		}
		// Finite Agent evidence keeps its workspace/token/source claims until
		// after completion audit, then proves them again immediately before
		// releasing the buffered page. Other operation families have no hook.
		if value, present := c.Get(evidenceBeforeResponseKey); present {
			if validate, ok := value.(func() error); !ok || validate() != nil {
				api.WriteProblem(c, 503, "agent_evidence_unavailable", "Agent evidence unavailable", "Current evidence authority could not be confirmed.")
				return
			}
		}
		for key := range original.Header() {
			original.Header().Del(key)
		}
		for key, values := range buffered.headers {
			original.Header()[key] = values
		}
		original.WriteHeader(buffered.status)
		_, _ = original.Write(buffered.body.Bytes())
	}
}
func recordAudit(c *gin.Context, recorder services.AuditRecorder, event models.AuditEvent) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	return recorder.Record(ctx, event)
}

type auditResponseWriter struct {
	gin.ResponseWriter
	headers  http.Header
	body     bytes.Buffer
	status   int
	size     int
	overflow bool
	limit    int
}

func (w *auditResponseWriter) Header() http.Header { return w.headers }
func (w *auditResponseWriter) WriteHeader(code int) {
	if w.size < 0 {
		w.status = code
	}
}
func (w *auditResponseWriter) WriteHeaderNow() {
	if w.size < 0 {
		w.size = 0
	}
}
func (w *auditResponseWriter) Write(data []byte) (int, error) {
	w.WriteHeaderNow()
	limit := w.limit
	if limit <= 0 {
		limit = maxAuditResponseBytes
	}
	if w.overflow || w.body.Len()+len(data) > limit {
		w.overflow = true
		return 0, errors.New("audit response exceeded limit")
	}
	n, err := w.body.Write(data)
	w.size += n
	return n, err
}
func (w *auditResponseWriter) WriteString(value string) (int, error) { return w.Write([]byte(value)) }
func (w *auditResponseWriter) Status() int                           { return w.status }
func (w *auditResponseWriter) Size() int                             { return w.size }
func (w *auditResponseWriter) Written() bool                         { return w.size >= 0 }
func (w *auditResponseWriter) Flush()                                { w.WriteHeaderNow() }

func (w *auditResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("audited JSON mutations cannot hijack connections")
}
func (w *auditResponseWriter) Pusher() http.Pusher { return nil }
