package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// WorkspaceImportInput is encrypted at rest and never returned in a job DTO.
type WorkspaceImportInput struct {
	FileName    string `json:"fileName"`
	FileContent string `json:"fileContent"`
	Namespace   string `json:"namespace"`
}

type WorkspaceImportAnalysis struct {
	Digest         string                 `json:"digest" bson:"digest"`
	SourceSHA256   string                 `json:"sourceSHA256" bson:"source_sha256"`
	DetectedType   string                 `json:"detectedType" bson:"detected_type"`
	Namespace      string                 `json:"namespace" bson:"namespace"`
	Services       []ImportServiceSummary `json:"services" bson:"services"`
	Warnings       []string               `json:"warnings" bson:"warnings"`
	DraftManifests []ImportDraftManifest  `json:"draftManifests" bson:"draft_manifests"`
}
type ImportServiceSummary struct {
	Name           string              `json:"name" bson:"name"`
	Image          string              `json:"image" bson:"image"`
	ImmutableImage bool                `json:"immutableImage" bson:"immutable_image"`
	Replicas       int32               `json:"replicas" bson:"replicas"`
	Ports          []ImportPortSummary `json:"ports" bson:"ports"`
	DependsOn      []string            `json:"dependsOn" bson:"depends_on"`
}
type ImportPortSummary struct {
	ContainerPort int32  `json:"containerPort" bson:"container_port"`
	Protocol      string `json:"protocol" bson:"protocol"`
}
type ImportDraftManifest struct {
	ServiceName string         `json:"serviceName" bson:"service_name"`
	Kind        string         `json:"kind" bson:"kind"`
	Manifest    map[string]any `json:"manifest" bson:"manifest"`
}
type StartWorkspaceImportRequest struct {
	EnvironmentID string `json:"environmentId"`
	Namespace     string `json:"namespace"`
	FileName      string `json:"fileName"`
	FileContent   string `json:"fileContent"`
}
type MigrateWorkspaceImportRequest struct {
	LegacyID string `json:"legacyId"`
	StartWorkspaceImportRequest
}
type WorkspaceImportDraftRequest struct {
	Name           string `json:"name"`
	Description    string `json:"description"`
	AnalysisDigest string `json:"analysisDigest"`
}

// WorkspaceImportJob is a replacement schema for the old import_sessions row.
// Persisted request, claims and operation hashes have no direct JSON exposure.
type WorkspaceImportJob struct {
	ID                 primitive.ObjectID       `bson:"_id"`
	SchemaVersion      int                      `bson:"schema_version"`
	WorkspaceID        primitive.ObjectID       `bson:"workspace_id"`
	EnvironmentID      primitive.ObjectID       `bson:"environment_id"`
	UserID             primitive.ObjectID       `bson:"user_id"`
	MembershipRevision int64                    `bson:"membership_revision"`
	Namespace          string                   `bson:"namespace"`
	FileName           string                   `bson:"file_name"`
	SourceSHA256       string                   `bson:"source_sha256"`
	EncryptedInput     string                   `bson:"encrypted_input,omitempty"`
	Status             string                   `bson:"status"`
	Stage              string                   `bson:"stage"`
	FailureCode        string                   `bson:"failure_code,omitempty"`
	Revision           int64                    `bson:"revision"`
	Active             bool                     `bson:"active"`
	CancelRequested    bool                     `bson:"cancel_requested"`
	LeaseToken         string                   `bson:"lease_token,omitempty"`
	LeaseUntil         time.Time                `bson:"lease_until,omitempty"`
	CreatedAt          time.Time                `bson:"created_at"`
	UpdatedAt          time.Time                `bson:"updated_at"`
	CompletedAt        *time.Time               `bson:"completed_at,omitempty"`
	Analysis           *WorkspaceImportAnalysis `bson:"scoped_analysis,omitempty"`
	CreationKey        string                   `bson:"creation_key"`
	CreationHash       string                   `bson:"creation_hash"`
	Migration          bool                     `bson:"migration,omitempty"`
	CancelReceipt      *ImportCancelReceipt     `bson:"cancel_receipt,omitempty"`
	Draft              *ImportDraftReceipt      `bson:"draft_receipt,omitempty"`
}
type ImportCancelReceipt struct {
	Key              string             `bson:"key"`
	ActorID          primitive.ObjectID `bson:"actor_id"`
	ExpectedRevision int64              `bson:"expected_revision"`
}
type ImportDraftReceipt struct {
	Key              string             `bson:"key"`
	ActorID          primitive.ObjectID `bson:"actor_id"`
	ExpectedRevision int64              `bson:"expected_revision"`
	Name             string             `bson:"name"`
	Description      string             `bson:"description"`
	AnalysisDigest   string             `bson:"analysis_digest"`
	ClaimID          primitive.ObjectID `bson:"claim_id,omitempty"`
	ClaimUntil       time.Time          `bson:"claim_until,omitempty"`
	ApplicationID    primitive.ObjectID `bson:"application_id,omitempty"`
}
type WorkspaceImportResponse struct {
	ID                 string                   `json:"id"`
	WorkspaceID        string                   `json:"workspaceId"`
	EnvironmentID      string                   `json:"environmentId"`
	CreatedBy          string                   `json:"createdBy"`
	Namespace          string                   `json:"namespace"`
	FileName           string                   `json:"fileName"`
	SourceSHA256       string                   `json:"sourceSHA256"`
	Status             string                   `json:"status"`
	Stage              string                   `json:"stage"`
	FailureCode        string                   `json:"failureCode,omitempty"`
	Revision           int64                    `json:"revision"`
	CancelRequested    bool                     `json:"cancelRequested"`
	CreatedAt          time.Time                `json:"createdAt"`
	UpdatedAt          time.Time                `json:"updatedAt"`
	CompletedAt        *time.Time               `json:"completedAt,omitempty"`
	Analysis           *WorkspaceImportAnalysis `json:"analysis,omitempty"`
	DraftApplicationID string                   `json:"draftApplicationId,omitempty"`
}
type LegacyWorkspaceImportResponse struct {
	ID        string    `json:"id"`
	Revision  int64     `json:"revision"`
	CreatedAt time.Time `json:"createdAt"`
}
