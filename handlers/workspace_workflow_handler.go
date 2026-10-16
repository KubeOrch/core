package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

type WorkspaceWorkflowHandler struct {
	Service *services.WorkspaceWorkflowService
}

func workflowAuthorization(c *gin.Context) (middleware.WorkspaceAuthorization, bool) {
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok {
		workflowError(c, mongo.ErrNoDocuments)
	}
	return a, ok
}
func workflowError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, mongo.ErrNoDocuments):
		api.AbortProblem(c, 404, "resource_not_found", "Resource not found", "")
	case errors.Is(err, services.ErrWorkflowAuthorization):
		api.AbortProblem(c, 403, "permission_denied", "Current workflow authority required", "")
	case errors.Is(err, services.ErrWorkflowInvalid):
		api.AbortProblem(c, 400, "invalid_workflow_request", "Unsupported workflow saved definition", "")
	case errors.Is(err, services.ErrWorkflowSizeLimit):
		api.AbortProblem(c, 409, "workflow_history_limit", "Permanent workflow history quota reached", "")
	case errors.Is(err, services.ErrWorkflowMigrationConflict):
		api.AbortProblem(c, 409, "workflow_quarantined", "Legacy workflow requires operator reconciliation", "")
	case errors.Is(err, services.ErrWorkflowBusy):
		api.AbortProblem(c, 409, "workflow_policy_busy", "Workflow policy in use; retry the same action", "")
	case errors.Is(err, services.ErrWorkflowConflict):
		api.AbortProblem(c, 409, "workflow_conflict", "Workflow changed; refresh before retrying", "")
	default:
		api.AbortProblem(c, 503, "workflows_unavailable", "Saved workflow definitions unavailable", "")
	}
}
func workflowUniqueJSON(d *json.Decoder, depth int) bool {
	if depth > 32 {
		return false
	}
	token, err := d.Token()
	if err != nil {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return true
	}
	if delim == '{' {
		seen := map[string]bool{}
		for d.More() {
			token, err = d.Token()
			key, ok := token.(string)
			if err != nil || !ok || seen[key] {
				return false
			}
			seen[key] = true
			if !workflowUniqueJSON(d, depth+1) {
				return false
			}
		}
		token, err = d.Token()
		return err == nil && token == json.Delim('}')
	}
	if delim == '[' {
		for d.More() {
			if !workflowUniqueJSON(d, depth+1) {
				return false
			}
		}
		token, err = d.Token()
		return err == nil && token == json.Delim(']')
	}
	return false
}

// encoding/json accepts case-insensitive struct field names. Saved-definition
// requests instead use the exact documented keys, including nodes and positions;
// authored maps keep their case-sensitive keys for the positive graph validator.
func workflowExactJSON(raw json.RawMessage, shape reflect.Type) bool {
	if shape == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return false
	}
	for shape.Kind() == reflect.Pointer {
		shape = shape.Elem()
	}
	switch shape.Kind() {
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return false
		}
		var required []string
		switch shape {
		case reflect.TypeOf(models.WorkflowNode{}):
			required = []string{"id", "type", "position", "data"}
		case reflect.TypeOf(models.Position{}):
			required = []string{"x", "y"}
		case reflect.TypeOf(models.WorkflowEdge{}):
			required = []string{"id", "source", "target"}
		}
		for _, name := range required {
			if _, present := fields[name]; !present {
				return false
			}
		}
		allowed := map[string]reflect.Type{}
		for i := 0; i < shape.NumField(); i++ {
			field := shape.Field(i)
			name := strings.Split(field.Tag.Get("json"), ",")[0]
			if field.IsExported() && name != "-" && name != "" {
				allowed[name] = field.Type
			}
		}
		for name, value := range fields {
			field, ok := allowed[name]
			if !ok || !workflowExactJSON(value, field) {
				return false
			}
		}
	case reflect.Slice:
		var values []json.RawMessage
		if json.Unmarshal(raw, &values) != nil {
			return false
		}
		for _, value := range values {
			if !workflowExactJSON(value, shape.Elem()) {
				return false
			}
		}
	}
	return true
}

func workflowBody(c *gin.Context, out any) bool {
	if len(c.Request.URL.Query()) != 0 {
		workflowError(c, services.ErrWorkflowInvalid)
		return false
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	raw, err := io.ReadAll(c.Request.Body)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		api.AbortProblem(c, 413, "workflow_request_too_large", "Workflow request too large", "")
		return false
	}
	raw = bytes.TrimSpace(raw)
	if err != nil || !utf8.Valid(raw) || len(raw) == 0 || raw[0] != '{' {
		workflowError(c, services.ErrWorkflowInvalid)
		return false
	}
	unique := json.NewDecoder(bytes.NewReader(raw))
	if !workflowUniqueJSON(unique, 0) {
		workflowError(c, services.ErrWorkflowInvalid)
		return false
	}
	if _, err = unique.Token(); err != io.EOF {
		workflowError(c, services.ErrWorkflowInvalid)
		return false
	}
	if !workflowExactJSON(raw, reflect.TypeOf(out)) {
		workflowError(c, services.ErrWorkflowInvalid)
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		workflowError(c, services.ErrWorkflowInvalid)
		return false
	}
	return true
}
func workflowNoBody(c *gin.Context) bool {
	if len(c.Request.URL.Query()) != 0 {
		workflowError(c, services.ErrWorkflowInvalid)
		return false
	}
	if c.Request.Body == nil {
		return true
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 17))
	if err != nil || len(raw) > 16 || len(bytes.TrimSpace(raw)) != 0 && string(bytes.TrimSpace(raw)) != "{}" {
		workflowError(c, services.ErrWorkflowInvalid)
		return false
	}
	return true
}
func workflowExpected(c *gin.Context) (int64, bool) {
	raw := c.GetHeader("If-Match")
	value := raw
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		value = value[1 : len(value)-1]
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if !extensionRevisionPattern.MatchString(raw) || err != nil || n < 0 || n > models.WorkspaceWorkflowReceiptLimit {
		api.AbortProblem(c, 428, "workflow_revision_required", "Current workflow revision required in If-Match", "")
		return 0, false
	}
	return n, true
}
func workflowID(c *gin.Context) (primitive.ObjectID, bool) {
	raw := c.Param("id")
	id, err := primitive.ObjectIDFromHex(raw)
	if err != nil || id.IsZero() || id.Hex() != raw {
		workflowError(c, mongo.ErrNoDocuments)
		return id, false
	}
	return id, true
}
func workflowQuery(c *gin.Context, allowed ...string) bool {
	keys := map[string]bool{}
	for _, key := range allowed {
		keys[key] = true
	}
	for key, values := range c.Request.URL.Query() {
		if !keys[key] || len(values) != 1 || values[0] == "" {
			workflowError(c, services.ErrWorkflowInvalid)
			return false
		}
	}
	return true
}
func workflowInt(c *gin.Context, key string, fallback, max int) (int, bool) {
	raw := c.Query(key)
	if raw == "" {
		return fallback, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > max || strconv.Itoa(n) != raw {
		workflowError(c, services.ErrWorkflowInvalid)
		return 0, false
	}
	return n, true
}
func workflowResult(c *gin.Context, row models.WorkspaceWorkflowResponse, replay bool, status int) {
	if replay {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(status, gin.H{"id": row.ID.Hex(), "workflow": row, "message": "Saved workflow definition updated"})
}
func (h *WorkspaceWorkflowHandler) List(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	if !ok || !workflowQuery(c, "limit", "cursor") {
		return
	}
	limit, ok := workflowInt(c, "limit", 20, 50)
	if !ok {
		return
	}
	out, err := h.Service.List(c.Request.Context(), a, limit, c.Query("cursor"))
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(200, out)
}
func (h *WorkspaceWorkflowHandler) Get(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	id, valid := workflowID(c)
	if !ok || !valid || !workflowQuery(c) {
		return
	}
	row, err := h.Service.Get(c.Request.Context(), a, id)
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(200, row)
}
func (h *WorkspaceWorkflowHandler) Create(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	if !ok {
		return
	}
	expected, ok := workflowExpected(c)
	if !ok {
		return
	}
	var req models.CreateWorkspaceWorkflowRequest
	if !workflowBody(c, &req) {
		return
	}
	row, replay, err := h.Service.Create(c.Request.Context(), a, req, c.GetHeader("Idempotency-Key"), expected)
	if err != nil {
		workflowError(c, err)
		return
	}
	workflowResult(c, row, replay, 201)
}
func (h *WorkspaceWorkflowHandler) Update(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	id, valid := workflowID(c)
	if !ok || !valid {
		return
	}
	expected, ok := workflowExpected(c)
	if !ok {
		return
	}
	var req models.UpdateWorkspaceWorkflowRequest
	if !workflowBody(c, &req) {
		return
	}
	row, replay, err := h.Service.Update(c.Request.Context(), a, id, req, c.GetHeader("Idempotency-Key"), expected, false)
	if err != nil {
		workflowError(c, err)
		return
	}
	workflowResult(c, row, replay, 200)
}
func (h *WorkspaceWorkflowHandler) Delete(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	id, valid := workflowID(c)
	if !ok || !valid || !workflowNoBody(c) {
		return
	}
	expected, ok := workflowExpected(c)
	if !ok {
		return
	}
	row, replay, err := h.Service.Update(c.Request.Context(), a, id, models.UpdateWorkspaceWorkflowRequest{}, c.GetHeader("Idempotency-Key"), expected, true)
	if err != nil {
		workflowError(c, err)
		return
	}
	workflowResult(c, row, replay, 200)
}
func (h *WorkspaceWorkflowHandler) Clone(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	id, valid := workflowID(c)
	if !ok || !valid {
		return
	}
	expected, ok := workflowExpected(c)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !workflowBody(c, &req) {
		return
	}
	row, replay, err := h.Service.Clone(c.Request.Context(), a, id, req.Name, c.GetHeader("Idempotency-Key"), expected)
	if err != nil {
		workflowError(c, err)
		return
	}
	workflowResult(c, row, replay, 201)
}
func (h *WorkspaceWorkflowHandler) Legacy(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	if !ok || !workflowQuery(c, "limit", "cursor") {
		return
	}
	limit, ok := workflowInt(c, "limit", 20, 50)
	if !ok {
		return
	}
	out, err := h.Service.Legacy(c.Request.Context(), a, limit, c.Query("cursor"))
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(200, out)
}
func (h *WorkspaceWorkflowHandler) Migrate(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	if !ok {
		return
	}
	expected, ok := workflowExpected(c)
	if !ok {
		return
	}
	var req models.MigrateWorkspaceWorkflowRequest
	if !workflowBody(c, &req) {
		return
	}
	row, replay, err := h.Service.Migrate(c.Request.Context(), a, req, c.GetHeader("Idempotency-Key"), expected)
	if err != nil {
		workflowError(c, err)
		return
	}
	workflowResult(c, row, replay, 200)
}
func (h *WorkspaceWorkflowHandler) ArchiveLegacy(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	id, valid := workflowID(c)
	if !ok || !valid || !workflowNoBody(c) {
		return
	}
	expected, ok := workflowExpected(c)
	if !ok {
		return
	}
	row, replay, err := h.Service.ArchiveLegacy(c.Request.Context(), a, id, c.GetHeader("Idempotency-Key"), expected)
	if err != nil {
		workflowError(c, err)
		return
	}
	if replay {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(200, gin.H{"workflow": row})
}
func (h *WorkspaceWorkflowHandler) Runtime(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	id, valid := workflowID(c)
	if !ok || !valid {
		return
	}
	if _, err := h.Service.Get(c.Request.Context(), a, id); err != nil {
		workflowError(c, err)
		return
	}
	api.AbortProblem(c, 409, "workspace_workflow_runtime_unavailable", "Workflow execution and historical runtime evidence unavailable", "Saved definitions do not authorize deployment, live status, logs, diagnostics or execution.")
}
func (h *WorkspaceWorkflowHandler) Runs(c *gin.Context) { h.Runtime(c) }
func (h *WorkspaceWorkflowHandler) history(c *gin.Context) ([]models.WorkspaceWorkflowSnapshot, bool) {
	a, ok := workflowAuthorization(c)
	id, valid := workflowID(c)
	if !ok || !valid {
		return nil, false
	}
	items, err := h.Service.History(c.Request.Context(), a, id)
	if err != nil {
		workflowError(c, err)
		return nil, false
	}
	return items, true
}
func (h *WorkspaceWorkflowHandler) Versions(c *gin.Context) {
	if !workflowQuery(c, "page", "limit") {
		return
	}
	page, ok := workflowInt(c, "page", 1, 100)
	if !ok {
		return
	}
	limit, ok := workflowInt(c, "limit", 10, 50)
	if !ok {
		return
	}
	items, ok := h.history(c)
	if !ok {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Version > items[j].Version })
	start := (page - 1) * limit
	if start > len(items) {
		start = len(items)
	}
	end := start + limit
	if end > len(items) {
		end = len(items)
	}
	c.JSON(200, gin.H{"versions": items[start:end], "total": len(items), "page": page, "limit": limit})
}
func workflowVersionNumber(c *gin.Context) (int, bool) {
	raw := c.Param("version")
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 100 || strconv.Itoa(n) != raw {
		workflowError(c, mongo.ErrNoDocuments)
		return 0, false
	}
	return n, true
}
func (h *WorkspaceWorkflowHandler) Version(c *gin.Context) {
	if !workflowQuery(c) {
		return
	}
	number, ok := workflowVersionNumber(c)
	if !ok {
		return
	}
	items, ok := h.history(c)
	if !ok {
		return
	}
	if number > len(items) {
		workflowError(c, mongo.ErrNoDocuments)
		return
	}
	c.JSON(200, items[number-1])
}
func (h *WorkspaceWorkflowHandler) mutateVersion(c *gin.Context, operation string) {
	a, ok := workflowAuthorization(c)
	id, valid := workflowID(c)
	if !ok || !valid {
		return
	}
	expected, ok := workflowExpected(c)
	if !ok {
		return
	}
	number := 0
	if operation != "snapshot" {
		number, ok = workflowVersionNumber(c)
		if !ok {
			return
		}
	}
	var req models.WorkspaceWorkflowVersionRequest
	if operation == "restore" {
		if !workflowNoBody(c) {
			return
		}
	} else if !workflowBody(c, &req) {
		return
	}
	v, row, replay, err := h.Service.VersionMutation(c.Request.Context(), a, id, number, req, c.GetHeader("Idempotency-Key"), expected, operation)
	if err != nil {
		workflowError(c, err)
		return
	}
	if replay {
		c.Header("Idempotency-Replayed", "true")
	}
	status := 200
	if operation == "snapshot" {
		status = 201
	}
	c.JSON(status, gin.H{"version": v, "workflow": row, "message": "Saved workflow version updated"})
}
func (h *WorkspaceWorkflowHandler) CreateVersion(c *gin.Context) { h.mutateVersion(c, "snapshot") }
func (h *WorkspaceWorkflowHandler) UpdateVersion(c *gin.Context) {
	h.mutateVersion(c, "version_metadata")
}
func (h *WorkspaceWorkflowHandler) Restore(c *gin.Context) { h.mutateVersion(c, "restore") }
func (h *WorkspaceWorkflowHandler) Compare(c *gin.Context) {
	if !workflowQuery(c, "v1", "v2") || c.Query("v1") == "" || c.Query("v2") == "" {
		workflowError(c, services.ErrWorkflowInvalid)
		return
	}
	from, ok := workflowInt(c, "v1", 0, 100)
	if !ok {
		return
	}
	to, ok := workflowInt(c, "v2", 0, 100)
	if !ok {
		return
	}
	items, ok := h.history(c)
	if !ok {
		return
	}
	if from > len(items) || to > len(items) {
		workflowError(c, mongo.ErrNoDocuments)
		return
	}
	convert := func(v models.WorkspaceWorkflowSnapshot) *models.WorkflowVersionDoc {
		return &models.WorkflowVersionDoc{Version: v.Version, Nodes: v.Nodes, Edges: v.Edges}
	}
	c.JSON(200, services.CompareVersionDocuments(convert(items[from-1]), convert(items[to-1])))
}
