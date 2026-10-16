package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// SecurityAuditEvent is separate from workspace evidence. It intentionally has
// no customer-controlled text, credential, address, provider, or metadata field.
type SecurityAuditEvent struct {
	ID          primitive.ObjectID `bson:"_id" json:"id"`
	OperationID primitive.ObjectID `bson:"operation_id" json:"operationId"`
	RequestID   string             `bson:"request_id" json:"requestId"`
	ActorType   string             `bson:"actor_type" json:"actorType"`
	ActorID     primitive.ObjectID `bson:"actor_id,omitempty" json:"actorId,omitzero"`
	SubjectID   primitive.ObjectID `bson:"subject_id,omitempty" json:"subjectId,omitzero"`
	Action      string             `bson:"action" json:"action"`
	Outcome     string             `bson:"outcome" json:"outcome"`
	Reason      string             `bson:"reason" json:"reason"`
	CreatedAt   time.Time          `bson:"created_at" json:"createdAt"`
	ExpiresAt   time.Time          `bson:"expires_at" json:"expiresAt"`
	Phase       string             `bson:"phase" json:"-"`
}

const SecurityAuditRetention = 90 * 24 * time.Hour

type SecurityAuditQuery struct {
	Limit   int
	Cursor  string
	Action  string
	Outcome string
	From    time.Time
	To      time.Time
}

type SecurityAuditListResponse struct {
	Items    []SecurityAuditEvent `json:"items"`
	PageInfo PageInfo             `json:"pageInfo"`
}

func ValidSecurityAuditAction(action string) bool {
	switch action {
	case "account.registered", "account.password_login", "account.token_refreshed",
		"account.oauth_authorized", "account.oauth_callback", "account.oauth_exchanged",
		"account.profile_read", "account.profile_updated", "account.password_changed",
		"account.security_events_read", "platform.invite_read", "platform.invite_rotated",
		"platform.invite_policy_read", "platform.invite_policy_updated", "platform.security_events_read":
		return true
	}
	return false
}

func ValidSecurityAuditReason(outcome, reason string) bool {
	switch outcome {
	case "attempted":
		return reason == "started"
	case "succeeded":
		return reason == "completed"
	case "failed":
		return reason == "rejected" || reason == "invalid_request" || reason == "unavailable" || reason == "denied"
	}
	return false
}
