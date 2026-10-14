package handlers

import (
	"context"
	"github.com/KubeOrch/core/models"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const maxErrorDetailsLength = 200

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

func getKubernetesClient(ctx context.Context, clusterID string, userID primitive.ObjectID) (*k8s.Clientset, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func getKubernetesConfig(ctx context.Context, clusterID string, userID primitive.ObjectID) (*rest.Config, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func restartMetalLBController(ctx context.Context, config *rest.Config) error {
	return models.ErrLegacyDirectUnavailable
}

func getNodeDataString(data map[string]interface{}, key string) string {
	if data == nil {
		return ""
	}
	if val, ok := data[key].(string); ok {
		return val
	}
	return ""
}

func getNodeDataInt(data map[string]interface{}, key string) int {
	if data == nil {
		return 0
	}
	if val, ok := data[key].(float64); ok {
		return int(val)
	}
	if val, ok := data[key].(int); ok {
		return val
	}
	return 0
}
