package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type WorkspaceDirectClusterHandler struct {
	Service *services.WorkspaceDirectClusterService
}

func directID(c *gin.Context, key string) (primitive.ObjectID, bool) {
	raw := c.Param(key)
	id, err := primitive.ObjectIDFromHex(raw)
	if err != nil || id.IsZero() || id.Hex() != raw {
		directProblem(c, models.ErrDirectClusterNotFound)
		return id, false
	}
	return id, true
}

func directProblem(c *gin.Context, err error) {
	status, code, title := 503, "direct_clusters_unavailable", "Direct connections unavailable"
	switch {
	case errors.Is(err, services.ErrDirectClusterAuthorization):
		status, code, title = 403, "permission_denied", "Current direct connection access required"
	case errors.Is(err, services.ErrDirectClusterInvalid), errors.Is(err, services.ErrDirectClusterTransportInvalid):
		status, code, title = 400, "invalid_direct_cluster_request", "Invalid direct connection request"
	case errors.Is(err, models.ErrDirectClusterNotFound):
		status, code, title = 404, "direct_cluster_not_found", "Direct connection not found"
	case errors.Is(err, models.ErrDirectClusterConflict):
		status, code, title = 409, "direct_cluster_conflict", "Direct connection changed or in use; refresh before retrying"
	case errors.Is(err, models.ErrDirectClusterLimit):
		status, code, title = 409, "direct_cluster_history_full", "Permanent direct connection history quota reached"
	}
	api.WriteProblem(c, status, code, title, "")
}
func directExpected(c *gin.Context) (int64, bool) {
	raw := c.GetHeader("If-Match")
	value := raw
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		value = value[1 : len(value)-1]
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if !extensionRevisionPattern.MatchString(raw) || err != nil || n < 0 || n > models.DirectClusterReceiptLimit {
		api.WriteProblem(c, 428, "direct_cluster_revision_required", "Current direct connection revision required in If-Match", "")
		return 0, false
	}
	return n, true
}
func directJSONValue(d *json.Decoder, fields map[string]bool) bool {
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		key, er := d.Token()
		name, ok := key.(string)
		if er != nil || !ok || seen[name] || !fields[name] {
			return false
		}
		seen[name] = true
		if name == "credentials" {
			if !directJSONValue(d, map[string]bool{"caData": true, "token": true}) {
				return false
			}
		} else {
			value, er := d.Token()
			if er != nil {
				return false
			}
			if _, ok := value.(string); !ok {
				return false
			}
		}
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}') && len(seen) == len(fields)
}
func directBody(c *gin.Context, out any, fields ...string) bool {
	if len(c.Request.URL.Query()) > 0 {
		directProblem(c, services.ErrDirectClusterInvalid)
		return false
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 96*1024)
	raw, err := io.ReadAll(c.Request.Body)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		api.WriteProblem(c, 413, "direct_cluster_request_too_large", "Direct connection request too large", "")
		return false
	}
	if err != nil || !utf8.Valid(raw) {
		directProblem(c, services.ErrDirectClusterInvalid)
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	allowed := map[string]bool{}
	for _, name := range fields {
		allowed[name] = true
	}
	valid := directJSONValue(d, allowed)
	_, tail := d.Token()
	if !valid || tail != io.EOF || json.Unmarshal(raw, out) != nil {
		directProblem(c, services.ErrDirectClusterInvalid)
		return false
	}
	return true
}
func directReadQuery(c *gin.Context) bool {
	if len(c.Request.URL.Query()) != 0 {
		directProblem(c, services.ErrDirectClusterInvalid)
		return false
	}
	return true
}
func directResult(c *gin.Context, value any, replayed bool, status int) {
	if replayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(status, value)
}
func (h *WorkspaceDirectClusterHandler) List(c *gin.Context) {
	a, ok := importScope(c)
	if !ok || !directReadQuery(c) {
		return
	}
	rows, err := h.Service.List(c.Request.Context(), a)
	if err != nil {
		directProblem(c, err)
		return
	}
	c.JSON(200, gin.H{"items": rows, "pageInfo": models.PageInfo{}})
}
func (h *WorkspaceDirectClusterHandler) Get(c *gin.Context) {
	a, ok := importScope(c)
	if !ok || !directReadQuery(c) {
		return
	}
	id, ok := directID(c, "clusterId")
	if !ok {
		return
	}
	row, err := h.Service.Get(c.Request.Context(), a, id)
	if err != nil {
		directProblem(c, err)
		return
	}
	c.JSON(200, row)
}
func (h *WorkspaceDirectClusterHandler) Resources(c *gin.Context) {
	a, ok := importScope(c)
	if !ok || !directReadQuery(c) {
		return
	}
	id, ok := directID(c, "clusterId")
	if !ok {
		return
	}
	row, err := h.Service.Resources(c.Request.Context(), a, id)
	if err != nil {
		directProblem(c, err)
		return
	}
	c.JSON(200, row)
}
func (h *WorkspaceDirectClusterHandler) Create(c *gin.Context)  { h.create(c, false) }
func (h *WorkspaceDirectClusterHandler) Migrate(c *gin.Context) { h.create(c, true) }
func (h *WorkspaceDirectClusterHandler) create(c *gin.Context, migrate bool) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	var req models.CreateDirectClusterRequest
	if !directBody(c, &req, "environmentId", "namespace", "name", "origin", "credentials") {
		return
	}
	legacy := primitive.NilObjectID
	if migrate {
		var ok bool
		legacy, ok = directID(c, "legacyId")
		if !ok {
			return
		}
		revision, ok := directExpected(c)
		if !ok {
			return
		}
		if revision != 0 {
			directProblem(c, services.ErrDirectClusterInvalid)
			return
		}
	}
	row, replay, err := h.Service.Create(c.Request.Context(), a, req, c.GetHeader("Idempotency-Key"), legacy)
	if err != nil {
		directProblem(c, err)
		return
	}
	status := 201
	if replay {
		status = 200
	}
	directResult(c, row, replay, status)
}
func (h *WorkspaceDirectClusterHandler) Update(c *gin.Context) { h.mutate(c, "update") }
func (h *WorkspaceDirectClusterHandler) Rotate(c *gin.Context) { h.mutate(c, "rotate") }
func (h *WorkspaceDirectClusterHandler) Revoke(c *gin.Context) { h.mutate(c, "revoke") }
func (h *WorkspaceDirectClusterHandler) mutate(c *gin.Context, operation string) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	id, ok := directID(c, "clusterId")
	if !ok {
		return
	}
	expected, ok := directExpected(c)
	if !ok {
		return
	}
	var req struct {
		Name        string                          `json:"name"`
		Credentials models.DirectClusterCredentials `json:"credentials"`
	}
	fields := []string{}
	if operation == "update" {
		fields = []string{"name"}
	}
	if operation == "rotate" {
		fields = []string{"credentials"}
	}
	if !directBody(c, &req, fields...) {
		return
	}
	row, replay, err := h.Service.Mutate(c.Request.Context(), a, id, operation, c.GetHeader("Idempotency-Key"), expected, req.Name, req.Credentials)
	if err != nil {
		directProblem(c, err)
		return
	}
	directResult(c, row, replay, 200)
}
func (h *WorkspaceDirectClusterHandler) LegacyClusters(c *gin.Context)  { h.legacy(c, "clusters") }
func (h *WorkspaceDirectClusterHandler) LegacyResources(c *gin.Context) { h.legacy(c, "resources") }
func (h *WorkspaceDirectClusterHandler) legacy(c *gin.Context, kind string) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	limit := 25
	for key, values := range c.Request.URL.Query() {
		if (key != "limit" && key != "cursor") || len(values) != 1 || values[0] == "" {
			directProblem(c, services.ErrDirectClusterInvalid)
			return
		}
	}
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 || strconv.Itoa(n) != raw {
			directProblem(c, services.ErrDirectClusterInvalid)
			return
		}
		limit = n
	}
	rows, page, err := h.Service.Legacy(c.Request.Context(), a, kind, limit, c.Query("cursor"))
	if err != nil {
		directProblem(c, err)
		return
	}
	c.JSON(200, gin.H{"items": rows, "pageInfo": page})
}
func (h *WorkspaceDirectClusterHandler) ArchiveLegacyCluster(c *gin.Context) {
	h.archiveLegacy(c, "clusters")
}
func (h *WorkspaceDirectClusterHandler) ArchiveLegacyResource(c *gin.Context) {
	h.archiveLegacy(c, "resources")
}
func (h *WorkspaceDirectClusterHandler) archiveLegacy(c *gin.Context, kind string) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	id, ok := directID(c, "legacyId")
	if !ok {
		return
	}
	expected, ok := directExpected(c)
	if !ok {
		return
	}
	var req struct{}
	if !directBody(c, &req) {
		return
	}
	row, replay, err := h.Service.ArchiveLegacy(c.Request.Context(), a, kind, id, c.GetHeader("Idempotency-Key"), expected)
	if err != nil {
		directProblem(c, err)
		return
	}
	directResult(c, row, replay, 200)
}

// These endpoints cannot infer tenant identity from old personal names or rows.
func RetiredDirectHandler(c *gin.Context) {
	api.WriteProblem(c, 410, "legacy_direct_surface_retired", "Use an explicit workspace direct connection or Agent Observe inventory", "")
}
