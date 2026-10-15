package handlers

import (
	"net/http"
	"strings"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/pkg/template"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RetiredWorkflowHandler closes personal workflow authority before any lookup,
// body parsing, snapshot, lease or stream. Current definitions use workspace routes.
func RetiredWorkflowHandler(c *gin.Context) {
	api.WriteProblem(c, http.StatusGone, "legacy_workflow_surface_retired", "Use current workspace workflow definitions", "")
}

func getUserIDFromContext(c *gin.Context) (primitive.ObjectID, bool) {
	userIDStr, exists := c.Get("userID")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return primitive.NilObjectID, false
	}

	userID, err := services.ParseObjectID(userIDStr.(string))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return primitive.NilObjectID, false
	}
	return userID, true
}

func sanitizeWorkflowNodes(nodes []models.WorkflowNode) []models.WorkflowNode {
	for i := range nodes {
		if nodes[i].Data == nil {
			continue
		}

		// Trim image field for deployment and statefulset nodes
		if nodes[i].Type == "deployment" || nodes[i].Type == "statefulset" {
			if image, ok := nodes[i].Data["image"].(string); ok {
				nodes[i].Data["image"] = strings.TrimSpace(image)
			}
		}

		// Trim name field for all nodes
		if name, ok := nodes[i].Data["name"].(string); ok {
			nodes[i].Data["name"] = strings.TrimSpace(name)
		}

		// Trim namespace field for all nodes
		if namespace, ok := nodes[i].Data["namespace"].(string); ok {
			nodes[i].Data["namespace"] = strings.TrimSpace(namespace)
		}
	}
	return nodes
}

func GetTemplatesHandler(c *gin.Context) {
	if _, ok := getUserIDFromContext(c); !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	templates, ok := templatesWithExtensionNodes(c, nil)
	if ok {
		c.JSON(http.StatusOK, gin.H{"templates": templates})
	}
}

func templatesWithExtensionNodes(c *gin.Context, enabledNodeTypes []services.PluginNodeTypeWithSource) ([]*template.TemplateMetadata, bool) {
	registry := template.GetGlobalRegistry()
	if registry == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Template registry not initialized"})
		return nil, false
	}
	coreTemplates := registry.GetAllTemplates()
	// Convert plugin node types to template format and combine with core templates
	allTemplates := make([]*template.TemplateMetadata, 0, len(coreTemplates)+len(enabledNodeTypes))
	allTemplates = append(allTemplates, coreTemplates...)

	for _, nodeType := range enabledNodeTypes {
		// Convert PluginNodeField to TemplateParameter
		params := make([]template.TemplateParameter, 0, len(nodeType.Fields))
		for _, field := range nodeType.Fields {
			param := template.TemplateParameter{
				Name:        field.ID,
				Label:       field.Label,
				Description: field.Placeholder,
				Type:        field.Type,
				Required:    field.Required,
			}
			if field.Default != "" {
				param.Default = field.Default
			}
			if len(field.Options) > 0 {
				param.Options = make([]template.ParameterOption, 0, len(field.Options))
				for _, opt := range field.Options {
					param.Options = append(param.Options, template.ParameterOption{
						Value: opt,
						Label: opt,
					})
				}
			}
			params = append(params, param)
		}

		// Create template metadata from plugin node type
		tmpl := &template.TemplateMetadata{
			ID:             nodeType.Name,
			Name:           nodeType.Name,
			DisplayName:    nodeType.DisplayName,
			Category:       nodeType.Category,
			Description:    nodeType.Description,
			Version:        "1.0.0",
			Tags:           []string{"plugin", nodeType.Category, nodeType.PluginName},
			UsageFrequency: "medium",
			Difficulty:     "medium",
			Parameters:     params,
			IsPlugin:       true,
			PluginID:       nodeType.PluginID,
		}
		allTemplates = append(allTemplates, tmpl)
	}

	return allTemplates, true
}

// Personal workflow compatibility entry points are retired in every deployment mode.
func CreateWorkflowHandler(c *gin.Context)       { RetiredWorkflowHandler(c) }
func GetWorkflowHandler(c *gin.Context)          { RetiredWorkflowHandler(c) }
func UpdateWorkflowHandler(c *gin.Context)       { RetiredWorkflowHandler(c) }
func SaveWorkflowHandler(c *gin.Context)         { RetiredWorkflowHandler(c) }
func ListWorkflowsHandler(c *gin.Context)        { RetiredWorkflowHandler(c) }
func DeleteWorkflowHandler(c *gin.Context)       { RetiredWorkflowHandler(c) }
func CloneWorkflowHandler(c *gin.Context)        { RetiredWorkflowHandler(c) }
func UpdateWorkflowStatusHandler(c *gin.Context) { RetiredWorkflowHandler(c) }
func GetWorkflowRunsHandler(c *gin.Context)      { RetiredWorkflowHandler(c) }
func RecentWorkflowsHandler(c *gin.Context)      { RetiredWorkflowHandler(c) }
func StreamWorkflowStatusHandler(c *gin.Context) { RetiredWorkflowHandler(c) }

// Direct execution remains unavailable; this preserves the existing retirement code.
func RunWorkflowHandler(c *gin.Context) { RetiredDirectHandler(c) }

// RunWorkflowRequest remains a source-compatible request shape, not an execution API.
type RunWorkflowRequest struct {
	TriggerData map[string]interface{} `json:"trigger_data"`
}

// No watcher can be restarted by an old graph or stream callback.
func startWatchersForWorkflow(*models.Workflow, primitive.ObjectID) {}
