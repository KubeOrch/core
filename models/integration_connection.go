package models

import (
	"errors"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

var ErrIntegrationNotFound = errors.New("integration connection not found")
var ErrDuplicateIntegrationCreationKey = errors.New("duplicate integration creation key")
var ErrIntegrationConflict = errors.New("integration connection changed")

// Receipts are committed with the state transition, never with plaintext input.
type IntegrationMutationReceipt struct {
	KeyHash     string    `bson:"key_hash"`
	RequestHash string    `bson:"request_hash"`
	ExpiresAt   time.Time `bson:"expires_at"`
}

type IntegrationStatus string

const (
	IntegrationHealthy      IntegrationStatus = "healthy"
	IntegrationDegraded     IntegrationStatus = "degraded"
	IntegrationDisconnected IntegrationStatus = "disconnected"
	IntegrationUnauthorized IntegrationStatus = "unauthorized"
	IntegrationUnsupported  IntegrationStatus = "unsupported"
)

type IntegrationConnection struct {
	ID                   primitive.ObjectID           `bson:"_id" json:"-"`
	WorkspaceID          primitive.ObjectID           `bson:"workspace_id" json:"-"`
	Provider             string                       `bson:"provider" json:"provider"`
	Name                 string                       `bson:"name" json:"name"`
	Transport            string                       `bson:"transport,omitempty" json:"transport"`
	AgentRegistrationID  primitive.ObjectID           `bson:"agent_registration_id,omitempty" json:"-"`
	EnvironmentID        primitive.ObjectID           `bson:"environment_id,omitempty" json:"-"`
	Status               IntegrationStatus            `bson:"status" json:"status"`
	Capabilities         []string                     `bson:"capabilities,omitempty" json:"capabilities,omitempty"`
	Permissions          []string                     `bson:"permissions,omitempty" json:"permissions,omitempty"`
	EncryptedCredentials string                       `bson:"encrypted_credentials,omitempty" json:"-"`
	CredentialConfigured bool                         `bson:"credential_configured" json:"credentialConfigured"`
	LastCheckedAt        *time.Time                   `bson:"last_checked_at,omitempty" json:"lastCheckedAt,omitempty"`
	RetryAfterSeconds    int                          `bson:"retry_after_seconds,omitempty" json:"retryAfterSeconds,omitempty"`
	CreatedAt            time.Time                    `bson:"created_at" json:"createdAt"`
	UpdatedAt            time.Time                    `bson:"updated_at" json:"updatedAt"`
	CreatedBy            primitive.ObjectID           `bson:"created_by" json:"-"`
	IdempotencyKey       string                       `bson:"idempotency_key,omitempty" json:"-"`
	RequestHash          string                       `bson:"request_hash,omitempty" json:"-"`
	Revision             int64                        `bson:"revision" json:"-"`
	RevokedAt            *time.Time                   `bson:"revoked_at,omitempty" json:"-"`
	MutationReceipts     []IntegrationMutationReceipt `bson:"mutation_receipts,omitempty" json:"-"`
}
type IntegrationConnectionResponse struct {
	ID                   string            `json:"id"`
	WorkspaceID          string            `json:"workspaceId"`
	Provider             string            `json:"provider"`
	Name                 string            `json:"name"`
	Transport            string            `json:"transport"`
	AgentRegistrationID  string            `json:"agentRegistrationId,omitempty"`
	EnvironmentID        string            `json:"environmentId,omitempty"`
	Status               IntegrationStatus `json:"status"`
	Capabilities         []string          `json:"capabilities,omitempty"`
	Permissions          []string          `json:"permissions,omitempty"`
	CredentialConfigured bool              `json:"credentialConfigured"`
	LastCheckedAt        *time.Time        `json:"lastCheckedAt,omitempty"`
	RetryAfterSeconds    int               `json:"retryAfterSeconds,omitempty"`
	CreatedAt            time.Time         `json:"createdAt"`
	UpdatedAt            time.Time         `json:"updatedAt"`
	Revision             int64             `json:"revision"`
	RevokedAt            *time.Time        `json:"revokedAt,omitempty"`
}

func (i IntegrationConnection) Response() IntegrationConnectionResponse {
	t := i.Transport
	if t == "" {
		t = "direct"
	}
	r, e := "", ""
	if !i.AgentRegistrationID.IsZero() {
		r = i.AgentRegistrationID.Hex()
	}
	if !i.EnvironmentID.IsZero() {
		e = i.EnvironmentID.Hex()
	}
	return IntegrationConnectionResponse{ID: i.ID.Hex(), WorkspaceID: i.WorkspaceID.Hex(), Provider: i.Provider, Name: i.Name, Transport: t, AgentRegistrationID: r, EnvironmentID: e, Status: i.Status, Capabilities: append([]string(nil), i.Capabilities...), Permissions: append([]string(nil), i.Permissions...), CredentialConfigured: i.CredentialConfigured, LastCheckedAt: i.LastCheckedAt, RetryAfterSeconds: i.RetryAfterSeconds, CreatedAt: i.CreatedAt, UpdatedAt: i.UpdatedAt, Revision: i.Revision, RevokedAt: i.RevokedAt}
}

type CreateIntegrationConnectionRequest struct {
	Provider            string            `json:"provider"`
	Name                string            `json:"name"`
	Transport           string            `json:"transport,omitempty"`
	AgentRegistrationID string            `json:"agentRegistrationId,omitempty"`
	EnvironmentID       string            `json:"environmentId,omitempty"`
	Credentials         map[string]string `json:"credentials,omitempty"`
}
type UpdateIntegrationConnectionRequest struct {
	Name        *string           `json:"name,omitempty"`
	Credentials map[string]string `json:"credentials,omitempty"`
}
type IntegrationConnectionListResponse struct {
	Items []IntegrationConnectionResponse `json:"items"`
}
