package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// AuditEvent deliberately has no extensible metadata: customer payloads cannot enter it.
type AuditEvent struct {
	RequestID    string             `bson:"request_id" json:"requestId"`
	ID           primitive.ObjectID `bson:"_id" json:"id"`
	WorkspaceID  primitive.ObjectID `bson:"workspace_id" json:"workspaceId"`
	ActorType    string             `bson:"actor_type" json:"actorType"`
	ResourceType string             `bson:"resource_type" json:"resourceType"`
	ActorID      primitive.ObjectID `bson:"actor_id" json:"actorId"`
	TokenID      primitive.ObjectID `bson:"token_id,omitempty" json:"tokenId,omitempty"`
	OperationID  primitive.ObjectID `bson:"operation_id" json:"operationId"`
	ResourceID   primitive.ObjectID `bson:"resource_id,omitempty" json:"resourceId,omitempty"`
	Action       string             `bson:"action" json:"action"`
	Outcome      string             `bson:"outcome" json:"outcome"`
	CreatedAt    time.Time          `bson:"created_at" json:"createdAt"`
}

type AuditQuery struct {
	ActorType    string
	ResourceType string
	ResourceID   primitive.ObjectID
	Limit        int
	Cursor       string
	Action       string
	Outcome      string
	ActorID      primitive.ObjectID
	From         time.Time
	To           time.Time
}

type AuditEventListResponse struct {
	Items    []AuditEvent `json:"items"`
	PageInfo PageInfo     `json:"pageInfo"`
}

func ValidAuditAction(action string) bool {
	switch action {
	case "workspace_usage.read":
		return true
	case "agent_rollout.read":
		return true
	case "direct_cluster.created", "direct_cluster.updated", "direct_cluster.rotated", "direct_cluster.revoked", "direct_cluster.migrated", "direct_cluster.legacy_archived", "direct_cluster.inventory_read":
		return true
	case "inbox.follow_changed", "inbox.read", "inbox.mark_all_read", "inbox.paused", "inbox.legacy_archived":
		return true
	case "alert_rule.created", "alert_rule.updated", "alert_rule.archived", "alert_rule.migrated", "alert_event.fired", "alert_event.acknowledged", "alert_event.resolved", "alert_event.delivery_attempted", "alert_event.delivery_completed":
		return true
	case "import.created", "import.migrated", "import.cancelled", "import.draft_created":
		return true
	case "extension.updated", "extension.migrated":
		return true
	case "build.created", "build.cancelled", "build.publication_retried":
		return true
	case "application.context_read", "application.explained", "application.diagnosed":
		return true
	case "registry.credentials_read", "registry.legacy_read", "registry.legacy_archived", "registry.created", "registry.updated", "registry.revoked", "registry.tested", "registry.migrated":
		return true
	case "notification_channel.credentials_read", "notification_channel.legacy_read", "notification_channel.legacy_archived", "notification_channel.created", "notification_channel.updated", "notification_channel.revoked", "notification_channel.tested", "notification_channel.migrated":
		return true
	case "workflow.definitions_read", "workflow.history_read", "workflow.legacy_read", "workflow.legacy_archived", "workflow.created", "workflow.updated", "workflow.saved", "workflow.deleted", "workflow.cloned", "workflow.status_updated", "workflow.migrated", "workflow.version_created", "workflow.version_updated", "workflow.version_restored":
		return true
	case "workspace.created", "workspace.updated", "membership.created", "membership.updated", "membership.access_scope_updated", "membership.removed", "environment.created", "environment.updated", "application.created", "application.updated", "application.archived", "artifact.created", "release.created", "plan.created", "approval.requested", "approval.decided", "api_token.created", "api_token.rotated", "api_token.revoked", "api_token.authenticated", "integration.created", "integration.updated", "integration.tested", "integration.revoked", "agent_registration.created", "agent_registration.revoked", "agent_cost.requested", "agent_event.read", "agent_log.read", "agent_event.recorded", "agent_log.recorded":
		return true
	}
	return false
}
func ValidAuditOutcome(outcome string) bool {
	return outcome == "attempted" || outcome == "succeeded" || outcome == "failed"
}

func ValidAuditActorType(value string) bool {
	return value == "human" || value == "api-token" || value == "agent"
}
func ValidAuditResourceType(value string) bool {
	switch value {
	case "workspace_usage":
		return true
	case "agent_rollout":
		return true
	case "direct_cluster":
		return true
	case "inbox":
		return true
	case "alert_rule", "alert_event":
		return true
	case "import", "extension", "registry", "build":
		return true
	case "notification_channel":
		return true
	case "workflow":
		return true
	case "workspace", "membership", "environment", "application", "artifact", "release", "plan", "approval", "api_token", "integration", "agent_registration", "agent_cost", "agent_event", "agent_log":
		return true
	}
	return false
}
