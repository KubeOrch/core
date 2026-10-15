package models

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

const WorkspaceWorkflowLifetimeLimit = 128
const WorkspaceWorkflowReceiptLimit = 512
const WorkspaceWorkflowVersionLimit = 100

// This schema contains saved intent only. It never embeds a legacy Workflow,
// execution result, credential, live status or implicit cluster selection.
type WorkspaceWorkflowDocument struct {
	ID             primitive.ObjectID          `bson:"_id" json:"-"`
	WorkspaceID    primitive.ObjectID          `bson:"workspace_id" json:"-"`
	EnvironmentID  primitive.ObjectID          `bson:"environment_id" json:"-"`
	Namespace      string                      `bson:"namespace" json:"-"`
	SchemaVersion  int                         `bson:"schema_version" json:"-"`
	OwnerID        primitive.ObjectID          `bson:"owner_id" json:"-"`
	Revision       int64                       `bson:"storage_revision" json:"-"`
	Name           string                      `bson:"name" json:"-"`
	Description    string                      `bson:"description" json:"-"`
	Status         WorkflowStatus              `bson:"status" json:"-"`
	Nodes          []WorkflowNode              `bson:"nodes" json:"-"`
	Edges          []WorkflowEdge              `bson:"edges" json:"-"`
	CurrentVersion int                         `bson:"current_version" json:"-"`
	Versions       []WorkspaceWorkflowSnapshot `bson:"workspace_versions" json:"-"`
	Receipts       []WorkspaceWorkflowReceipt  `bson:"workflow_receipts" json:"-"`
	CreatedAt      time.Time                   `bson:"created_at" json:"-"`
	UpdatedAt      time.Time                   `bson:"updated_at" json:"-"`
	ArchivedAt     *time.Time                  `bson:"archived_at,omitempty" json:"-"`
}

type WorkspaceWorkflowReceipt struct {
	Key       string             `bson:"key" json:"-"`
	Digest    string             `bson:"digest" json:"-"`
	ActorID   primitive.ObjectID `bson:"actor_id" json:"-"`
	Operation string             `bson:"operation" json:"-"`
	Revision  int64              `bson:"revision" json:"-"`
	Version   int                `bson:"version,omitempty" json:"-"`
}

type WorkspaceWorkflowSnapshot struct {
	ID            primitive.ObjectID `bson:"_id" json:"id"`
	WorkspaceID   primitive.ObjectID `bson:"workspace_id" json:"workspace_id"`
	WorkflowID    primitive.ObjectID `bson:"workflow_id" json:"workflow_id"`
	EnvironmentID primitive.ObjectID `bson:"environment_id" json:"environmentId"`
	Namespace     string             `bson:"namespace" json:"namespace"`
	Version       int                `bson:"version" json:"version"`
	Nodes         []WorkflowNode     `bson:"nodes" json:"nodes"`
	Edges         []WorkflowEdge     `bson:"edges" json:"edges"`
	Name          string             `bson:"name" json:"name,omitempty"`
	Tag           string             `bson:"tag" json:"tag,omitempty"`
	Description   string             `bson:"description" json:"description"`
	CreatedAt     time.Time          `bson:"created_at" json:"created_at"`
	CreatedBy     primitive.ObjectID `bson:"created_by" json:"created_by"`
	RestoredFrom  *int               `bson:"restored_from,omitempty" json:"restored_from,omitempty"`
}

type WorkspaceWorkflowMetadata struct {
	ID             primitive.ObjectID `json:"id"`
	WorkspaceID    primitive.ObjectID `json:"workspace_id"`
	EnvironmentID  primitive.ObjectID `json:"environmentId"`
	Namespace      string             `json:"namespace"`
	Revision       int64              `json:"revision"`
	Name           string             `json:"name"`
	Description    string             `json:"description"`
	Status         WorkflowStatus     `json:"status"`
	CurrentVersion int                `json:"current_version"`
	OwnerID        primitive.ObjectID `json:"owner_id"`
	CreatedAt      time.Time          `json:"created_at"`
	UpdatedAt      time.Time          `json:"updated_at"`
	CanEdit        bool               `json:"can_edit"`
}
type WorkspaceWorkflowResponse struct {
	WorkspaceWorkflowMetadata
	Nodes     []WorkflowNode `json:"nodes"`
	Edges     []WorkflowEdge `json:"edges"`
	ClusterID string         `json:"cluster_id"`
}
type WorkspaceWorkflowList struct {
	Workflows []WorkspaceWorkflowMetadata `json:"workflows"`
	PageInfo  PageInfo                    `json:"pageInfo"`
}
type LegacyWorkflowMetadata struct {
	ID                primitive.ObjectID     `bson:"_id" json:"id"`
	OwnerID           primitive.ObjectID     `bson:"owner_id" json:"-"`
	WorkspaceID       primitive.ObjectID     `bson:"workspace_id,omitempty" json:"-"`
	CreatedAt         time.Time              `bson:"created_at" json:"created_at"`
	UpdatedAt         time.Time              `bson:"updated_at" json:"updated_at"`
	Revision          int64                  `bson:"workflow_legacy_revision" json:"revision"`
	Status            string                 `bson:"-" json:"status"`
	ArchivedAt        *time.Time             `bson:"workflow_archived_at,omitempty" json:"-"`
	Receipt           *LegacyWorkflowReceipt `bson:"workflow_archive_receipt,omitempty" json:"-"`
	MigrationPending  bool                   `bson:"migration_pending,omitempty" json:"-"`
	LegacyOperationID primitive.ObjectID     `bson:"legacy_operation_id,omitempty" json:"-"`
	ReadLeases        []primitive.ObjectID   `bson:"legacy_read_leases,omitempty" json:"-"`
}
type LegacyWorkflowReceipt struct {
	WorkspaceID              primitive.ObjectID `bson:"workspace_id"`
	WorkspaceWorkflowReceipt `bson:",inline"`
}
type LegacyWorkflowList struct {
	Workflows []LegacyWorkflowMetadata `json:"workflows"`
	PageInfo  PageInfo                 `json:"pageInfo"`
}
type CreateWorkspaceWorkflowRequest struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	EnvironmentID string `json:"environmentId"`
	Namespace     string `json:"namespace"`
}
type MigrateWorkspaceWorkflowRequest struct {
	WorkflowID    string         `json:"workflow_id"`
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	EnvironmentID string         `json:"environmentId"`
	Namespace     string         `json:"namespace"`
	Nodes         []WorkflowNode `json:"nodes"`
	Edges         []WorkflowEdge `json:"edges"`
}
type UpdateWorkspaceWorkflowRequest struct {
	Name        *string         `json:"name,omitempty"`
	Description *string         `json:"description,omitempty"`
	Status      *WorkflowStatus `json:"status,omitempty"`
	Nodes       *[]WorkflowNode `json:"nodes,omitempty"`
	Edges       *[]WorkflowEdge `json:"edges,omitempty"`
}
type WorkspaceWorkflowVersionRequest struct {
	Name        string `json:"name"`
	Tag         string `json:"tag"`
	Description string `json:"description"`
}
