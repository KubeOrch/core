package models

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

type StartWorkspaceBuildRequest struct {
	ComponentID                 string                   `json:"componentId"`
	SourceURL                   string                   `json:"sourceUrl"`
	SourceCommit                string                   `json:"sourceCommit"`
	ContextPath                 string                   `json:"contextPath"`
	DockerfilePath              string                   `json:"dockerfilePath"`
	RegistryCredential          BuildCredentialReference `json:"registryCredential"`
	ImageRepository             string                   `json:"imageRepository"`
	ExpectedApplicationRevision int64                    `json:"expectedApplicationRevision"`
}

type WorkspaceBuildEvent struct {
	Stage string    `bson:"stage" json:"stage"`
	Code  string    `bson:"code" json:"code"`
	At    time.Time `bson:"at" json:"at"`
}

// WorkspaceBuildJob contains only validated provenance and server-generated
// identity. Process output, environment variables and credentials are absent.
type WorkspaceBuildJob struct {
	ID                  primitive.ObjectID       `bson:"_id" json:"id"`
	WorkspaceID         primitive.ObjectID       `bson:"workspace_id" json:"workspaceId"`
	ApplicationID       primitive.ObjectID       `bson:"application_id" json:"applicationId"`
	EnvironmentID       primitive.ObjectID       `bson:"environment_id" json:"environmentId"`
	ActorID             primitive.ObjectID       `bson:"actor_id" json:"-"`
	ComponentID         string                   `bson:"component_id" json:"componentId"`
	ApplicationRevision int64                    `bson:"application_revision" json:"applicationRevision"`
	MembershipRevision  int64                    `bson:"membership_revision" json:"-"`
	SourceURL           string                   `bson:"source_url" json:"sourceUrl"`
	SourceCommit        string                   `bson:"source_commit" json:"sourceCommit"`
	ContextPath         string                   `bson:"context_path" json:"contextPath"`
	DockerfilePath      string                   `bson:"dockerfile_path" json:"dockerfilePath"`
	RegistryCredential  BuildCredentialReference `bson:"registry_credential" json:"-"`
	RegistryID          primitive.ObjectID       `bson:"registry_id" json:"registryId"`
	RegistryRevision    int64                    `bson:"registry_revision" json:"registryRevision"`
	ImageRepository     string                   `bson:"image_repository" json:"imageRepository"`
	Status              string                   `bson:"status" json:"status"`
	Stage               string                   `bson:"stage" json:"stage"`
	Revision            int64                    `bson:"revision" json:"revision"`
	Events              []WorkspaceBuildEvent    `bson:"events" json:"events"`
	Image               string                   `bson:"image,omitempty" json:"image,omitempty"`
	ImageDigest         string                   `bson:"image_digest,omitempty" json:"imageDigest,omitempty"`
	FailureCode         string                   `bson:"failure_code,omitempty" json:"failureCode,omitempty"`
	Publication         *BuildPublicationResult  `bson:"publication,omitempty" json:"publication,omitempty"`
	CreationKey         string                   `bson:"creation_key" json:"-"`
	CreationHash        string                   `bson:"creation_hash" json:"-"`
	Active              bool                     `bson:"active" json:"-"`
	CancelRequested     bool                     `bson:"cancel_requested" json:"-"`
	LeaseToken          string                   `bson:"lease_token,omitempty" json:"-"`
	LeaseUntil          time.Time                `bson:"lease_until,omitempty" json:"-"`
	CreatedAt           time.Time                `bson:"created_at" json:"createdAt"`
	UpdatedAt           time.Time                `bson:"updated_at" json:"updatedAt"`
}
