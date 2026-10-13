package models

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

// BuildPublication is trusted executor output. It is never decoded from HTTP.
// ImageDigest must be obtained by reading the pushed registry manifest.
type BuildPublication struct {
	BuildID             primitive.ObjectID `bson:"build_id" json:"-"`
	WorkspaceID         primitive.ObjectID `bson:"workspace_id" json:"-"`
	ApplicationID       primitive.ObjectID `bson:"application_id" json:"-"`
	EnvironmentID       primitive.ObjectID `bson:"environment_id" json:"-"`
	ComponentID         string             `bson:"component_id" json:"-"`
	ApplicationRevision int64              `bson:"application_revision" json:"-"`
	RegistryID          primitive.ObjectID `bson:"registry_id" json:"-"`
	RegistryRevision    int64              `bson:"registry_revision" json:"-"`
	SourceURL           string             `bson:"source_url" json:"-"`
	SourceRef           string             `bson:"source_ref" json:"-"`
	SourceCommit        string             `bson:"source_commit" json:"-"`
	ContextPath         string             `bson:"context_path" json:"-"`
	DockerfilePath      string             `bson:"dockerfile_path" json:"-"`
	ImageRepository     string             `bson:"image_repository" json:"-"`
	ImageDigest         string             `bson:"image_digest" json:"-"`
	InitiatedByUserID   primitive.ObjectID `bson:"initiated_by_user_id" json:"-"`
}

type BuildPublicationResult struct {
	ArtifactID      string `bson:"artifact_id" json:"artifactId,omitempty"`
	ReleaseID       string `bson:"release_id" json:"releaseId,omitempty"`
	PlanID          string `bson:"plan_id" json:"planId,omitempty"`
	DesiredRevision string `bson:"desired_revision" json:"desiredRevision,omitempty"`
	Status          string `bson:"status" json:"status"`
	Reason          string `bson:"reason,omitempty" json:"reason,omitempty"`
}

// BuildPublicationReceipt gives every retry stable immutable identities and
// records partial progress without requiring replica-set transactions.
type BuildPublicationReceipt struct {
	ID              primitive.ObjectID `bson:"_id" json:"-"`
	Publication     BuildPublication   `bson:"publication" json:"-"`
	InputHash       string             `bson:"input_hash" json:"-"`
	DesiredState    map[string]any     `bson:"desired_state" json:"-"`
	DesiredRevision string             `bson:"desired_revision" json:"-"`
	ArtifactID      primitive.ObjectID `bson:"artifact_id" json:"-"`
	ReleaseID       primitive.ObjectID `bson:"release_id" json:"-"`
	PlanID          primitive.ObjectID `bson:"plan_id" json:"-"`
	Stage           string             `bson:"stage" json:"-"`
	CreatedAt       time.Time          `bson:"created_at" json:"-"`
	UpdatedAt       time.Time          `bson:"updated_at" json:"-"`
}

type BuildDesiredRevision struct {
	ID                  primitive.ObjectID `bson:"_id" json:"-"`
	BuildID             primitive.ObjectID `bson:"build_id" json:"-"`
	WorkspaceID         primitive.ObjectID `bson:"workspace_id" json:"-"`
	ApplicationID       primitive.ObjectID `bson:"application_id" json:"-"`
	EnvironmentID       primitive.ObjectID `bson:"environment_id" json:"-"`
	ApplicationRevision int64              `bson:"application_revision" json:"-"`
	Revision            string             `bson:"revision" json:"-"`
	DesiredState        map[string]any     `bson:"desired_state" json:"-"`
	CreatedAt           time.Time          `bson:"created_at" json:"-"`
}
