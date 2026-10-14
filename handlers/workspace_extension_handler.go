package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"unicode/utf8"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type WorkspaceExtensionHandler struct {
	Service *services.WorkspaceExtensionService
}

func extensionScope(c *gin.Context) (services.ExtensionScope, bool) {
	c.Header("Cache-Control", "no-store")
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok {
		api.WriteProblem(c, 404, "resource_not_found", "Resource not found", "")
		return services.ExtensionScope{}, false
	}
	if a.Restricted() {
		api.WriteProblem(c, 403, "resource_scope_restricted", "Resource scope restricted", "")
		return services.ExtensionScope{}, false
	}
	if _, token := c.Get("apiTokenIdentity"); token {
		api.WriteProblem(c, 403, "session_required", "Session required", "")
		return services.ExtensionScope{}, false
	}
	return services.ExtensionScope{WorkspaceID: a.WorkspaceID(), UserID: a.UserID()}, true
}
func extensionError(c *gin.Context, err error) {
	status, code, title := 503, "extensions_unavailable", "Extension preferences unavailable"
	switch {
	case errors.Is(err, services.ErrExtensionForbidden):
		status, code, title = 403, "permission_denied", "Current unrestricted workspace membership required"
	case errors.Is(err, models.ErrExtensionNotFound):
		status, code, title = 404, "extension_not_found", "Extension not found"
	case errors.Is(err, models.ErrExtensionConflict):
		status, code, title = 409, "extension_conflict", "Extension changed or operation key already used; refresh before retrying"
	case errors.Is(err, services.ErrExtensionHistoryFull):
		status, code, title = 409, "extension_history_full", "Extension operation history is full; existing operations remain replayable"
	case errors.Is(err, services.ErrExtensionInvalid):
		status, code, title = 400, "invalid_extension_request", "Invalid extension request"
	}
	api.WriteProblem(c, status, code, title, "")
}
func extensionBody(c *gin.Context, destination any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	raw, err := io.ReadAll(c.Request.Body)
	migration := c.Param("pluginId") == ""
	if err != nil || !utf8.Valid(raw) || !closedExtensionRequest(raw, migration) || json.Unmarshal(raw, destination) != nil {
		extensionError(c, services.ErrExtensionInvalid)
		return false
	}
	return true
}
func closedExtensionRequest(raw []byte, migration bool) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return false
		}
		name, ok := key.(string)
		if !ok || seen[name] {
			return false
		}
		seen[name] = true
		value, err := d.Token()
		if err != nil {
			return false
		}
		if migration {
			if name != "legacyId" && name != "pluginId" {
				return false
			}
			if _, ok := value.(string); !ok {
				return false
			}
		} else {
			if name != "enabled" {
				return false
			}
			if _, ok := value.(bool); !ok {
				return false
			}
		}
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return false
	}
	if migration && (!seen["legacyId"] || !seen["pluginId"]) || !migration && !seen["enabled"] {
		return false
	}
	_, err = d.Token()
	return err == io.EOF
}

var extensionRevisionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)$|^"(0|[1-9][0-9]*)"$`)

func extensionExpected(c *gin.Context) (int64, bool) {
	raw := c.GetHeader("If-Match")
	revision, err := strconv.ParseInt(raw, 10, 64)
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		revision, err = strconv.ParseInt(raw[1:len(raw)-1], 10, 64)
	}
	if !extensionRevisionPattern.MatchString(raw) || err != nil || revision < 0 || revision > 1<<53-2 {
		api.WriteProblem(c, 428, "extension_revision_required", "Current extension revision required in If-Match", "")
		return 0, false
	}
	return revision, true
}
func (h *WorkspaceExtensionHandler) List(c *gin.Context) {
	scope, ok := extensionScope(c)
	if !ok {
		return
	}
	rows, err := h.Service.List(c.Request.Context(), scope)
	if err != nil {
		extensionError(c, err)
		return
	}
	c.JSON(200, gin.H{"workspaceId": scope.WorkspaceID.Hex(), "extensions": rows})
}
func (h *WorkspaceExtensionHandler) Legacy(c *gin.Context) {
	scope, ok := extensionScope(c)
	if !ok {
		return
	}
	rows, err := h.Service.Legacy(c.Request.Context(), scope)
	if err != nil {
		extensionError(c, err)
		return
	}
	c.JSON(200, gin.H{"workspaceId": scope.WorkspaceID.Hex(), "extensions": rows})
}
func extensionResult(c *gin.Context, scope services.ExtensionScope, result services.ExtensionMutation) {
	if result.Replayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(200, gin.H{"workspaceId": scope.WorkspaceID.Hex(), "extension": result.Extension})
}
func (h *WorkspaceExtensionHandler) Set(c *gin.Context) {
	scope, ok := extensionScope(c)
	if !ok {
		return
	}
	expected, ok := extensionExpected(c)
	if !ok {
		return
	}
	var request struct {
		Enabled *bool `json:"enabled"`
	}
	if !extensionBody(c, &request) {
		return
	}
	if request.Enabled == nil {
		extensionError(c, services.ErrExtensionInvalid)
		return
	}
	result, err := h.Service.Set(c.Request.Context(), scope, c.Param("pluginId"), c.GetHeader("Idempotency-Key"), expected, *request.Enabled)
	if err != nil {
		extensionError(c, err)
		return
	}
	extensionResult(c, scope, result)
}
func (h *WorkspaceExtensionHandler) Migrate(c *gin.Context) {
	scope, ok := extensionScope(c)
	if !ok {
		return
	}
	expected, ok := extensionExpected(c)
	if !ok {
		return
	}
	var request struct {
		LegacyID string `json:"legacyId"`
		PluginID string `json:"pluginId"`
	}
	if !extensionBody(c, &request) {
		return
	}
	id, err := primitive.ObjectIDFromHex(request.LegacyID)
	if err != nil || id.IsZero() {
		extensionError(c, services.ErrExtensionInvalid)
		return
	}
	result, err := h.Service.Migrate(c.Request.Context(), scope, request.PluginID, c.GetHeader("Idempotency-Key"), id, expected)
	if err != nil {
		extensionError(c, err)
		return
	}
	extensionResult(c, scope, result)
}
func (h *WorkspaceExtensionHandler) Templates(c *gin.Context) {
	scope, ok := extensionScope(c)
	if !ok {
		return
	}
	rows, err := h.Service.List(c.Request.Context(), scope)
	if err != nil {
		extensionError(c, err)
		return
	}
	nodes := []services.PluginNodeTypeWithSource{}
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		for _, node := range row.NodeTypes {
			nodes = append(nodes, services.PluginNodeTypeWithSource{PluginNodeType: node, PluginID: row.ID, PluginName: row.Name})
		}
	}
	templates, ok := templatesWithExtensionNodes(c, nodes)
	if !ok {
		return
	}
	c.JSON(200, gin.H{"workspaceId": scope.WorkspaceID.Hex(), "templates": templates})
}
