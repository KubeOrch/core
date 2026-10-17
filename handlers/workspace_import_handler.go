package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"io"
	"net/http"
	"strconv"
	"unicode/utf8"
)

type WorkspaceImportHandler struct {
	Service *services.WorkspaceImportService
}

func importScope(c *gin.Context) (middleware.WorkspaceAuthorization, bool) {
	c.Header("Cache-Control", "no-store")
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok {
		api.WriteProblem(c, 404, "resource_not_found", "Resource not found", "")
		return a, false
	}
	if _, token := c.Get("apiTokenIdentity"); token {
		api.WriteProblem(c, 403, "session_required", "Session required", "")
		return a, false
	}
	return a, true
}
func importError(c *gin.Context, err error) {
	if quotaProblem(c, err) {
		return
	}
	status, code, title := 503, "imports_unavailable", "Import jobs unavailable"
	switch {
	case errors.Is(err, services.ErrImportAuthorization):
		status, code, title = 403, "permission_denied", "Current workspace access required"
	case errors.Is(err, repositories.ErrImportNotFound):
		status, code, title = 404, "import_not_found", "Import not found"
	case errors.Is(err, repositories.ErrImportConflict):
		status, code, title = 409, "import_conflict", "Import changed or operation is already reserved; refresh before retrying"
	case errors.Is(err, services.ErrInvalidImportRequest):
		status, code, title = 400, "invalid_import_request", "Invalid import request"
	}
	api.WriteProblem(c, status, code, title, "")
}
func importID(c *gin.Context) (primitive.ObjectID, bool) {
	raw := c.Param("importId")
	id, err := primitive.ObjectIDFromHex(raw)
	if err != nil || id.IsZero() || id.Hex() != raw {
		importError(c, repositories.ErrImportNotFound)
		return id, false
	}
	return id, true
}
func importExpected(c *gin.Context) (int64, bool) {
	raw := c.GetHeader("If-Match")
	value := raw
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		value = value[1 : len(value)-1]
	}
	revision, err := strconv.ParseInt(value, 10, 64)
	if !extensionRevisionPattern.MatchString(raw) || err != nil || revision < 0 || revision > 1<<53-2 {
		api.WriteProblem(c, 428, "import_revision_required", "Current import revision required in If-Match", "")
		return 0, false
	}
	return revision, true
}
func closedImportBody(raw []byte, allowed, required []string) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	permitted := map[string]bool{}
	for _, key := range allowed {
		permitted[key] = true
	}
	for d.More() {
		token, e := d.Token()
		if e != nil {
			return false
		}
		key, ok := token.(string)
		if !ok || seen[key] || !permitted[key] {
			return false
		}
		seen[key] = true
		value, e := d.Token()
		if e != nil {
			return false
		}
		if _, ok = value.(string); !ok {
			return false
		}
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return false
	}
	for _, key := range required {
		if !seen[key] {
			return false
		}
	}
	_, err = d.Token()
	return err == io.EOF
}
func importBody(c *gin.Context, destination any, allowed, required []string) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10)
	raw, err := io.ReadAll(c.Request.Body)
	var oversized *http.MaxBytesError
	if errors.As(err, &oversized) {
		api.WriteProblem(c, 413, "import_request_too_large", "Import request too large", "")
		return false
	}
	if err != nil || !utf8.Valid(raw) || !closedImportBody(raw, allowed, required) || json.Unmarshal(raw, destination) != nil {
		importError(c, services.ErrInvalidImportRequest)
		return false
	}
	return true
}

var importInputFields = []string{"environmentId", "namespace", "fileName", "fileContent"}

func importResult(c *gin.Context, status int, workspace primitive.ObjectID, result models.WorkspaceImportResponse, replayed bool) {
	if replayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(status, gin.H{"workspaceId": workspace.Hex(), "import": result})
}
func (h *WorkspaceImportHandler) Start(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	var request models.StartWorkspaceImportRequest
	if !importBody(c, &request, importInputFields, importInputFields) {
		return
	}
	result, replayed, err := h.Service.Start(c.Request.Context(), a, request, c.GetHeader("Idempotency-Key"))
	if err != nil {
		importError(c, err)
		return
	}
	importResult(c, 202, a.WorkspaceID(), result, replayed)
}
func (h *WorkspaceImportHandler) Get(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	id, ok := importID(c)
	if !ok {
		return
	}
	result, err := h.Service.Get(c.Request.Context(), a, id)
	if err != nil {
		importError(c, err)
		return
	}
	importResult(c, 200, a.WorkspaceID(), result, false)
}
func (h *WorkspaceImportHandler) List(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	limit := 25
	cursor := ""
	query := c.Request.URL.Query()
	for key, values := range query {
		if (key != "limit" && key != "cursor") || len(values) != 1 {
			importError(c, services.ErrInvalidImportRequest)
			return
		}
	}
	if raw, present := query["limit"]; present {
		value, err := strconv.Atoi(raw[0])
		if err != nil || value < 1 || value > 50 || strconv.Itoa(value) != raw[0] {
			importError(c, services.ErrInvalidImportRequest)
			return
		}
		limit = value
	}
	if raw, present := query["cursor"]; present {
		if raw[0] == "" || len(raw[0]) > 128 {
			importError(c, services.ErrInvalidImportRequest)
			return
		}
		cursor = raw[0]
	}
	rows, page, err := h.Service.List(c.Request.Context(), a, limit, cursor)
	if err != nil {
		importError(c, err)
		return
	}
	c.JSON(200, gin.H{"workspaceId": a.WorkspaceID().Hex(), "items": rows, "pageInfo": page})
}
func (h *WorkspaceImportHandler) Legacy(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	if len(c.Request.URL.Query()) > 0 {
		importError(c, services.ErrInvalidImportRequest)
		return
	}
	rows, err := h.Service.Legacy(c.Request.Context(), a)
	if err != nil {
		importError(c, err)
		return
	}
	c.JSON(200, gin.H{"workspaceId": a.WorkspaceID().Hex(), "items": rows})
}
func (h *WorkspaceImportHandler) Migrate(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	expected, ok := importExpected(c)
	if !ok {
		return
	}
	fields := append([]string{"legacyId"}, importInputFields...)
	var request models.MigrateWorkspaceImportRequest
	if !importBody(c, &request, fields, fields) {
		return
	}
	result, replayed, err := h.Service.Migrate(c.Request.Context(), a, request, c.GetHeader("Idempotency-Key"), expected)
	if err != nil {
		importError(c, err)
		return
	}
	importResult(c, 202, a.WorkspaceID(), result, replayed)
}
func (h *WorkspaceImportHandler) Cancel(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	id, ok := importID(c)
	if !ok {
		return
	}
	expected, ok := importExpected(c)
	if !ok {
		return
	}
	var request struct{}
	if !importBody(c, &request, nil, nil) {
		return
	}
	result, replayed, err := h.Service.Cancel(c.Request.Context(), a, id, c.GetHeader("Idempotency-Key"), expected)
	if err != nil {
		importError(c, err)
		return
	}
	importResult(c, 200, a.WorkspaceID(), result, replayed)
}
func (h *WorkspaceImportHandler) Draft(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	id, ok := importID(c)
	if !ok {
		return
	}
	expected, ok := importExpected(c)
	if !ok {
		return
	}
	var request models.WorkspaceImportDraftRequest
	if !importBody(c, &request, []string{"name", "description", "analysisDigest"}, []string{"name", "analysisDigest"}) {
		return
	}
	application, result, replayed, err := h.Service.Draft(c.Request.Context(), a, id, request, c.GetHeader("Idempotency-Key"), expected)
	if err != nil {
		importError(c, err)
		return
	}
	status := 201
	if replayed {
		c.Header("Idempotency-Replayed", "true")
		status = 200
	}
	c.JSON(status, gin.H{"workspaceId": a.WorkspaceID().Hex(), "application": application, "import": result})
}
