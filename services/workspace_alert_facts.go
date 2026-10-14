package services

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/apimachinery/pkg/util/validation"
)

var errWorkspaceAlertObservation = errors.New("alert observation is incomplete")

// Failure facts are a closed contract. Even an old or malicious Agent cannot
// turn arbitrary fields, annotations or status messages into an alert payload.
func workspaceAlertFailureFact(rule models.WorkspaceAlertRule, object models.AgentObservedObject, receivedAt time.Time) (models.WorkspaceAlertEvent, bool, error) {
	out := models.WorkspaceAlertEvent{}
	var phase string
	var failed int64
	switch rule.Condition {
	case "pod_failed":
		if object.GroupVersion != "v1" || object.Resource != "pods" {
			return out, false, nil
		}
		phase, _ = object.Fields["phase"].(string)
		if !observationContains([]string{"Pending", "Running", "Succeeded", "Failed", "Unknown"}, phase) {
			return out, false, errWorkspaceAlertObservation
		}
		if phase != "Failed" {
			return out, false, nil
		}
	case "job_failed":
		if object.GroupVersion != "batch/v1" || object.Resource != "jobs" {
			return out, false, nil
		}
		var valid bool
		value, present := object.Fields["failed"]
		if !present {
			// Kubernetes omits a zero status.failed counter; the Agent's
			// positive summary allowlist preserves that omission.
			return out, false, nil
		}
		failed, valid = workspaceAlertCounter(value)
		if !valid {
			return out, false, errWorkspaceAlertObservation
		}
		if failed == 0 {
			return out, false, nil
		}
	default:
		return out, false, errWorkspaceAlertObservation
	}
	uid, err := uuid.Parse(object.UID)
	if err != nil || uid == uuid.Nil || uid.String() != object.UID || object.Namespace != rule.Namespace || len(validation.IsDNS1123Label(object.Namespace)) != 0 || len(validation.IsDNS1123Subdomain(object.Name)) != 0 || object.ObservedAt.IsZero() || receivedAt.IsZero() || object.ObservedAt.After(receivedAt) {
		return out, false, errWorkspaceAlertObservation
	}
	// Rule source identity never changes. Keeping the revision out of this key
	// means rename, severity edits and disable/enable never rearm a terminal UID.
	digest := sha256.Sum256([]byte("workspace-alert:v1:" + rule.ID.Hex() + ":" + object.UID))
	var id primitive.ObjectID
	copy(id[:], digest[:12])
	out = models.WorkspaceAlertEvent{ID: id, WorkspaceID: rule.WorkspaceID, EnvironmentID: rule.EnvironmentID, RegistrationID: rule.RegistrationID, RuleID: rule.ID, RuleRevision: rule.Revision, UserID: rule.UserID, Namespace: rule.Namespace, Condition: rule.Condition, RuleName: rule.Name, Severity: rule.Severity, ObjectUID: object.UID, ObjectName: object.Name, GroupVersion: object.GroupVersion, Resource: object.Resource, Phase: phase, FailedCount: failed, ObservedAt: object.ObservedAt, ReceivedAt: receivedAt, Status: models.AlertEventFiring, Revision: 1, Receipts: []models.WorkspaceAlertReceipt{}, Deliveries: []models.WorkspaceAlertDelivery{}}
	for _, channel := range rule.Channels {
		out.Deliveries = append(out.Deliveries, models.WorkspaceAlertDelivery{ChannelID: channel.ID, ChannelRevision: channel.Revision, Status: "pending"})
	}
	return out, true, nil
}

func workspaceAlertCounter(value any) (int64, bool) {
	switch n := value.(type) {
	case int:
		return int64(n), n >= 0 && int64(n) <= math.MaxInt32
	case int32:
		return int64(n), n >= 0 && int64(n) <= math.MaxInt32
	case int64:
		return n, n >= 0 && n <= math.MaxInt32
	case float64:
		if n >= 0 && n <= float64(math.MaxInt32) && n == math.Trunc(n) {
			return int64(n), true
		}
	case json.Number:
		number, err := n.Int64()
		return number, err == nil && number >= 0 && number <= math.MaxInt32
	}
	return 0, false
}

// Existing channel adapters receive only regenerated facts. Rule descriptions,
// custom names and source-controlled free-form strings never reach templates.
func workspaceAlertNotification(event models.WorkspaceAlertEvent) (*models.AlertEvent, error) {
	if event.ID.IsZero() || event.RuleID.IsZero() || event.WorkspaceID.IsZero() || event.EnvironmentID.IsZero() || event.RegistrationID.IsZero() || event.FiredAt.IsZero() || !workspaceAlertSeverity(event.Severity) {
		return nil, errWorkspaceAlertObservation
	}
	rule := models.WorkspaceAlertRule{ID: event.RuleID, WorkspaceID: event.WorkspaceID, EnvironmentID: event.EnvironmentID, RegistrationID: event.RegistrationID, UserID: event.UserID, Namespace: event.Namespace, Condition: event.Condition}
	object := models.AgentObservedObject{GroupVersion: event.GroupVersion, Resource: event.Resource, Namespace: event.Namespace, Name: event.ObjectName, UID: event.ObjectUID, ObservedAt: event.ObservedAt, Fields: map[string]any{"phase": event.Phase, "failed": event.FailedCount}}
	fact, matched, err := workspaceAlertFailureFact(rule, object, event.ReceivedAt)
	if err != nil || !matched || fact.ID != event.ID {
		return nil, errWorkspaceAlertObservation
	}
	name, message := "Observed Pod failure", "An observed Pod has phase Failed."
	if event.Condition == "job_failed" {
		name, message = "Observed Job failure", "An observed Job has failed Pods."
	}
	details := map[string]interface{}{"workspaceId": event.WorkspaceID.Hex(), "environmentId": event.EnvironmentID.Hex(), "registrationId": event.RegistrationID.Hex(), "namespace": event.Namespace, "groupVersion": event.GroupVersion, "resource": event.Resource, "objectName": event.ObjectName, "objectUid": event.ObjectUID, "observedAt": event.ObservedAt.UTC().Format(time.RFC3339Nano)}
	if event.Condition == "pod_failed" {
		details["phase"] = "Failed"
	} else {
		details["failedCount"] = event.FailedCount
	}
	return &models.AlertEvent{ID: event.ID, RuleID: event.RuleID, RuleType: models.AlertRuleTypeResource, Status: models.AlertEventFiring, Severity: event.Severity, RuleName: name, Message: message, Details: details, ResourceName: event.ObjectName, ResourceType: event.Resource, FiredAt: event.FiredAt}, nil
}

func workspaceAlertSeverity(severity models.AlertSeverity) bool {
	return severity == models.AlertSeverityInfo || severity == models.AlertSeverityWarning || severity == models.AlertSeverityCritical
}
