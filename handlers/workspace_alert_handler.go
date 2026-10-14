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
	"io"
	"net/http"
	"strconv"
	"unicode/utf8"
)

type WorkspaceAlertHandler struct {
	Service *services.WorkspaceAlertService
}

func alertScope(c *gin.Context) (middleware.WorkspaceAuthorization, bool) { return importScope(c) }
func alertProblem(c *gin.Context, err error) {
	status, code, title := 503, "alerts_unavailable", "Workspace alerts unavailable"
	switch {
	case errors.Is(err, services.ErrWorkspaceAlertAuthorization):
		status, code, title = 403, "permission_denied", "Current workspace access required"
	case errors.Is(err, services.ErrWorkspaceAlertInvalid):
		status, code, title = 400, "invalid_alert_request", "Invalid alert request"
	case errors.Is(err, models.ErrWorkspaceAlertNotFound):
		status, code, title = 404, "alert_not_found", "Alert not found"
	case errors.Is(err, models.ErrWorkspaceAlertConflict):
		status, code, title = 409, "alert_conflict", "Alert changed or operation key already used; refresh before retrying"
	case errors.Is(err, models.ErrWorkspaceAlertLimit):
		status, code, title = 409, "alert_history_full", "Alert rule or permanent history quota reached"
	}
	api.WriteProblem(c, status, code, title, "")
}
func alertID(c *gin.Context, key string) (primitive.ObjectID, bool) {
	raw := c.Param(key)
	id, err := primitive.ObjectIDFromHex(raw)
	if err != nil || id.IsZero() || id.Hex() != raw {
		alertProblem(c, models.ErrWorkspaceAlertNotFound)
		return id, false
	}
	return id, true
}
func alertExpected(c *gin.Context) (int64, bool) {
	raw := c.GetHeader("If-Match")
	text := raw
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		text = text[1 : len(text)-1]
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if !extensionRevisionPattern.MatchString(raw) || err != nil || n < 0 || n > 1<<53-2 {
		api.WriteProblem(c, 428, "alert_revision_required", "Current alert revision required in If-Match", "")
		return 0, false
	}
	return n, true
}
func closedAlertChannels(d *json.Decoder) bool {
	start, err := d.Token()
	if err != nil || start != json.Delim('[') {
		return false
	}
	count := 0
	for d.More() {
		count++
		if count > 2 {
			return false
		}
		open, e := d.Token()
		if e != nil || open != json.Delim('{') {
			return false
		}
		seen := map[string]bool{}
		for d.More() {
			key, e := d.Token()
			if e != nil {
				return false
			}
			name, ok := key.(string)
			if !ok || seen[name] || (name != "id" && name != "revision") {
				return false
			}
			seen[name] = true
			value, e := d.Token()
			if e != nil {
				return false
			}
			if name == "id" {
				text, ok := value.(string)
				if !ok {
					return false
				}
				id, e := primitive.ObjectIDFromHex(text)
				if e != nil || id.IsZero() || id.Hex() != text {
					return false
				}
			} else {
				num, ok := value.(json.Number)
				if !ok {
					return false
				}
				n, e := num.Int64()
				if e != nil || n < 1 || n > 1<<53-1 {
					return false
				}
			}
		}
		end, e := d.Token()
		if e != nil || end != json.Delim('}') || !seen["id"] || !seen["revision"] {
			return false
		}
	}
	end, err := d.Token()
	return err == nil && end == json.Delim(']')
}
func closedAlertBody(raw []byte, fields []string) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	allowed := map[string]bool{}
	for _, f := range fields {
		allowed[f] = true
	}
	seen := map[string]bool{}
	for d.More() {
		key, e := d.Token()
		if e != nil {
			return false
		}
		name, ok := key.(string)
		if !ok || !allowed[name] || seen[name] {
			return false
		}
		seen[name] = true
		if name == "channels" {
			if !closedAlertChannels(d) {
				return false
			}
			continue
		}
		value, e := d.Token()
		if e != nil {
			return false
		}
		if name == "enabled" {
			if _, ok := value.(bool); !ok {
				return false
			}
		} else {
			if _, ok := value.(string); !ok {
				return false
			}
		}
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return false
	}
	for _, field := range fields {
		if field != "description" && field != "channels" && !seen[field] {
			return false
		}
	}
	_, err = d.Token()
	return err == io.EOF
}
func alertBody(c *gin.Context, destination any, fields []string) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	raw, err := io.ReadAll(c.Request.Body)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		api.WriteProblem(c, 413, "alert_request_too_large", "Alert request too large", "")
		return false
	}
	if err != nil || !utf8.Valid(raw) || !closedAlertBody(raw, fields) || json.Unmarshal(raw, destination) != nil {
		alertProblem(c, services.ErrWorkspaceAlertInvalid)
		return false
	}
	return true
}

var alertCreateFields = []string{"environmentId", "registrationId", "namespace", "condition", "name", "description", "severity", "enabled", "channels"}
var alertUpdateFields = []string{"name", "description", "severity", "enabled", "channels"}

func alertResult(c *gin.Context, w primitive.ObjectID, status int, row models.WorkspaceAlertRule, replayed bool) {
	if replayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(status, gin.H{"workspaceId": w.Hex(), "rule": row})
}
func alertEventResult(c *gin.Context, w primitive.ObjectID, row models.WorkspaceAlertEvent, replayed bool) {
	if replayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(200, gin.H{"workspaceId": w.Hex(), "event": row})
}
func (h *WorkspaceAlertHandler) Create(c *gin.Context) {
	a, ok := alertScope(c)
	if !ok {
		return
	}
	var req models.CreateWorkspaceAlertRequest
	if !alertBody(c, &req, alertCreateFields) {
		return
	}
	row, replayed, err := h.Service.Create(c.Request.Context(), a, req, c.GetHeader("Idempotency-Key"))
	if err != nil {
		alertProblem(c, err)
		return
	}
	status := 201
	if replayed {
		status = 200
	}
	alertResult(c, a.WorkspaceID(), status, row, replayed)
}
func (h *WorkspaceAlertHandler) Migrate(c *gin.Context) {
	a, ok := alertScope(c)
	if !ok {
		return
	}
	revision, ok := alertExpected(c)
	if !ok {
		return
	}
	var req models.MigrateWorkspaceAlertRequest
	fields := append(append([]string{}, alertCreateFields...), "legacyId")
	if !alertBody(c, &req, fields) {
		return
	}
	row, replayed, err := h.Service.Migrate(c.Request.Context(), a, req, c.GetHeader("Idempotency-Key"), revision)
	if err != nil {
		alertProblem(c, err)
		return
	}
	alertResult(c, a.WorkspaceID(), 200, row, replayed)
}
func (h *WorkspaceAlertHandler) Get(c *gin.Context) {
	a, ok := alertScope(c)
	if !ok {
		return
	}
	id, ok := alertID(c, "ruleId")
	if !ok {
		return
	}
	row, err := h.Service.Get(c.Request.Context(), a, id)
	if err != nil {
		alertProblem(c, err)
		return
	}
	alertResult(c, a.WorkspaceID(), 200, row, false)
}
func (h *WorkspaceAlertHandler) Update(c *gin.Context)  { h.update(c, false) }
func (h *WorkspaceAlertHandler) Archive(c *gin.Context) { h.update(c, true) }
func alertEmptyBody(c *gin.Context) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 256)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil || (len(bytes.TrimSpace(raw)) > 0 && !closedAlertBody(raw, nil)) {
		alertProblem(c, services.ErrWorkspaceAlertInvalid)
		return false
	}
	return true
}
func (h *WorkspaceAlertHandler) update(c *gin.Context, archive bool) {
	a, ok := alertScope(c)
	if !ok {
		return
	}
	id, ok := alertID(c, "ruleId")
	if !ok {
		return
	}
	revision, ok := alertExpected(c)
	if !ok {
		return
	}
	var req models.UpdateWorkspaceAlertRequest
	if archive {
		if !alertEmptyBody(c) {
			return
		}
	} else if !alertBody(c, &req, alertUpdateFields) {
		return
	}
	row, replayed, err := h.Service.Update(c.Request.Context(), a, id, req, c.GetHeader("Idempotency-Key"), revision, archive)
	if err != nil {
		alertProblem(c, err)
		return
	}
	alertResult(c, a.WorkspaceID(), 200, row, replayed)
}
func alertSelection(c *gin.Context, events, legacy bool) (services.WorkspaceAlertSelection, bool) {
	sel := services.WorkspaceAlertSelection{Limit: 20, Legacy: legacy}
	for key, values := range c.Request.URL.Query() {
		if len(values) != 1 || values[0] == "" {
			alertProblem(c, services.ErrWorkspaceAlertInvalid)
			return sel, false
		}
		raw := values[0]
		switch key {
		case "limit":
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > 100 || strconv.Itoa(n) != raw {
				alertProblem(c, services.ErrWorkspaceAlertInvalid)
				return sel, false
			}
			sel.Limit = n
		case "cursor":
			if len(raw) > 192 {
				alertProblem(c, services.ErrWorkspaceAlertInvalid)
				return sel, false
			}
			sel.Cursor = raw
		case "environmentId", "ruleId":
			if legacy || key == "ruleId" && !events {
				alertProblem(c, services.ErrWorkspaceAlertInvalid)
				return sel, false
			}
			id, err := primitive.ObjectIDFromHex(raw)
			if err != nil || id.IsZero() || id.Hex() != raw {
				alertProblem(c, services.ErrWorkspaceAlertInvalid)
				return sel, false
			}
			if key == "environmentId" {
				sel.EnvironmentID = id
			} else {
				sel.RuleID = id
			}
		case "namespace":
			if legacy {
				alertProblem(c, services.ErrWorkspaceAlertInvalid)
				return sel, false
			}
			sel.Namespace = raw
		default:
			alertProblem(c, services.ErrWorkspaceAlertInvalid)
			return sel, false
		}
	}
	return sel, true
}
func (h *WorkspaceAlertHandler) List(c *gin.Context) {
	a, ok := alertScope(c)
	if !ok {
		return
	}
	sel, ok := alertSelection(c, false, false)
	if !ok {
		return
	}
	rows, page, err := h.Service.List(c.Request.Context(), a, sel)
	if err != nil {
		alertProblem(c, err)
		return
	}
	c.JSON(200, gin.H{"workspaceId": a.WorkspaceID().Hex(), "items": rows, "pageInfo": page})
}
func (h *WorkspaceAlertHandler) Legacy(c *gin.Context) {
	a, ok := alertScope(c)
	if !ok {
		return
	}
	sel, ok := alertSelection(c, false, true)
	if !ok {
		return
	}
	rows, page, err := h.Service.Legacy(c.Request.Context(), a, sel)
	if err != nil {
		alertProblem(c, err)
		return
	}
	c.JSON(200, gin.H{"workspaceId": a.WorkspaceID().Hex(), "items": rows, "pageInfo": page})
}
func (h *WorkspaceAlertHandler) Events(c *gin.Context) {
	a, ok := alertScope(c)
	if !ok {
		return
	}
	sel, ok := alertSelection(c, true, false)
	if !ok {
		return
	}
	rows, page, err := h.Service.ListEvents(c.Request.Context(), a, sel)
	if err != nil {
		alertProblem(c, err)
		return
	}
	c.JSON(200, gin.H{"workspaceId": a.WorkspaceID().Hex(), "items": rows, "pageInfo": page})
}
func (h *WorkspaceAlertHandler) Event(c *gin.Context) {
	a, ok := alertScope(c)
	if !ok {
		return
	}
	id, ok := alertID(c, "eventId")
	if !ok {
		return
	}
	row, err := h.Service.GetEvent(c.Request.Context(), a, id)
	if err != nil {
		alertProblem(c, err)
		return
	}
	alertEventResult(c, a.WorkspaceID(), row, false)
}
func (h *WorkspaceAlertHandler) Acknowledge(c *gin.Context) { h.eventStatus(c, false) }
func (h *WorkspaceAlertHandler) Resolve(c *gin.Context)     { h.eventStatus(c, true) }
func (h *WorkspaceAlertHandler) eventStatus(c *gin.Context, resolve bool) {
	a, ok := alertScope(c)
	if !ok {
		return
	}
	id, ok := alertID(c, "eventId")
	if !ok {
		return
	}
	revision, ok := alertExpected(c)
	if !ok {
		return
	}
	if !alertEmptyBody(c) {
		return
	}
	row, replayed, err := h.Service.EventStatus(c.Request.Context(), a, id, c.GetHeader("Idempotency-Key"), revision, resolve)
	if err != nil {
		alertProblem(c, err)
		return
	}
	alertEventResult(c, a.WorkspaceID(), row, replayed)
}
