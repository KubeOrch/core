package handlers

import (
	"net/http"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
)

type PluginHandler struct {
	service *services.PluginService
	logger  *logrus.Logger
}

func NewPluginHandler() *PluginHandler {
	return &PluginHandler{
		service: services.GetPluginService(),
		logger:  logrus.New(),
	}
}

// Personal extension preferences have been retired in every deployment mode.
func (h *PluginHandler) retired(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusGone, gin.H{"error": "workspace_required", "message": "Use workspace extension preferences; enabling editor nodes does not install operators."})
}

// ListPlugins preserves the declared static catalogue contract without personal
// preference fields, database joins, or workspace-dependent status.
func (h *PluginHandler) ListPlugins(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"plugins": models.BuiltInPlugins})
}
func (h *PluginHandler) GetPlugin(c *gin.Context)         { h.retired(c) }
func (h *PluginHandler) GetEnabledPlugins(c *gin.Context) { h.retired(c) }
func (h *PluginHandler) EnablePlugin(c *gin.Context)      { h.retired(c) }
func (h *PluginHandler) DisablePlugin(c *gin.Context)     { h.retired(c) }

// GetCategories returns all available plugin categories
// GET /plugins/categories
func (h *PluginHandler) GetCategories(c *gin.Context) {
	ctx := c.Request.Context()
	categories, err := h.service.GetPluginCategories(ctx)
	if err != nil {
		h.logger.WithError(err).Error("Failed to get plugin categories")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to get categories"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"categories": categories,
	})
}
