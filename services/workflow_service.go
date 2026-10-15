package services

import (
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// ErrLegacyWorkflowRetired prevents old personal helpers from reading or
// mutating graph, history, run or migration state without current authority.
var ErrLegacyWorkflowRetired = errors.New("personal workflow access is retired; use current workspace workflow definitions")

func CreateWorkflow(workflow *models.Workflow) error {
	return ErrLegacyWorkflowRetired
}

func GetWorkflowByID(id primitive.ObjectID) (*models.Workflow, error) {
	return nil, ErrLegacyWorkflowRetired
}

func UpdateWorkflow(id primitive.ObjectID, updates bson.M) (*models.Workflow, error) {
	return nil, ErrLegacyWorkflowRetired
}

func SaveWorkflowVersion(id primitive.ObjectID, nodes []models.WorkflowNode, edges []models.WorkflowEdge, description string, userID primitive.ObjectID) (*models.WorkflowVersionDoc, error) {
	return nil, ErrLegacyWorkflowRetired
}

func ListWorkflows(ownerID primitive.ObjectID) ([]models.Workflow, error) {
	return nil, ErrLegacyWorkflowRetired
}

func DeleteWorkflow(id primitive.ObjectID) error {
	return ErrLegacyWorkflowRetired
}

func CloneWorkflow(id primitive.ObjectID, newName string, ownerID primitive.ObjectID) (*models.Workflow, error) {
	return nil, ErrLegacyWorkflowRetired
}

func UpdateWorkflowStatus(id primitive.ObjectID, status models.WorkflowStatus) error {
	return ErrLegacyWorkflowRetired
}

func RecordWorkflowRun(run *models.WorkflowRun) error {
	return ErrLegacyWorkflowRetired
}

func GetWorkflowRuns(workflowID primitive.ObjectID, limit int) ([]models.WorkflowRun, error) {
	return nil, ErrLegacyWorkflowRetired
}

func GetRecentWorkflows(ownerID primitive.ObjectID, limit int) ([]models.Workflow, error) {
	return nil, ErrLegacyWorkflowRetired
}

func GetWorkflowsByUserAndCluster(ownerID primitive.ObjectID, clusterID string) ([]models.Workflow, error) {
	return nil, ErrLegacyWorkflowRetired
}

func UpdateWorkflowDeploymentImage(workflowID primitive.ObjectID, imageRef string) error {
	return ErrLegacyWorkflowRetired
}
