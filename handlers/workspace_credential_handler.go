package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

type WorkspaceCredentialHandler struct {
	Service *services.WorkspaceCredentialService
}

func NewWorkspaceCredentialHandler(kind string) *WorkspaceCredentialHandler {
	return &WorkspaceCredentialHandler{Service: services.NewWorkspaceCredentialService(kind)}
}

func credentialError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, mongo.ErrNoDocuments):
		api.AbortProblem(c, 404, "resource_not_found", "Resource not found", "")
	case errors.Is(err, services.ErrCredentialAuthorization):
		api.AbortProblem(c, 403, "permission_denied", "Current unrestricted workspace authority required", "")
	case errors.Is(err, services.ErrCredentialInvalid), errors.Is(err, services.ErrRegistryInvalid), errors.Is(err, services.ErrChannelInvalid):
		api.AbortProblem(c, 400, "invalid_credential_request", "Invalid credential configuration or destination not approved", "")
	case errors.Is(err, services.ErrCredentialBusy):
		api.AbortProblem(c, 409, "credential_policy_busy", "Credential policy in use; retry the exact action", "")
	case errors.Is(err, services.ErrCredentialConflict):
		api.AbortProblem(c, 409, "credential_conflict", "Credential changed; refresh before retrying", "")
	case errors.Is(err, services.ErrCredentialLimit):
		api.AbortProblem(c, 409, "credential_permanent_limit", "Permanent credential quota reached", "")
	case errors.Is(err, services.ErrCredentialQuarantined):
		api.AbortProblem(c, 409, "credential_quarantined", "Credential requires operator reconciliation", "")
	default:
		api.AbortProblem(c, 503, "credentials_unavailable", "Credential metadata unavailable", "")
	}
}

func credentialAuthorization(c *gin.Context) (middleware.WorkspaceAuthorization, bool) {
	c.Header("Cache-Control", "no-store")
	if _, token := c.Get("apiTokenIdentity"); token {
		api.AbortProblem(c, 403, "session_identity_required", "Interactive session required", "")
		return middleware.WorkspaceAuthorization{}, false
	}
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok || a.WorkspaceID().IsZero() || a.UserID().IsZero() {
		credentialError(c, services.ErrCredentialAuthorization)
		return a, false
	}
	return a, true
}

func credentialID(c *gin.Context) (primitive.ObjectID, bool) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil || id.IsZero() || id.Hex() != c.Param("id") {
		credentialError(c, services.ErrCredentialInvalid)
		return id, false
	}
	return id, true
}

func credentialRevision(c *gin.Context) (int64, bool) {
	raw := c.GetHeader("If-Match")
	value := strings.Trim(raw, "\"")
	revision, err := strconv.ParseInt(value, 10, 64)
	if err != nil || revision < 0 || revision >= 1<<53-1 || strconv.FormatInt(revision, 10) != value || raw != value && raw != "\""+value+"\"" {
		api.AbortProblem(c, 428, "credential_revision_required", "Current numeric revision required in If-Match", "")
		return 0, false
	}
	return revision, true
}

func credentialBody(c *gin.Context, out any) bool {
	if len(c.Request.URL.Query()) != 0 {
		credentialError(c, services.ErrCredentialInvalid)
		return false
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	raw, err := io.ReadAll(c.Request.Body)
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		api.AbortProblem(c, 413, "credential_request_too_large", "Credential request too large", "")
		return false
	}
	raw = bytes.TrimSpace(raw)
	if err != nil || len(raw) == 0 || !utf8.Valid(raw) || raw[0] != '{' {
		credentialError(c, services.ErrCredentialInvalid)
		return false
	}
	unique := json.NewDecoder(bytes.NewReader(raw))
	if !workflowUniqueJSON(unique, 0) {
		credentialError(c, services.ErrCredentialInvalid)
		return false
	}
	if _, err = unique.Token(); err != io.EOF || !workflowExactJSON(raw, reflect.TypeOf(out)) {
		credentialError(c, services.ErrCredentialInvalid)
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(out) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		credentialError(c, services.ErrCredentialInvalid)
		return false
	}
	return true
}

func credentialEmptyBody(c *gin.Context) bool {
	if len(c.Request.URL.Query()) != 0 {
		credentialError(c, services.ErrCredentialInvalid)
		return false
	}
	if c.Request.Body == nil {
		return true
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 1025))
	if err != nil || len(bytes.TrimSpace(raw)) != 0 {
		credentialError(c, services.ErrCredentialInvalid)
		return false
	}
	return true
}

func (h *WorkspaceCredentialHandler) payload(c *gin.Context) (any, bool) {
	if h.Service.Kind == services.CredentialRegistry {
		var req services.WorkspaceRegistryRequest
		ok := credentialBody(c, &req)
		return req, ok
	}
	var req services.NotificationChannelRequest
	ok := credentialBody(c, &req)
	return req, ok
}

func credentialReply(c *gin.Context, status int, result any, replay bool) {
	if replay {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(status, result)
}

func (h *WorkspaceCredentialHandler) List(c *gin.Context)       { h.list(c, false) }
func (h *WorkspaceCredentialHandler) LegacyList(c *gin.Context) { h.list(c, true) }
func (h *WorkspaceCredentialHandler) list(c *gin.Context, legacy bool) {
	a, ok := credentialAuthorization(c)
	if !ok {
		return
	}
	query := c.Request.URL.Query()
	for key, values := range query {
		if key != "limit" && key != "cursor" || len(values) != 1 {
			credentialError(c, services.ErrCredentialInvalid)
			return
		}
	}
	limit := 20
	if raw, exists := query["limit"]; exists {
		parsed, err := strconv.Atoi(raw[0])
		if err != nil || strconv.Itoa(parsed) != raw[0] {
			credentialError(c, services.ErrCredentialInvalid)
			return
		}
		limit = parsed
	}
	out, err := h.Service.List(c.Request.Context(), a, limit, query.Get("cursor"), legacy)
	if err != nil {
		credentialError(c, err)
		return
	}
	c.JSON(200, out)
}

func (h *WorkspaceCredentialHandler) Get(c *gin.Context) {
	a, ok := credentialAuthorization(c)
	if !ok {
		return
	}
	id, ok := credentialID(c)
	if !ok {
		return
	}
	if !credentialEmptyBody(c) {
		return
	}
	out, err := h.Service.Get(c.Request.Context(), a, id)
	if err != nil {
		credentialError(c, err)
		return
	}
	c.JSON(200, out)
}

func (h *WorkspaceCredentialHandler) Create(c *gin.Context) {
	a, ok := credentialAuthorization(c)
	if !ok {
		return
	}
	revision, ok := credentialRevision(c)
	if !ok {
		return
	}
	payload, ok := h.payload(c)
	if !ok {
		return
	}
	out, replay, err := h.Service.Create(c.Request.Context(), a, c.GetHeader("Idempotency-Key"), revision, payload)
	if err != nil {
		credentialError(c, err)
		return
	}
	credentialReply(c, 201, out, replay)
}

func (h *WorkspaceCredentialHandler) Replace(c *gin.Context) { h.mutate(c, "replace") }
func (h *WorkspaceCredentialHandler) Revoke(c *gin.Context)  { h.mutate(c, "revoke") }
func (h *WorkspaceCredentialHandler) Test(c *gin.Context)    { h.mutate(c, "test") }
func (h *WorkspaceCredentialHandler) mutate(c *gin.Context, operation string) {
	a, ok := credentialAuthorization(c)
	if !ok {
		return
	}
	id, ok := credentialID(c)
	if !ok {
		return
	}
	revision, ok := credentialRevision(c)
	if !ok {
		return
	}
	var payload any
	if operation == "replace" {
		var valid bool
		payload, valid = h.payload(c)
		if !valid {
			return
		}
	} else if !credentialEmptyBody(c) {
		return
	}
	out, replay, err := h.Service.Mutate(c.Request.Context(), a, id, revision, c.GetHeader("Idempotency-Key"), operation, payload)
	if err != nil {
		credentialError(c, err)
		return
	}
	credentialReply(c, 200, out, replay)
}

func (h *WorkspaceCredentialHandler) LegacyReplace(c *gin.Context) {
	a, ok := credentialAuthorization(c)
	if !ok {
		return
	}
	id, ok := credentialID(c)
	if !ok {
		return
	}
	revision, ok := credentialRevision(c)
	if !ok {
		return
	}
	payload, ok := h.payload(c)
	if !ok {
		return
	}
	out, replay, err := h.Service.LegacyReplace(c.Request.Context(), a, id, revision, c.GetHeader("Idempotency-Key"), payload)
	if err != nil {
		credentialError(c, err)
		return
	}
	credentialReply(c, 200, out, replay)
}

func (h *WorkspaceCredentialHandler) LegacyArchive(c *gin.Context) {
	a, ok := credentialAuthorization(c)
	if !ok {
		return
	}
	id, ok := credentialID(c)
	if !ok {
		return
	}
	revision, ok := credentialRevision(c)
	if !ok {
		return
	}
	if !credentialEmptyBody(c) {
		return
	}
	out, replay, err := h.Service.LegacyArchive(c.Request.Context(), a, id, revision, c.GetHeader("Idempotency-Key"))
	if err != nil {
		credentialError(c, err)
		return
	}
	credentialReply(c, 200, out, replay)
}
