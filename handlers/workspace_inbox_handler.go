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

type WorkspaceInboxHandler struct {
	Service *services.WorkspaceInboxService
}

func inboxProblem(c *gin.Context, err error) {
	if quotaProblem(c, err) {
		return
	}
	status, code, title := 503, "inbox_unavailable", "Personal workspace inbox unavailable"
	switch {
	case errors.Is(err, services.ErrWorkspaceInboxAuthorization):
		status, code, title = 403, "permission_denied", "Current personal workspace access required"
	case errors.Is(err, services.ErrWorkspaceInboxInvalid):
		status, code, title = 400, "invalid_inbox_request", "Invalid personal inbox request"
	case errors.Is(err, models.ErrWorkspaceInboxNotFound):
		status, code, title = 404, "inbox_item_not_found", "Personal inbox item not found"
	case errors.Is(err, models.ErrWorkspaceInboxConflict):
		status, code, title = 409, "inbox_conflict", "Personal inbox or snapshot changed; refresh before retrying"
	case errors.Is(err, models.ErrWorkspaceInboxLimit):
		status, code, title = 409, "inbox_history_full", "Permanent inbox history full; pause remains available"
	}
	api.WriteProblem(c, status, code, title, "")
}
func inboxExpected(c *gin.Context) (int64, bool) {
	raw := c.GetHeader("If-Match")
	value := raw
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		value = value[1 : len(value)-1]
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if !extensionRevisionPattern.MatchString(raw) || err != nil || n < 0 || n >= models.WorkspaceInboxReceiptLimit {
		api.WriteProblem(c, 428, "inbox_revision_required", "Current personal inbox revision required in If-Match", "")
		return 0, false
	}
	return n, true
}
func inboxID(c *gin.Context, key string) (primitive.ObjectID, bool) {
	raw := c.Param(key)
	id, err := primitive.ObjectIDFromHex(raw)
	if err != nil || id.IsZero() || id.Hex() != raw {
		inboxProblem(c, models.ErrWorkspaceInboxNotFound)
		return id, false
	}
	return id, true
}
func inboxBody(c *gin.Context, destination any, field string) bool {
	if len(c.Request.URL.Query()) > 0 {
		inboxProblem(c, services.ErrWorkspaceInboxInvalid)
		return false
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2048)
	raw, err := io.ReadAll(c.Request.Body)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		api.WriteProblem(c, 413, "inbox_request_too_large", "Personal inbox request too large", "")
		return false
	}
	if err != nil || !utf8.Valid(raw) {
		inboxProblem(c, services.ErrWorkspaceInboxInvalid)
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	start, err := d.Token()
	valid := err == nil && start == json.Delim('{')
	if valid && field != "" {
		name, e := d.Token()
		valid = e == nil && name == field
		if valid {
			value, e := d.Token()
			valid = e == nil
			if field == "enabled" {
				_, ok := value.(bool)
				valid = valid && ok
			} else {
				text, ok := value.(string)
				valid = valid && ok && len(text) > 0 && len(text) <= 1024
			}
		}
	}
	if valid {
		end, e := d.Token()
		valid = e == nil && end == json.Delim('}')
	}
	if valid {
		_, e := d.Token()
		valid = e == io.EOF
	}
	if !valid || json.Unmarshal(raw, destination) != nil {
		inboxProblem(c, services.ErrWorkspaceInboxInvalid)
		return false
	}
	return true
}
func inboxSelection(c *gin.Context, legacy bool) (services.WorkspaceInboxSelection, bool) {
	sel := services.WorkspaceInboxSelection{Limit: 25}
	allowed := map[string]bool{"limit": true, "cursor": true}
	if !legacy {
		allowed["environmentId"] = true
		allowed["namespace"] = true
	}
	for key, values := range c.Request.URL.Query() {
		if !allowed[key] || len(values) != 1 || values[0] == "" {
			inboxProblem(c, services.ErrWorkspaceInboxInvalid)
			return sel, false
		}
	}
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 || strconv.Itoa(n) != raw {
			inboxProblem(c, services.ErrWorkspaceInboxInvalid)
			return sel, false
		}
		sel.Limit = n
	}
	sel.Cursor = c.Query("cursor")
	if len(sel.Cursor) > 1024 {
		inboxProblem(c, services.ErrWorkspaceInboxInvalid)
		return sel, false
	}
	if raw := c.Query("environmentId"); raw != "" {
		id, err := primitive.ObjectIDFromHex(raw)
		if err != nil || id.IsZero() || id.Hex() != raw {
			inboxProblem(c, services.ErrWorkspaceInboxInvalid)
			return sel, false
		}
		sel.EnvironmentID = id
	}
	sel.Namespace = c.Query("namespace")
	return sel, true
}
func (h *WorkspaceInboxHandler) Items(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	sel, ok := inboxSelection(c, false)
	if !ok {
		return
	}
	row, err := h.Service.Snapshot(c.Request.Context(), a, sel)
	if err != nil {
		inboxProblem(c, err)
		return
	}
	c.JSON(200, row)
}
func (h *WorkspaceInboxHandler) Follows(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	if len(c.Request.URL.Query()) > 0 {
		inboxProblem(c, services.ErrWorkspaceInboxInvalid)
		return
	}
	row, err := h.Service.Follows(c.Request.Context(), a)
	if err != nil {
		inboxProblem(c, err)
		return
	}
	c.JSON(200, row)
}
func (h *WorkspaceInboxHandler) SetFollow(c *gin.Context)   { h.change(c, "follow") }
func (h *WorkspaceInboxHandler) MarkRead(c *gin.Context)    { h.change(c, "read") }
func (h *WorkspaceInboxHandler) MarkAllRead(c *gin.Context) { h.change(c, "mark_all") }
func (h *WorkspaceInboxHandler) Pause(c *gin.Context)       { h.change(c, "pause") }
func (h *WorkspaceInboxHandler) change(c *gin.Context, operation string) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	expected, ok := inboxExpected(c)
	if !ok {
		return
	}
	var result models.WorkspaceInboxMutationResponse
	var replayed bool
	var err error
	key := c.GetHeader("Idempotency-Key")
	switch operation {
	case "follow":
		id, ok := inboxID(c, "ruleId")
		if !ok {
			return
		}
		var request struct {
			Enabled bool `json:"enabled"`
		}
		if !inboxBody(c, &request, "enabled") {
			return
		}
		result, replayed, err = h.Service.SetFollow(c.Request.Context(), a, id, request.Enabled, key, expected)
	case "read":
		id, ok := inboxID(c, "eventId")
		if !ok {
			return
		}
		var empty struct{}
		if !inboxBody(c, &empty, "") {
			return
		}
		result, replayed, err = h.Service.MarkRead(c.Request.Context(), a, id, key, expected)
	case "mark_all":
		var request struct {
			Snapshot string `json:"snapshot"`
		}
		if !inboxBody(c, &request, "snapshot") {
			return
		}
		result, replayed, err = h.Service.MarkAllRead(c.Request.Context(), a, request.Snapshot, key, expected)
	case "pause":
		var empty struct{}
		if !inboxBody(c, &empty, "") {
			return
		}
		result, replayed, err = h.Service.Pause(c.Request.Context(), a, key, expected)
	}
	if err != nil {
		inboxProblem(c, err)
		return
	}
	if replayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(200, result)
}
func (h *WorkspaceInboxHandler) Legacy(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	sel, ok := inboxSelection(c, true)
	if !ok {
		return
	}
	rows, page, err := h.Service.Legacy(c.Request.Context(), a, sel.Limit, sel.Cursor)
	if err != nil {
		inboxProblem(c, err)
		return
	}
	c.JSON(200, gin.H{"workspaceId": a.WorkspaceID(), "recipientId": a.UserID(), "items": rows, "pageInfo": page})
}
func (h *WorkspaceInboxHandler) ArchiveLegacy(c *gin.Context) {
	a, ok := importScope(c)
	if !ok {
		return
	}
	id, ok := inboxID(c, "legacyId")
	if !ok {
		return
	}
	expected, ok := inboxExpected(c)
	if !ok {
		return
	}
	var empty struct{}
	if !inboxBody(c, &empty, "") {
		return
	}
	row, replayed, err := h.Service.ArchiveLegacy(c.Request.Context(), a, id, c.GetHeader("Idempotency-Key"), expected)
	if err != nil {
		inboxProblem(c, err)
		return
	}
	if replayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(200, gin.H{"workspaceId": a.WorkspaceID(), "recipientId": a.UserID(), "legacy": row})
}
