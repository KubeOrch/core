package handlers

import (
	"net/http"

	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
)

// RegistryHandler retains the old Go entry points without retaining personal or
// historical workspace credential authority. Current operations use a separate
// versioned workspace handler and explicit credential references.
type RegistryHandler struct {
	Service *services.WorkspaceRegistryService
}

// Construction must not initialize a store, singleton, indexes or background job.
func NewRegistryHandler() *RegistryHandler { return &RegistryHandler{} }

// RetiredCredentialHandler is mounted before workspace membership lookup, audit
// and request decoding on every historical registry/channel operation.
func RetiredCredentialHandler(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	api.AbortProblem(c, http.StatusGone, "legacy_credential_surface_retired", "Use current workspace credential management", "")
}

func (*RegistryHandler) ListRegistries(c *gin.Context)      { RetiredCredentialHandler(c) }
func (*RegistryHandler) LegacyRegistries(c *gin.Context)    { RetiredCredentialHandler(c) }
func (*RegistryHandler) GetRegistry(c *gin.Context)         { RetiredCredentialHandler(c) }
func (*RegistryHandler) CreateRegistry(c *gin.Context)      { RetiredCredentialHandler(c) }
func (*RegistryHandler) UpdateRegistry(c *gin.Context)      { RetiredCredentialHandler(c) }
func (*RegistryHandler) DeleteRegistry(c *gin.Context)      { RetiredCredentialHandler(c) }
func (*RegistryHandler) TestConnection(c *gin.Context)      { RetiredCredentialHandler(c) }
func (*RegistryHandler) MigrateRegistry(c *gin.Context)     { RetiredCredentialHandler(c) }
func (*RegistryHandler) SetDefault(c *gin.Context)          { RetiredCredentialHandler(c) }
func (*RegistryHandler) GetRegistryForImage(c *gin.Context) { RetiredCredentialHandler(c) }
