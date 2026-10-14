package models

import (
	"errors"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

var (
	ErrAgentSourceBusy           = errors.New("agent source is in a bounded alert operation")
	ErrWorkspaceAlertNotFound    = errors.New("workspace alert not found")
	ErrWorkspaceAlertConflict    = errors.New("workspace alert changed")
	ErrWorkspaceAlertUnavailable = errors.New("workspace alerts unavailable")
	ErrWorkspaceAlertLimit       = errors.New("workspace alert history limit reached")
)

// Alert source identity is immutable. Historical user-only events are never
// converted into canonical evidence or exposed through these models.
type WorkspaceAlertRule struct {
	ID                 primitive.ObjectID         `bson:"_id" json:"id"`
	WorkspaceID        primitive.ObjectID         `bson:"workspace_id" json:"workspaceId"`
	EnvironmentID      primitive.ObjectID         `bson:"environment_id" json:"environmentId"`
	RegistrationID     primitive.ObjectID         `bson:"registration_id" json:"registrationId"`
	UserID             primitive.ObjectID         `bson:"user_id" json:"createdBy"`
	Namespace          string                     `bson:"namespace" json:"namespace"`
	Condition          string                     `bson:"condition" json:"condition"`
	Name               string                     `bson:"name" json:"name"`
	Description        string                     `bson:"description" json:"description"`
	Severity           AlertSeverity              `bson:"severity" json:"severity"`
	Enabled            bool                       `bson:"enabled" json:"enabled"`
	Channels           []WorkspaceAlertChannelRef `bson:"channels" json:"channels"`
	Revision           int64                      `bson:"revision" json:"revision"`
	SchemaVersion      int                        `bson:"schema_version" json:"-"`
	MembershipRevision int64                      `bson:"membership_revision" json:"-"`
	CreatedAt          time.Time                  `bson:"created_at" json:"createdAt"`
	UpdatedAt          time.Time                  `bson:"updated_at" json:"updatedAt"`
	ArchivedAt         *time.Time                 `bson:"archived_at,omitempty" json:"archivedAt,omitempty"`
	EvaluationStatus   string                     `bson:"evaluation_status" json:"evaluationStatus"`
	EvaluationReason   string                     `bson:"evaluation_reason" json:"evaluationReason,omitempty"`
	LastEvaluatedAt    *time.Time                 `bson:"last_evaluated_at,omitempty" json:"lastEvaluatedAt,omitempty"`
	NextEvaluationAt   time.Time                  `bson:"next_evaluation_at,omitempty" json:"-"`
	EvaluationToken    string                     `bson:"evaluation_token,omitempty" json:"-"`
	EvaluationUntil    time.Time                  `bson:"evaluation_until,omitempty" json:"-"`
	EventCount         int64                      `bson:"event_count" json:"-"`
	Receipts           []WorkspaceAlertReceipt    `bson:"alert_receipts" json:"-"`
}
type WorkspaceAlertChannelRef struct {
	ID       primitive.ObjectID `bson:"id" json:"id"`
	Revision int64              `bson:"revision" json:"revision"`
}
type WorkspaceAlertReceipt struct {
	Key       string             `bson:"key"`
	Digest    string             `bson:"digest"`
	ActorID   primitive.ObjectID `bson:"actor_id"`
	Operation string             `bson:"operation"`
	Revision  int64              `bson:"revision"`
}
type CreateWorkspaceAlertRequest struct {
	EnvironmentID  string                     `json:"environmentId"`
	RegistrationID string                     `json:"registrationId"`
	Namespace      string                     `json:"namespace"`
	Condition      string                     `json:"condition"`
	Name           string                     `json:"name"`
	Description    string                     `json:"description"`
	Severity       AlertSeverity              `json:"severity"`
	Enabled        bool                       `json:"enabled"`
	Channels       []WorkspaceAlertChannelRef `json:"channels"`
}
type UpdateWorkspaceAlertRequest struct {
	Name        string                     `json:"name"`
	Description string                     `json:"description"`
	Severity    AlertSeverity              `json:"severity"`
	Enabled     bool                       `json:"enabled"`
	Channels    []WorkspaceAlertChannelRef `json:"channels"`
}
type MigrateWorkspaceAlertRequest struct {
	LegacyID string `json:"legacyId"`
	CreateWorkspaceAlertRequest
}

// Evidence never changes after insertion; only the explicit acknowledgement
// fields and finite delivery outcomes change under their own atomic guards.
type WorkspaceAlertEvent struct {
	ID             primitive.ObjectID       `bson:"_id" json:"id"`
	WorkspaceID    primitive.ObjectID       `bson:"workspace_id" json:"workspaceId"`
	EnvironmentID  primitive.ObjectID       `bson:"environment_id" json:"environmentId"`
	RegistrationID primitive.ObjectID       `bson:"registration_id" json:"registrationId"`
	RuleID         primitive.ObjectID       `bson:"rule_id" json:"ruleId"`
	RuleRevision   int64                    `bson:"rule_revision" json:"ruleRevision"`
	UserID         primitive.ObjectID       `bson:"user_id" json:"createdBy"`
	Namespace      string                   `bson:"namespace" json:"namespace"`
	Condition      string                   `bson:"condition" json:"condition"`
	RuleName       string                   `bson:"rule_name" json:"ruleName"`
	Severity       AlertSeverity            `bson:"severity" json:"severity"`
	ObjectUID      string                   `bson:"object_uid" json:"objectUid"`
	ObjectName     string                   `bson:"object_name" json:"objectName"`
	GroupVersion   string                   `bson:"group_version" json:"groupVersion"`
	Resource       string                   `bson:"resource" json:"resource"`
	Phase          string                   `bson:"phase,omitempty" json:"phase,omitempty"`
	FailedCount    int64                    `bson:"failed_count,omitempty" json:"failedCount,omitempty"`
	ObservedAt     time.Time                `bson:"observed_at" json:"observedAt"`
	ReceivedAt     time.Time                `bson:"received_at" json:"receivedAt"`
	FiredAt        time.Time                `bson:"fired_at" json:"firedAt"`
	Status         AlertEventStatus         `bson:"status" json:"status"`
	Revision       int64                    `bson:"revision" json:"revision"`
	AcknowledgedBy primitive.ObjectID       `bson:"acknowledged_by,omitempty" json:"acknowledgedBy,omitempty"`
	AcknowledgedAt *time.Time               `bson:"acknowledged_at,omitempty" json:"acknowledgedAt,omitempty"`
	ResolvedAt     *time.Time               `bson:"resolved_at,omitempty" json:"resolvedAt,omitempty"`
	Deliveries     []WorkspaceAlertDelivery `bson:"deliveries" json:"deliveries"`
	Receipts       []WorkspaceAlertReceipt  `bson:"alert_receipts" json:"-"`
}
type WorkspaceAlertDelivery struct {
	AttemptToken    string             `bson:"attempt_token,omitempty" json:"-"`
	ChannelID       primitive.ObjectID `bson:"channel_id" json:"channelId"`
	ChannelRevision int64              `bson:"channel_revision" json:"channelRevision"`
	Status          string             `bson:"status" json:"status"` // pending, unknown, succeeded, failed, unavailable
	Reason          string             `bson:"reason,omitempty" json:"reason,omitempty"`
	AttemptedAt     *time.Time         `bson:"attempted_at,omitempty" json:"attemptedAt,omitempty"`
}
