package handlers

import (
	"github.com/gin-gonic/gin"
)

// GetNodeDiagnosticsHandler returns diagnostics for a workflow node
// GET /v1/api/workflows/:id/nodes/:nodeId/diagnostics
func GetNodeDiagnosticsHandler(c *gin.Context) {
	RetiredDirectHandler(c)
}

// GetFixTemplateHandler returns a fix template for a specific fix type
// GET /v1/api/workflows/:id/nodes/:nodeId/fix-template/:fixType
func GetFixTemplateHandler(c *gin.Context) {
	RetiredDirectHandler(c)
}

// ApplyNodeFixRequest represents a fix application request
type ApplyNodeFixRequest struct {
	FixType string `json:"fixType" binding:"required"`
	YAML    string `json:"yaml" binding:"required"`
	Mode    string `json:"mode"` // "auto" or "manual"
}

// ApplyNodeFixHandler applies a fix to resolve node issues
// POST /v1/api/workflows/:id/nodes/:nodeId/fix
func ApplyNodeFixHandler(c *gin.Context) {
	RetiredDirectHandler(c)
}

// Helper functions
