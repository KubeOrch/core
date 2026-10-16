package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

const WorkspaceCredentialLifetimeLimit = 128
const WorkspaceCredentialReceiptLimit = 256

// WorkspaceCredentialDocument is the explicit management schema. Registry and
// notification records remain in their established collections so immutable
// build/alert references keep their identity and revision semantics.
type WorkspaceCredentialDocument struct {
	ID                 primitive.ObjectID           `bson:"_id"`
	WorkspaceID        primitive.ObjectID           `bson:"workspace_id"`
	CreatedBy          primitive.ObjectID           `bson:"created_by,omitempty"`
	UserID             primitive.ObjectID           `bson:"user_id,omitempty"`
	SchemaVersion      int                          `bson:"schema_version"`
	Name               string                       `bson:"name"`
	Revision           int64                        `bson:"revision"`
	BaseRevision       int64                        `bson:"credential_base_revision"`
	CredentialRevision int64                        `bson:"credential_revision"`
	EncryptedConfig    string                       `bson:"encrypted_config,omitempty"`
	RegistryType       RegistryType                 `bson:"registry_type,omitempty"`
	RegistryURL        string                       `bson:"registry_url,omitempty"`
	Status             RegistryStatus               `bson:"status,omitempty"`
	IsDefault          bool                         `bson:"is_default,omitempty"`
	Type               NotificationChannelType      `bson:"type,omitempty"`
	Enabled            bool                         `bson:"enabled,omitempty"`
	UseToken           string                       `bson:"use_token,omitempty"`
	UseUntil           time.Time                    `bson:"use_until,omitempty"`
	DeliveryToken      string                       `bson:"delivery_token,omitempty"`
	DeliveryUntil      time.Time                    `bson:"delivery_until,omitempty"`
	Receipts           []WorkspaceCredentialReceipt `bson:"credential_receipts"`
	CreatedAt          time.Time                    `bson:"created_at"`
	UpdatedAt          time.Time                    `bson:"updated_at"`
	LastCheck          time.Time                    `bson:"last_check,omitempty"`
	RevokedAt          *time.Time                   `bson:"revoked_at,omitempty"`
}

type WorkspaceCredentialReceipt struct {
	Key              string             `bson:"key"`
	ActorID          primitive.ObjectID `bson:"actor_id"`
	Operation        string             `bson:"operation"`
	ExpectedRevision int64              `bson:"expected_revision"`
	Revision         int64              `bson:"revision"`
	EncryptedResult  string             `bson:"encrypted_result"`
}

type LegacyCredentialMetadata struct {
	ID        string    `json:"id"`
	Revision  int64     `json:"revision"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Status    string    `json:"status"`
}

type RegistryCredentialResponse struct {
	ID                            string         `json:"id"`
	WorkspaceID                   string         `json:"workspaceId"`
	SchemaVersion                 int            `json:"schemaVersion"`
	Name                          string         `json:"name"`
	RegistryType                  RegistryType   `json:"registryType"`
	RegistryURL                   string         `json:"registryUrl"`
	Status                        RegistryStatus `json:"status"`
	Revision                      int64          `json:"revision"`
	IsDefault                     bool           `json:"isDefault"`
	CredentialsConfigured         bool           `json:"credentialsConfigured"`
	RequiresCredentialReplacement bool           `json:"requiresCredentialReplacement"`
	LastCheck                     *time.Time     `json:"lastCheck,omitempty"`
	CreatedAt                     time.Time      `json:"createdAt"`
	UpdatedAt                     time.Time      `json:"updatedAt"`
	RevokedAt                     *time.Time     `json:"revokedAt,omitempty"`
}

type NotificationDestinationResponse struct {
	ID                            string                  `json:"id"`
	WorkspaceID                   string                  `json:"workspaceId"`
	SchemaVersion                 int                     `json:"schemaVersion"`
	Name                          string                  `json:"name"`
	Type                          NotificationChannelType `json:"type"`
	Enabled                       bool                    `json:"enabled"`
	Revision                      int64                   `json:"revision"`
	CredentialsConfigured         bool                    `json:"credentialsConfigured"`
	RequiresCredentialReplacement bool                    `json:"requiresCredentialReplacement"`
	CreatedAt                     time.Time               `json:"createdAt"`
	UpdatedAt                     time.Time               `json:"updatedAt"`
	RevokedAt                     *time.Time              `json:"revokedAt,omitempty"`
}

type CredentialAttempt struct {
	Status string `json:"status"`
	Code   string `json:"code"`
}
