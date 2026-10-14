package services

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/utils/config"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func inboxTestKey(t *testing.T) {
	t.Helper()
	old := config.GetJWTSecret()
	viper.Set("JWT_SECRET", "test-only-inbox-snapshot-secret-opaque")
	t.Cleanup(func() { viper.Set("JWT_SECRET", old) })
}

func TestWorkspaceInboxSnapshotTokenAuthenticationPurposeAndExpiry(t *testing.T) {
	inboxTestKey(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	claim := inboxSnapshot{Version: 1, Kind: "all", Binding: importHash("binding"), Population: importHash("population"), Cutoff: now.UnixMilli(), Expires: now.Add(inboxSnapshotLifetime).UnixMilli(), Limit: 25}
	token, err := encodeInboxSnapshot(claim)
	require.NoError(t, err)
	require.LessOrEqual(t, len(token), 1024)
	decoded, err := decodeInboxSnapshot(token, "all", now.Add(time.Second))
	require.NoError(t, err)
	require.Equal(t, claim, decoded)
	_, err = decodeInboxSnapshot(token, "page", now.Add(time.Second))
	require.ErrorIs(t, err, ErrWorkspaceInboxInvalid)
	_, err = decodeInboxSnapshot(token, "all", now.Add(inboxSnapshotLifetime))
	require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict)
	_, err = decodeInboxSnapshot(token, "all", now.Add(-time.Millisecond))
	require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict)
	parts := strings.Split(token, ".")
	parts[0] = "A" + parts[0][1:]
	_, err = decodeInboxSnapshot(strings.Join(parts, "."), "all", now)
	require.ErrorIs(t, err, ErrWorkspaceInboxInvalid)
	_, err = decodeInboxSnapshot(strings.Repeat("x", 1025), "all", now)
	require.ErrorIs(t, err, ErrWorkspaceInboxInvalid)
	viper.Set("JWT_SECRET", "another-test-key")
	_, err = decodeInboxSnapshot(token, "all", now)
	require.ErrorIs(t, err, ErrWorkspaceInboxInvalid)
	viper.Set("JWT_SECRET", "")
	_, err = encodeInboxSnapshot(claim)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable)
}

func TestWorkspaceInboxPositiveFactProjectionRejectsCrossSourceAndUnsafeFacts(t *testing.T) {
	rule, object, at := workspaceAlertFactFixture()
	event, match, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	require.True(t, match)
	event.FiredAt = at
	item, err := inboxItem(event, rule, false)
	require.NoError(t, err)
	require.Equal(t, event.ID, item.ID)
	require.Equal(t, "Failed", item.Phase)
	encoded, err := json.Marshal(item)
	require.NoError(t, err)
	for _, forbidden := range []string{"source-secret", "@everyone", "ruleName", "deliveries", "acknowledged", "link", "title", "message", "receipts"} {
		require.NotContains(t, string(encoded), forbidden)
	}
	for _, mutate := range []func(*models.WorkspaceAlertEvent){
		func(row *models.WorkspaceAlertEvent) { row.ID = primitive.NewObjectID() },
		func(row *models.WorkspaceAlertEvent) { row.EnvironmentID = primitive.NewObjectID() },
		func(row *models.WorkspaceAlertEvent) { row.UserID = primitive.NewObjectID() },
		func(row *models.WorkspaceAlertEvent) { row.Phase = "Unknown" },
		func(row *models.WorkspaceAlertEvent) { row.FailedCount = 1 },
		func(row *models.WorkspaceAlertEvent) { row.RuleRevision = 2 },
		func(row *models.WorkspaceAlertEvent) { row.ObservedAt = at.Add(time.Second) },
	} {
		invalid := event
		mutate(&invalid)
		_, err := inboxItem(invalid, rule, false)
		require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable)
	}
	rule.Condition, object.GroupVersion, object.Resource = "job_failed", "batch/v1", "jobs"
	object.Fields = map[string]any{"failed": int64(2)}
	job, match, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	require.True(t, match)
	job.FiredAt = at
	item, err = inboxItem(job, rule, true)
	require.NoError(t, err)
	require.True(t, item.Read)
	require.Equal(t, int64(2), item.FailedCount)
	job.Phase = "arbitrary-source-string"
	_, err = inboxItem(job, rule, true)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable)
}

func TestWorkspaceInboxSnapshotBindingIncludesPersonalAndCurrentPolicy(t *testing.T) {
	access := importTestAccess{w: primitive.NewObjectID(), u: primitive.NewObjectID(), role: models.MembershipRoleViewer}
	membership := models.Membership{ID: primitive.NewObjectID(), Role: access.role}
	state := models.WorkspaceInboxState{Revision: 4}
	selection := WorkspaceInboxSelection{Limit: 25}
	first := inboxSnapshotBinding(access, membership, state, selection)
	changes := []string{}
	other := access
	other.u = primitive.NewObjectID()
	changes = append(changes, inboxSnapshotBinding(other, membership, state, selection))
	other = access
	other.w = primitive.NewObjectID()
	changes = append(changes, inboxSnapshotBinding(other, membership, state, selection))
	state.Revision++
	changes = append(changes, inboxSnapshotBinding(access, membership, state, selection))
	state.Revision--
	membership.AccessScopeRevision++
	changes = append(changes, inboxSnapshotBinding(access, membership, state, selection))
	membership.AccessScopeRevision--
	membership.AccessScope = &models.ResourceAccessScope{}
	changes = append(changes, inboxSnapshotBinding(access, membership, state, selection))
	membership.AccessScope = nil
	selection.Limit = 5
	changes = append(changes, inboxSnapshotBinding(access, membership, state, selection))
	for _, changed := range changes {
		require.NotEqual(t, first, changed)
	}
}
