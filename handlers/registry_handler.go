package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type RegistryHandler struct {
	Service *services.WorkspaceRegistryService
}

func NewRegistryHandler() *RegistryHandler {
	return &RegistryHandler{Service: services.GetWorkspaceRegistryService()}
}
func registryProblem(c *gin.Context, status int, code, message string) {
	if c.Param("workspaceId") != "" {
		api.WriteProblem(c, status, code, message, "")
	} else {
		c.JSON(status, gin.H{"error": message})
	}
}
func registryError(c *gin.Context, err error) {
	status, message := 500, "Registry operation failed"
	switch {
	case errors.Is(err, models.ErrRegistryNotFound):
		status, message = 404, "Registry not found"
	case errors.Is(err, models.ErrRegistryConflict):
		status, message = 409, "Registry changed, is in use, or test already attempted; refresh before retrying"
	case errors.Is(err, services.ErrRegistryInvalid):
		status, message = 400, "Invalid registry configuration or origin not approved; supported providers are Docker Hub, GHCR, and custom Basic authentication"
	case errors.Is(err, services.ErrRegistryActor):
		status, message = 403, "Current unrestricted workspace owner or admin required"
	case errors.Is(err, services.ErrRegistryLegacy):
		status, message = 409, "Replace legacy registry credentials before use"
	case errors.Is(err, services.ErrRegistryEncryption):
		status, message = 503, "Registry encryption unavailable"
	case errors.Is(err, services.ErrRegistryAuthentication):
		status, message = 502, "Registry authentication failed"
	}
	registryProblem(c, status, "registry_operation_failed", message)
}
func (h *RegistryHandler) scope(c *gin.Context) (models.RegistryScope, bool) {
	c.Header("Cache-Control", "no-store")
	user, err := middleware.GetUserID(c)
	scope := models.RegistryScope{UserID: user}
	if err != nil {
		registryProblem(c, 401, "authentication_required", "Authentication required")
		return scope, false
	}
	if c.Param("workspaceId") != "" {
		auth, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
		if !ok {
			registryProblem(c, 404, "registry_not_found", "Registry not found")
			return scope, false
		}
		if !auth.Role().CanManageMembers() || auth.Restricted() {
			registryProblem(c, 403, "permission_denied", "Current unrestricted workspace owner or admin required")
			return scope, false
		}
		if _, token := c.Get("apiTokenIdentity"); token {
			registryProblem(c, 403, "session_required", "Interactive session required")
			return scope, false
		}
		scope.WorkspaceID = auth.WorkspaceID()
	}
	return scope, true
}
func registryRequest(c *gin.Context, out any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	raw, err := io.ReadAll(c.Request.Body)
	_, migration := out.(*registryMigrationRequest)
	if err != nil || !utf8.Valid(raw) || !closedRegistryRequest(raw, migration) || json.Unmarshal(raw, out) != nil {
		registryProblem(c, 400, "invalid_registry_request", "Invalid registry request")
		return false
	}
	return true
}

// The OpenAPI schema is closed, case-sensitive, and non-null. encoding/json's
// struct decoder alone accepts aliases, duplicate keys, and null string fields.
func closedRegistryRequest(raw []byte, migration bool) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return false
		}
		field, ok := key.(string)
		if !ok || seen[field] {
			return false
		}
		seen[field] = true
		switch field {
		case "name", "registryType", "registryUrl":
			value, err := decoder.Token()
			if err != nil {
				return false
			}
			if _, ok := value.(string); !ok {
				return false
			}
		case "id":
			if !migration {
				return false
			}
			value, err := decoder.Token()
			if err != nil {
				return false
			}
			if _, ok := value.(string); !ok {
				return false
			}
		case "credentials":
			start, err := decoder.Token()
			if err != nil || start != json.Delim('{') {
				return false
			}
			credentials := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return false
				}
				name, ok := key.(string)
				if !ok || (name != "username" && name != "password") || credentials[name] {
					return false
				}
				credentials[name] = true
				value, err := decoder.Token()
				if err != nil {
					return false
				}
				if _, ok := value.(string); !ok {
					return false
				}
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim('}') || !credentials["username"] || !credentials["password"] {
				return false
			}
		default:
			return false
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || !seen["name"] || !seen["registryType"] || !seen["credentials"] || migration && !seen["id"] {
		return false
	}
	_, err = decoder.Token()
	return err == io.EOF
}

type registryMigrationRequest struct {
	ID string `json:"id"`
	services.WorkspaceRegistryRequest
}

func registryID(c *gin.Context) (primitive.ObjectID, bool) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil || id.IsZero() {
		registryProblem(c, 400, "invalid_registry_id", "Invalid registry ID")
		return id, false
	}
	return id, true
}
func registryRevision(c *gin.Context) (int64, bool) {
	raw := c.GetHeader("If-Match")
	revision, err := strconv.ParseInt(strings.Trim(raw, "\""), 10, 64)
	if err != nil || revision < 0 {
		registryProblem(c, 428, "registry_revision_required", "Current registry revision required in If-Match")
		return 0, false
	}
	return revision, true
}
func (h *RegistryHandler) ListRegistries(c *gin.Context)   { h.list(c, false) }
func (h *RegistryHandler) LegacyRegistries(c *gin.Context) { h.list(c, true) }
func (h *RegistryHandler) list(c *gin.Context, legacy bool) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	if legacy {
		scope.WorkspaceID = primitive.NilObjectID
	}
	rows, err := h.Service.List(c.Request.Context(), scope)
	if err != nil {
		registryError(c, err)
		return
	}
	c.JSON(200, gin.H{"registries": rows})
}
func (h *RegistryHandler) GetRegistry(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	id, ok := registryID(c)
	if !ok {
		return
	}
	row, err := h.Service.Get(c.Request.Context(), scope, id)
	if err != nil {
		registryError(c, err)
		return
	}
	c.JSON(200, row)
}
func (h *RegistryHandler) CreateRegistry(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	var req services.WorkspaceRegistryRequest
	if !registryRequest(c, &req) {
		return
	}
	row, err := h.Service.Create(c.Request.Context(), scope, c.GetHeader("Idempotency-Key"), req)
	if err != nil {
		registryError(c, err)
		return
	}
	if row.CreateReplayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(201, gin.H{"registry": row})
}
func (h *RegistryHandler) UpdateRegistry(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	id, ok := registryID(c)
	if !ok {
		return
	}
	revision, ok := registryRevision(c)
	if !ok {
		return
	}
	var req services.WorkspaceRegistryRequest
	if !registryRequest(c, &req) {
		return
	}
	row, err := h.Service.Update(c.Request.Context(), scope, id, revision, req)
	if err != nil {
		registryError(c, err)
		return
	}
	c.JSON(200, gin.H{"registry": row})
}
func (h *RegistryHandler) DeleteRegistry(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	id, ok := registryID(c)
	if !ok {
		return
	}
	revision, ok := registryRevision(c)
	if !ok {
		return
	}
	if err := h.Service.Revoke(c.Request.Context(), scope, id, revision); err != nil {
		registryError(c, err)
		return
	}
	c.JSON(200, gin.H{"message": "Registry revoked"})
}
func (h *RegistryHandler) TestConnection(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	id, ok := registryID(c)
	if !ok {
		return
	}
	revision, ok := registryRevision(c)
	if !ok {
		return
	}
	if err := h.Service.Test(c.Request.Context(), scope, id, revision, c.GetHeader("Idempotency-Key")); err != nil {
		registryError(c, err)
		return
	}
	c.JSON(200, gin.H{"status": "connected", "message": "Credentials accepted; refresh registry revision"})
}
func (h *RegistryHandler) MigrateRegistry(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	revision, ok := registryRevision(c)
	if !ok {
		return
	}
	var req registryMigrationRequest
	if !registryRequest(c, &req) {
		return
	}
	id, err := primitive.ObjectIDFromHex(req.ID)
	if err != nil || id.IsZero() {
		registryProblem(c, 400, "invalid_registry_id", "Invalid registry ID")
		return
	}
	row, err := h.Service.Migrate(c.Request.Context(), scope, id, revision, req.WorkspaceRegistryRequest)
	if err != nil {
		registryError(c, err)
		return
	}
	c.JSON(200, gin.H{"registry": row})
}

// Legacy implicit defaults cannot authorize a workspace build. Ownership is
// checked before explaining that callers must select a stored reference.
func (h *RegistryHandler) SetDefault(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	id, ok := registryID(c)
	if !ok {
		return
	}
	if _, err := h.Service.Get(c.Request.Context(), scope, id); err != nil {
		registryError(c, err)
		return
	}
	registryProblem(c, 409, "explicit_registry_reference_required", "Builds require an explicit workspace registry reference; implicit defaults are unavailable")
}
func (h *RegistryHandler) GetRegistryForImage(c *gin.Context) {
	scope, ok := h.scope(c)
	if !ok {
		return
	}
	image := c.Query("image")
	if image == "" || len(image) > 1024 || strings.ContainsAny(image, "\r\n") {
		registryProblem(c, 400, "invalid_image", "Image reference required")
		return
	}
	rows, err := h.Service.List(c.Request.Context(), scope)
	if err != nil {
		registryError(c, err)
		return
	}
	kind := models.DetectRegistryType(image)
	// Only the caller's unassigned metadata is searched. It never returns a
	// credential or implicitly assigns a workspace-owned registry to an image.
	for _, row := range rows {
		if row.RegistryType == kind && !row.RequiresCredentialReplacement && kind != models.RegistryTypeCustom {
			c.JSON(200, gin.H{"found": true, "registry": row})
			return
		}
	}
	c.JSON(200, gin.H{"found": false, "registryType": kind})
}
