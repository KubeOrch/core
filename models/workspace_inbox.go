package models

import (
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

const (
	WorkspaceInboxFollowLimit  = 32
	WorkspaceInboxReadLimit    = 4096
	WorkspaceInboxReceiptLimit = 512
	WorkspaceInboxMaxBytes     = 256 * 1024
)

var (
	ErrWorkspaceInboxNotFound    = errors.New("personal inbox item not found")
	ErrWorkspaceInboxConflict    = errors.New("personal inbox state changed")
	ErrWorkspaceInboxUnavailable = errors.New("personal inbox unavailable")
	ErrWorkspaceInboxLimit       = errors.New("personal inbox permanent history full")
)

// Only personal preferences and read identities are stored. Evidence remains in
// the canonical alert event collection, never in a copied notification payload.
type WorkspaceInboxState struct {
	ID            primitive.ObjectID      `bson:"_id" json:"-"`
	WorkspaceID   primitive.ObjectID      `bson:"workspace_id" json:"-"`
	UserID        primitive.ObjectID      `bson:"user_id" json:"-"`
	SchemaVersion int                     `bson:"schema_version" json:"-"`
	Revision      int64                   `bson:"revision" json:"-"`
	Paused        bool                    `bson:"paused" json:"-"`
	Follows       []WorkspaceInboxFollow  `bson:"follows" json:"-"`
	ReadEventIDs  []primitive.ObjectID    `bson:"read_event_ids" json:"-"`
	Receipts      []WorkspaceInboxReceipt `bson:"inbox_receipts" json:"-"`
	CreatedAt     time.Time               `bson:"created_at" json:"-"`
	UpdatedAt     time.Time               `bson:"updated_at" json:"-"`
}

type WorkspaceInboxFollow struct {
	RuleID         primitive.ObjectID `bson:"rule_id" json:"ruleId"`
	EnvironmentID  primitive.ObjectID `bson:"environment_id" json:"environmentId"`
	RegistrationID primitive.ObjectID `bson:"registration_id" json:"registrationId"`
	Namespace      string             `bson:"namespace" json:"namespace"`
	Condition      string             `bson:"condition" json:"condition"`
	Enabled        bool               `bson:"enabled" json:"enabled"`
	StartedAt      time.Time          `bson:"started_at" json:"startedAt"`
}

type WorkspaceInboxReceipt struct {
	Key       string             `bson:"key"`
	Digest    string             `bson:"digest"`
	ActorID   primitive.ObjectID `bson:"actor_id"`
	Operation string             `bson:"operation"`
	Revision  int64              `bson:"revision"`
}

type WorkspaceInboxItem struct {
	ID             primitive.ObjectID `json:"id"`
	WorkspaceID    primitive.ObjectID `json:"workspaceId"`
	EnvironmentID  primitive.ObjectID `json:"environmentId"`
	RegistrationID primitive.ObjectID `json:"registrationId"`
	RuleID         primitive.ObjectID `json:"ruleId"`
	Namespace      string             `json:"namespace"`
	Condition      string             `json:"condition"`
	Severity       AlertSeverity      `json:"severity"`
	ObjectUID      string             `json:"objectUid"`
	ObjectName     string             `json:"objectName"`
	GroupVersion   string             `json:"groupVersion"`
	Resource       string             `json:"resource"`
	Phase          string             `json:"phase,omitempty"`
	FailedCount    int64              `json:"failedCount,omitempty"`
	ObservedAt     time.Time          `json:"observedAt"`
	ReceivedAt     time.Time          `json:"receivedAt"`
	CreatedAt      time.Time          `json:"createdAt"`
	Read           bool               `json:"read"`
}

type WorkspaceInboxResponse struct {
	WorkspaceID   primitive.ObjectID   `json:"workspaceId"`
	RecipientID   primitive.ObjectID   `json:"recipientId"`
	StateRevision int64                `json:"stateRevision"`
	Items         []WorkspaceInboxItem `json:"items"`
	PageInfo      PageInfo             `json:"pageInfo"`
	Total         int                  `json:"total"`
	UnreadCount   int                  `json:"unreadCount"`
	MarkAllToken  string               `json:"markAllToken"`
}

type WorkspaceInboxMutationResponse struct {
	WorkspaceID   primitive.ObjectID `json:"workspaceId"`
	RecipientID   primitive.ObjectID `json:"recipientId"`
	StateRevision int64              `json:"stateRevision"`
	Paused        bool               `json:"paused"`
}

type LegacyWorkspaceInbox struct {
	ID         primitive.ObjectID `bson:"_id" json:"id"`
	UserID     primitive.ObjectID `bson:"user_id" json:"-"`
	Revision   int64              `bson:"revision" json:"revision"`
	Read       bool               `bson:"read" json:"read"`
	CreatedAt  time.Time          `bson:"created_at" json:"createdAt"`
	UpdatedAt  time.Time          `bson:"updated_at" json:"updatedAt"`
	ArchivedAt *time.Time         `bson:"legacy_archived_at,omitempty" json:"archivedAt,omitempty"`
}

type LegacyWorkspaceInboxReceipt struct {
	WorkspaceID           primitive.ObjectID `bson:"workspace_id"`
	WorkspaceInboxReceipt `bson:",inline"`
}
