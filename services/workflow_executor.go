package services

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/applier"
	"github.com/KubeOrch/core/pkg/template"
	"github.com/KubeOrch/core/pkg/validator"
	"github.com/KubeOrch/core/utils/config"
	"github.com/sirupsen/logrus"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// WorkflowExecutor handles workflow execution
type WorkflowExecutor struct {
	clusterService  *KubernetesClusterService
	registryService *RegistryService
	templateEngine  *template.Engine
	validator       *validator.ResourceValidator
	logger          *logrus.Logger
}

// NewWorkflowExecutor creates a new workflow executor
func NewWorkflowExecutor() *WorkflowExecutor {
	// Get templates directory path
	templatesDir := filepath.Join(".", "templates")

	return &WorkflowExecutor{
		clusterService:  NewKubernetesClusterService(),
		registryService: GetRegistryService(),
		templateEngine:  template.NewEngine(templatesDir),
		validator:       validator.NewResourceValidator(),
		logger:          logrus.New(),
	}
}

// ExecuteWorkflow executes a workflow with optional runtime data (e.g., secret values)
func (e *WorkflowExecutor) ExecuteWorkflow(ctx context.Context, workflowID primitive.ObjectID, userID primitive.ObjectID, runtimeData map[string]interface{}) (*models.WorkflowRun, error) {
	if err := config.RequireCommunityExecution(); err != nil {
		return nil, err
	}
	return nil, models.ErrLegacyDirectUnavailable
}

// linkNodeResourceToWorkflow links a deployed resource to its workflow in the database
func (e *WorkflowExecutor) linkNodeResourceToWorkflow(ctx context.Context, node *models.WorkflowNode, userID primitive.ObjectID, clusterName string, workflowID primitive.ObjectID, workflowName string) {
	// Personal workflow callbacks cannot read, write or publish old state.
}

// ErrWorkflowCycleDetected is returned when a workflow contains a cycle
var ErrWorkflowCycleDetected = fmt.Errorf("workflow contains a cycle - workflows must be directed acyclic graphs (DAGs)")

// handleImagePullSecret cannot revive personal/default registry lookup or
// generate/apply a Kubernetes Secret through a stale executor callback.
func (*WorkflowExecutor) handleImagePullSecret(context.Context, *applier.ManifestApplier, string, map[string]interface{}, *models.WorkflowRun) (string, error) {
	return "", ErrLegacyRegistryRetired
}

// broadcastSecretNodeUpdate broadcasts a secret node status update via SSE
func (e *WorkflowExecutor) broadcastSecretNodeUpdate(workflowID primitive.ObjectID, nodeID string, state string, message string) {
	// Personal workflow callbacks cannot read, write or publish old state.
}

// updatePVCNodeStatus updates a workflow node's _status field with PVC status
func (e *WorkflowExecutor) updatePVCNodeStatus(workflowID primitive.ObjectID, nodeID string, status *applier.PVCStatus) error {
	return ErrLegacyWorkflowRetired
}

// updateStatefulSetNodeStatus updates a workflow node's _status field with StatefulSet status
func (e *WorkflowExecutor) updateStatefulSetNodeStatus(workflowID primitive.ObjectID, nodeID string, status *applier.StatefulSetStatus) error {
	return ErrLegacyWorkflowRetired
}

// updateResourceNodeStatus updates a workflow node's _status field and broadcasts via SSE.
// This is a generic function that handles status updates for resource nodes (configmap, secret, etc.)
// Parameters:
//   - workflowID: the workflow containing the node
//   - nodeID: the node to update
//   - nodeType: type of node (e.g., "configmap", "secret")
//   - state: status state (e.g., "created", "pending", "error")
//   - message: human-readable status message
//   - extraNodeData: additional fields to set on the node's data (e.g., "_secretCreated": true)
//   - extraSSEData: additional fields to include in the SSE status payload
func (e *WorkflowExecutor) updateResourceNodeStatus(workflowID primitive.ObjectID, nodeID string, nodeType string, state string, message string, extraNodeData map[string]interface{}, extraSSEData map[string]interface{}) error {
	return ErrLegacyWorkflowRetired
}

// broadcastNodeError sends an error status update to SSE subscribers when a node fails.
// Error messages are sanitized to prevent leaking sensitive information to the frontend.
func (e *WorkflowExecutor) broadcastNodeError(workflowID primitive.ObjectID, nodeID string, nodeType string, errorMessage string) {
	// Personal workflow callbacks cannot read, write or publish old state.
}

// saveWorkflowRun saves or updates workflow run in database
func (e *WorkflowExecutor) saveWorkflowRun(run *models.WorkflowRun) error {
	return ErrLegacyWorkflowRetired
}

// updateWorkflowRunStatus updates workflow run status
func (e *WorkflowExecutor) updateWorkflowRunStatus(run *models.WorkflowRun, status models.WorkflowRunStatus, message string) {
	// Personal workflow callbacks cannot read, write or publish old state.
}

// updateWorkflowStats updates workflow execution statistics
func (e *WorkflowExecutor) updateWorkflowStats(workflowID primitive.ObjectID, success bool) {
	// Personal workflow callbacks cannot read, write or publish old state.
}

// updateDeploymentNodeStatus updates a workflow node's _status field with deployment status
func (e *WorkflowExecutor) updateDeploymentNodeStatus(workflowID primitive.ObjectID, nodeID string, status *applier.DeploymentStatus) error {
	return ErrLegacyWorkflowRetired
}

// updateNodeStatus updates a workflow node's _status field with service status
func (e *WorkflowExecutor) updateNodeStatus(workflowID primitive.ObjectID, nodeID string, status *applier.ServiceStatus) error {
	return ErrLegacyWorkflowRetired
}

// updateIngressNodeStatus updates a workflow node's _status field with ingress status
func (e *WorkflowExecutor) updateIngressNodeStatus(workflowID primitive.ObjectID, nodeID string, status *applier.IngressStatus) error {
	return ErrLegacyWorkflowRetired
}

// SyncWorkflowStatuses updates the status of all workflow nodes based on current K8s state
func (e *WorkflowExecutor) SyncWorkflowStatuses(ctx context.Context, userID primitive.ObjectID, cluster *models.Cluster) error {
	return models.ErrLegacyDirectUnavailable
}

// CleanupWorkflowResources deletes all Kubernetes resources created by a workflow
func (e *WorkflowExecutor) CleanupWorkflowResources(ctx context.Context, workflow *models.Workflow, userID primitive.ObjectID) error {
	if err := config.RequireCommunityExecution(); err != nil {
		return err
	}
	return models.ErrLegacyDirectUnavailable
}

// CleanupDeletedNodes deletes Kubernetes resources for specific nodes that were removed from a workflow
func (e *WorkflowExecutor) CleanupDeletedNodes(ctx context.Context, workflow *models.Workflow, deletedNodes []models.WorkflowNode, userID primitive.ObjectID) error {
	if err := config.RequireCommunityExecution(); err != nil {
		return err
	}
	return models.ErrLegacyDirectUnavailable
}
