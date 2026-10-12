package models

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

type AgentRegistrationStatus string

const (
	AgentPending AgentRegistrationStatus = "pending"
	AgentActive  AgentRegistrationStatus = "active"
	AgentRevoked AgentRegistrationStatus = "revoked"
)

type AgentRegistration struct {
	ID                  primitive.ObjectID      `bson:"_id" json:"id"`
	WorkspaceID         primitive.ObjectID      `bson:"workspace_id" json:"workspaceId"`
	EnvironmentID       primitive.ObjectID      `bson:"environment_id,omitempty" json:"environmentId,omitempty"`
	Namespace           string                  `bson:"namespace,omitempty" json:"namespace,omitempty"`
	Name                string                  `bson:"name" json:"name"`
	Status              AgentRegistrationStatus `bson:"status" json:"status"`
	Capabilities        []string                `bson:"capabilities" json:"capabilities"`
	SecretHash          string                  `bson:"secret_hash" json:"-"`
	EnrollmentExpiresAt time.Time               `bson:"enrollment_expires_at" json:"-"`
	CreatedAt           time.Time               `bson:"created_at" json:"createdAt"`
	UpdatedAt           time.Time               `bson:"updated_at" json:"updatedAt"`
	RevokedAt           *time.Time              `bson:"revoked_at,omitempty" json:"revokedAt,omitempty"`
}

type AgentSession struct {
	ID             primitive.ObjectID `bson:"_id" json:"id"`
	RegistrationID primitive.ObjectID `bson:"registration_id" json:"registrationId"`
	WorkspaceID    primitive.ObjectID `bson:"workspace_id" json:"workspaceId"`
	Capabilities   []string           `bson:"capabilities" json:"capabilities"`
	ExpiresAt      time.Time          `bson:"expires_at" json:"expiresAt"`
	LastHeartbeat  time.Time          `bson:"last_heartbeat" json:"lastHeartbeat"`
	RevokedAt      *time.Time         `bson:"revoked_at,omitempty" json:"revokedAt,omitempty"`
	LastSequence   uint64             `bson:"last_sequence" json:"-"`
	CredentialHash string             `bson:"credential_hash" json:"-"`
}

type AgentCommandEnvelope struct {
	CommandID  string         `json:"commandId"`
	SessionID  string         `json:"sessionId"`
	Capability string         `json:"capability"`
	Sequence   uint64         `json:"sequence"`
	IssuedAt   time.Time      `json:"issuedAt"`
	ExpiresAt  time.Time      `json:"expiresAt"`
	Payload    map[string]any `json:"payload"`
}
type AgentStatusEnvelope struct {
	CommandID  string    `json:"commandId"`
	SessionID  string    `json:"sessionId"`
	Sequence   uint64    `json:"sequence"`
	Status     string    `json:"status"`
	Error      string    `json:"error,omitempty"`
	ObservedAt time.Time `json:"observedAt"`
}
