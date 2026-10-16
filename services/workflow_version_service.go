package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"reflect"
)

// CreateVersionInput contains the input parameters for creating a version
type CreateVersionInput struct {
	WorkflowID  primitive.ObjectID
	Nodes       []models.WorkflowNode
	Edges       []models.WorkflowEdge
	Description string
	UserID      primitive.ObjectID
	IsAutomatic bool
	Name        string
	Tag         string
	RunID       *primitive.ObjectID
	RunStatus   string
}

// VersionsResponse represents paginated version list response
type VersionsResponse struct {
	Versions []models.WorkflowVersionDoc `json:"versions"`
	Total    int64                       `json:"total"`
	Page     int                         `json:"page"`
	Limit    int                         `json:"limit"`
}

// UpdateVersionMetadataInput contains input for updating version metadata
type UpdateVersionMetadataInput struct {
	Name        *string
	Tag         *string
	Description *string
}

func CompareVersionDocuments(version1, version2 *models.WorkflowVersionDoc) *models.VersionDiff {
	v1, v2 := version1.Version, version2.Version
	diff := &models.VersionDiff{
		FromVersion:   v1,
		ToVersion:     v2,
		AddedNodes:    []models.NodeDiff{},
		RemovedNodes:  []models.NodeDiff{},
		ModifiedNodes: []models.NodeDiff{},
		AddedEdges:    []models.EdgeDiff{},
		RemovedEdges:  []models.EdgeDiff{},
	}

	// Build node maps for comparison
	v1Nodes := make(map[string]models.WorkflowNode)
	v2Nodes := make(map[string]models.WorkflowNode)

	for _, node := range version1.Nodes {
		v1Nodes[node.ID] = node
	}
	for _, node := range version2.Nodes {
		v2Nodes[node.ID] = node
	}

	// Find added and modified nodes
	for id, node := range v2Nodes {
		if oldNode, exists := v1Nodes[id]; exists {
			// Check if modified
			if !nodesEqual(oldNode, node) {
				diff.ModifiedNodes = append(diff.ModifiedNodes, models.NodeDiff{
					NodeID:  id,
					Type:    node.Type,
					OldData: oldNode.Data,
					NewData: node.Data,
				})
			}
		} else {
			// Added
			diff.AddedNodes = append(diff.AddedNodes, models.NodeDiff{
				NodeID:  id,
				Type:    node.Type,
				NewData: node.Data,
			})
		}
	}

	// Find removed nodes
	for id, node := range v1Nodes {
		if _, exists := v2Nodes[id]; !exists {
			diff.RemovedNodes = append(diff.RemovedNodes, models.NodeDiff{
				NodeID:  id,
				Type:    node.Type,
				OldData: node.Data,
			})
		}
	}

	// Build edge maps for comparison
	v1Edges := make(map[string]models.WorkflowEdge)
	v2Edges := make(map[string]models.WorkflowEdge)

	for _, edge := range version1.Edges {
		v1Edges[edge.ID] = edge
	}
	for _, edge := range version2.Edges {
		v2Edges[edge.ID] = edge
	}

	// Find added edges
	for id, edge := range v2Edges {
		if _, exists := v1Edges[id]; !exists {
			diff.AddedEdges = append(diff.AddedEdges, models.EdgeDiff{
				EdgeID: id,
				Source: edge.Source,
				Target: edge.Target,
			})
		}
	}

	// Find removed edges
	for id, edge := range v1Edges {
		if _, exists := v2Edges[id]; !exists {
			diff.RemovedEdges = append(diff.RemovedEdges, models.EdgeDiff{
				EdgeID: id,
				Source: edge.Source,
				Target: edge.Target,
			})
		}
	}

	return diff
}

func nodesEqual(n1, n2 models.WorkflowNode) bool {
	if n1.ID != n2.ID || n1.Type != n2.Type {
		return false
	}
	if n1.Position.X != n2.Position.X || n1.Position.Y != n2.Position.Y {
		return false
	}
	// Use deep equality for comparing the data maps to correctly detect changes
	return reflect.DeepEqual(n1.Data, n2.Data)
}

// ID-based personal version persistence is retired; comparison above is pure.
func CreateVersion(input CreateVersionInput) (*models.WorkflowVersionDoc, error) {
	return nil, ErrLegacyWorkflowRetired
}

func getNextVersionNumber(ctx context.Context, workflowID primitive.ObjectID) (int, error) {
	return 0, ErrLegacyWorkflowRetired
}

func GetVersions(workflowID primitive.ObjectID, page, limit int) (*VersionsResponse, error) {
	return nil, ErrLegacyWorkflowRetired
}

func GetVersionByNumber(workflowID primitive.ObjectID, versionNum int) (*models.WorkflowVersionDoc, error) {
	return nil, ErrLegacyWorkflowRetired
}

func UpdateVersionMetadata(workflowID primitive.ObjectID, versionNum int, input UpdateVersionMetadataInput) (*models.WorkflowVersionDoc, error) {
	return nil, ErrLegacyWorkflowRetired
}

func RestoreVersion(workflowID primitive.ObjectID, versionNum int, userID primitive.ObjectID) (*models.WorkflowVersionDoc, error) {
	return nil, ErrLegacyWorkflowRetired
}

func CompareVersions(workflowID primitive.ObjectID, v1, v2 int) (*models.VersionDiff, error) {
	return nil, ErrLegacyWorkflowRetired
}

func GetLatestVersion(workflowID primitive.ObjectID) (*models.WorkflowVersionDoc, error) {
	return nil, ErrLegacyWorkflowRetired
}

func MigrateEmbeddedVersions(workflowID primitive.ObjectID) error {
	return ErrLegacyWorkflowRetired
}

func UpdateVersionRunStatus(versionID primitive.ObjectID, runID primitive.ObjectID, status string) error {
	return ErrLegacyWorkflowRetired
}
