package models

import (
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

const DirectClusterLifetimeLimit = 32
const DirectClusterReceiptLimit = 512

var (
	ErrLegacyDirectUnavailable  = errors.New("legacy direct infrastructure is retired")
	ErrDirectClusterNotFound    = errors.New("direct cluster not found")
	ErrDirectClusterConflict    = errors.New("direct cluster changed or in use")
	ErrDirectClusterUnavailable = errors.New("direct clusters unavailable")
	ErrDirectClusterLimit       = errors.New("direct cluster permanent history full")
)

// Direct connections are independent from Agent registrations and legacy name
// joins. Credentials never appear in a public DTO or inventory projection.
type WorkspaceDirectCluster struct {
	ID              primitive.ObjectID     `bson:"_id" json:"-"`
	WorkspaceID     primitive.ObjectID     `bson:"workspace_id" json:"-"`
	EnvironmentID   primitive.ObjectID     `bson:"environment_id" json:"-"`
	CreatedBy       primitive.ObjectID     `bson:"created_by" json:"-"`
	SchemaVersion   int                    `bson:"schema_version" json:"-"`
	Namespace       string                 `bson:"namespace" json:"-"`
	Name            string                 `bson:"name" json:"-"`
	Origin          string                 `bson:"origin" json:"-"`
	Revision        int64                  `bson:"revision" json:"-"`
	EncryptedConfig string                 `bson:"encrypted_config,omitempty" json:"-"`
	Receipts        []DirectClusterReceipt `bson:"direct_receipts" json:"-"`
	CreatedAt       time.Time              `bson:"created_at" json:"-"`
	UpdatedAt       time.Time              `bson:"updated_at" json:"-"`
	RevokedAt       *time.Time             `bson:"revoked_at,omitempty" json:"-"`
	UseToken        string                 `bson:"direct_use_token,omitempty" json:"-"`
	UseUntil        time.Time              `bson:"direct_use_until,omitempty" json:"-"`
}
type DirectClusterReceipt struct {
	Key       string             `bson:"key"`
	Digest    string             `bson:"digest"`
	ActorID   primitive.ObjectID `bson:"actor_id"`
	Operation string             `bson:"operation"`
	Revision  int64              `bson:"revision"`
}
type DirectClusterCredentials struct {
	CAData string `json:"caData"`
	Token  string `json:"token"`
}
type CreateDirectClusterRequest struct {
	EnvironmentID string                   `json:"environmentId"`
	Namespace     string                   `json:"namespace"`
	Name          string                   `json:"name"`
	Origin        string                   `json:"origin"`
	Credentials   DirectClusterCredentials `json:"credentials"`
}
type DirectClusterResponse struct {
	ID                    string     `json:"id"`
	WorkspaceID           string     `json:"workspaceId"`
	EnvironmentID         string     `json:"environmentId"`
	Namespace             string     `json:"namespace"`
	Name                  string     `json:"name"`
	Origin                string     `json:"origin"`
	Revision              int64      `json:"revision"`
	Status                string     `json:"status"`
	CredentialsConfigured bool       `json:"credentialsConfigured"`
	CreatedAt             time.Time  `json:"createdAt"`
	UpdatedAt             time.Time  `json:"updatedAt"`
	RevokedAt             *time.Time `json:"revokedAt,omitempty"`
}
type DirectClusterInventory struct {
	Cluster    DirectClusterResponse `json:"cluster"`
	ObservedAt time.Time             `json:"observedAt"`
	Items      []ObservedResource    `json:"items"`
}
type LegacyDirectMetadata struct {
	ID         primitive.ObjectID   `bson:"_id" json:"id"`
	UserID     primitive.ObjectID   `bson:"original_owner" json:"-"`
	CreatedAt  time.Time            `bson:"created_at" json:"createdAt"`
	UpdatedAt  time.Time            `bson:"updated_at" json:"updatedAt"`
	Revision   int64                `bson:"direct_legacy_revision" json:"revision"`
	ArchivedAt *time.Time           `bson:"direct_archived_at,omitempty" json:"archivedAt,omitempty"`
	Receipt    *LegacyDirectReceipt `bson:"direct_archive_receipt,omitempty" json:"-"`
}
type LegacyDirectReceipt struct {
	WorkspaceID          primitive.ObjectID `bson:"workspace_id"`
	DirectClusterReceipt `bson:",inline"`
}
