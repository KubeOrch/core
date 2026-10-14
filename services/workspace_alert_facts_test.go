package services

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func workspaceAlertFactFixture() (models.WorkspaceAlertRule, models.AgentObservedObject, time.Time) {
	at := time.Now().UTC().Truncate(time.Millisecond)
	rule := models.WorkspaceAlertRule{ID: primitive.NewObjectID(), WorkspaceID: primitive.NewObjectID(), EnvironmentID: primitive.NewObjectID(), RegistrationID: primitive.NewObjectID(), UserID: primitive.NewObjectID(), Namespace: "fixture", Condition: "pod_failed", Name: "<b>@everyone creator text</b>", Severity: models.AlertSeverityWarning, Revision: 1}
	object := models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: rule.Namespace, Name: "failed-pod", UID: uuid.NewString(), ObservedAt: at, Fields: map[string]any{"phase": "Failed", "message": "Bearer source-secret", "reason": "<script>source-secret</script>", "spec": map[string]any{"env": "source-secret"}}, Labels: map[string]string{"app": "source-secret"}, Annotations: map[string]string{"kubeorch.io/application-id": "source-secret"}}
	return rule, object, at
}

func TestWorkspaceAlertClosedFactsAndStableTerminalOccurrence(t *testing.T) {
	rule, object, at := workspaceAlertFactFixture()
	first, match, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	require.True(t, match)
	require.Equal(t, "Failed", first.Phase)
	rule.Name = "renamed"
	rule.Revision = 20
	rule.Severity = models.AlertSeverityCritical
	again, match, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	require.True(t, match)
	require.Equal(t, first.ID, again.ID, "rule edits must not rearm a terminal UID")
	object.UID = uuid.NewString()
	next, match, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	require.True(t, match)
	require.NotEqual(t, first.ID, next.ID)
	first.FiredAt = at
	notification, err := workspaceAlertNotification(first)
	require.NoError(t, err)
	encoded, err := json.Marshal(notification)
	require.NoError(t, err)
	for _, forbidden := range []string{"source-secret", "@everyone", "<b>", "<script>", "annotations", "labels", "spec", "reason"} {
		require.NotContains(t, string(encoded), forbidden)
	}
	require.Equal(t, "Observed Pod failure", notification.RuleName)
	require.Equal(t, first.ID, notification.ID)
}

func TestWorkspaceAlertRejectsUnstableOrUntrustedIdentity(t *testing.T) {
	rule, object, at := workspaceAlertFactFixture()
	for _, mutate := range []func(*models.AgentObservedObject){
		func(o *models.AgentObservedObject) { o.UID = "" },
		func(o *models.AgentObservedObject) { o.UID = "<b>untrusted</b>" },
		func(o *models.AgentObservedObject) { o.UID = uuid.Nil.String() },
		func(o *models.AgentObservedObject) { o.Name = "<b>secret</b>" },
		func(o *models.AgentObservedObject) { o.Namespace = "other" },
		func(o *models.AgentObservedObject) { o.ObservedAt = at.Add(time.Second) },
		func(o *models.AgentObservedObject) { o.ObservedAt = time.Time{} },
		func(o *models.AgentObservedObject) { o.Fields = map[string]any{"phase": "Failed\nsecret"} },
	} {
		candidate := object
		mutate(&candidate)
		_, match, err := workspaceAlertFailureFact(rule, candidate, at)
		require.ErrorIs(t, err, errWorkspaceAlertObservation)
		require.False(t, match)
	}
	for _, phase := range []string{"Pending", "Running", "Succeeded", "Unknown"} {
		candidate := object
		candidate.Fields = map[string]any{"phase": phase}
		_, match, err := workspaceAlertFailureFact(rule, candidate, at)
		require.NoError(t, err)
		require.False(t, match)
	}
	// A watched resource can remain unchanged for hours. Source projection
	// freshness is evaluated separately; an old object timestamp is not a fault.
	object.ObservedAt = at.Add(-24 * time.Hour)
	_, match, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	require.True(t, match)
}

func TestWorkspaceAlertJobCounterIsFiniteAndResourceSpecific(t *testing.T) {
	rule, object, at := workspaceAlertFactFixture()
	rule.Condition = "job_failed"
	object.GroupVersion = "batch/v1"
	object.Resource = "jobs"
	for _, value := range []any{int(1), int32(2), int64(3), float64(4), json.Number("5"), int64(math.MaxInt32), float64(math.MaxInt32)} {
		object.Fields = map[string]any{"failed": value}
		fact, match, err := workspaceAlertFailureFact(rule, object, at)
		require.NoError(t, err)
		require.True(t, match)
		require.Positive(t, fact.FailedCount)
	}
	for _, value := range []any{nil, "3", int64(-1), float64(-1), float64(0.5), math.NaN(), math.Inf(1), float64(math.MaxInt64), int64(math.MaxInt32) + 1, float64(math.MaxInt32) + 1, json.Number("2147483648")} {
		object.Fields = map[string]any{"failed": value}
		_, match, err := workspaceAlertFailureFact(rule, object, at)
		require.ErrorIs(t, err, errWorkspaceAlertObservation)
		require.False(t, match)
	}
	for _, fields := range []map[string]any{{}, {"failed": int64(0)}} {
		object.Fields = fields
		_, match, err := workspaceAlertFailureFact(rule, object, at)
		require.NoError(t, err)
		require.False(t, match)
	}
	object.Resource = "cronjobs"
	object.Fields = map[string]any{"failed": int64(3)}
	_, match, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	require.False(t, match)
}

func TestWorkspaceAlertNotificationRejectsTamperedEvidence(t *testing.T) {
	rule, object, at := workspaceAlertFactFixture()
	event, _, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	event.FiredAt = at
	for _, mutate := range []func(*models.WorkspaceAlertEvent){
		func(e *models.WorkspaceAlertEvent) { e.ID = primitive.NewObjectID() },
		func(e *models.WorkspaceAlertEvent) { e.Condition = "other" },
		func(e *models.WorkspaceAlertEvent) { e.Severity = "secret\n" },
		func(e *models.WorkspaceAlertEvent) { e.ObjectName = "<script>" },
		func(e *models.WorkspaceAlertEvent) { e.WorkspaceID = primitive.NilObjectID },
	} {
		candidate := event
		mutate(&candidate)
		_, err := workspaceAlertNotification(candidate)
		require.ErrorIs(t, err, errWorkspaceAlertObservation)
	}
}

func TestWorkspaceAlertClaimMustProvePermanentConsumptionBeforeHTTP(t *testing.T) {
	rule, object, at := workspaceAlertFactFixture()
	rule.EvaluationToken = uuid.NewString()
	rule.Channels = []models.WorkspaceAlertChannelRef{{ID: primitive.NewObjectID(), Revision: 1}}
	event, _, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	event.FiredAt = at
	claimed := event
	claimed.Deliveries = []models.WorkspaceAlertDelivery{{ChannelID: rule.Channels[0].ID, ChannelRevision: 1, Status: "unknown", Reason: "attempt_outcome_unknown", AttemptToken: rule.EvaluationToken, AttemptedAt: &at}}
	require.True(t, workspaceAlertClaimProvesAttempt(claimed, event, rule, 0))
	for _, mutate := range []func(*models.WorkspaceAlertEvent){
		func(e *models.WorkspaceAlertEvent) { e.ID = primitive.NewObjectID() },
		func(e *models.WorkspaceAlertEvent) { e.WorkspaceID = primitive.NewObjectID() },
		func(e *models.WorkspaceAlertEvent) { e.RuleID = primitive.NewObjectID() },
		func(e *models.WorkspaceAlertEvent) { e.Deliveries[0].Status = "pending" },
		func(e *models.WorkspaceAlertEvent) { e.Deliveries[0].ChannelRevision = 2 },
		func(e *models.WorkspaceAlertEvent) { e.Deliveries[0].AttemptToken = "other-worker" },
		func(e *models.WorkspaceAlertEvent) { e.Deliveries[0].AttemptedAt = nil },
		func(e *models.WorkspaceAlertEvent) { zero := time.Time{}; e.Deliveries[0].AttemptedAt = &zero },
	} {
		candidate := claimed
		candidate.Deliveries = append([]models.WorkspaceAlertDelivery{}, claimed.Deliveries...)
		mutate(&candidate)
		require.False(t, workspaceAlertClaimProvesAttempt(candidate, event, rule, 0))
	}
}
