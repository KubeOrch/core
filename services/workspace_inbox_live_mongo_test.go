package services

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type inboxLiveFixture struct {
	service *WorkspaceInboxService
	db      *mongo.Database
	access  importTestAccess
	member  *extensionTestMemberships
	rule    models.WorkspaceAlertRule
	state   models.WorkspaceInboxState
	at      time.Time
}

func workspaceInboxLiveFixture(t *testing.T) inboxLiveFixture {
	t.Helper()
	inboxTestKey(t)
	uri := os.Getenv("INBOX_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set INBOX_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(t.Context(), nil))
	db := client.Database("inbox_test_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	rule, _, at := workspaceAlertFactFixture()
	rule.Name, rule.Description, rule.Enabled, rule.SchemaVersion = "Creator-controlled text excluded", "Source secret excluded", true, 1
	rule.CreatedAt, rule.UpdatedAt, rule.EvaluationStatus = at, at, "pending"
	rule.Channels = []models.WorkspaceAlertChannelRef{}
	rule.Receipts = []models.WorkspaceAlertReceipt{{Key: importHash("rule-key"), Digest: importHash("rule-body"), ActorID: rule.UserID, Operation: "create", Revision: 1}}
	access := importTestAccess{w: rule.WorkspaceID, u: primitive.NewObjectID(), role: models.MembershipRoleViewer}
	member := &extensionTestMemberships{memberships: map[ExtensionScope]models.Membership{{access.w, access.u}: {ID: primitive.NewObjectID(), WorkspaceID: access.w, UserID: access.u, Role: access.role, Status: models.MembershipStatusActive}}, busy: map[primitive.ObjectID]primitive.ObjectID{}}
	jobs := repositories.NewWorkspaceAlertRepository(t.Context(), db)
	require.True(t, jobs.Ready())
	require.NoError(t, jobs.Insert(t.Context(), rule))
	inbox := repositories.NewWorkspaceInboxRepository(t.Context(), db)
	require.True(t, inbox.Ready())
	state := repositories.EmptyWorkspaceInboxState(access.w, access.u)
	state.Revision, state.CreatedAt, state.UpdatedAt = 1, at.Add(-time.Minute), at.Add(-time.Minute)
	state.Follows = []models.WorkspaceInboxFollow{{RuleID: rule.ID, EnvironmentID: rule.EnvironmentID, RegistrationID: rule.RegistrationID, Namespace: rule.Namespace, Condition: rule.Condition, Enabled: true, StartedAt: at.Add(-time.Minute)}}
	state.Receipts = []models.WorkspaceInboxReceipt{{Key: importHash("follow-key"), Digest: importHash("follow-body"), ActorID: access.u, Operation: "follow", Revision: 1}}
	require.NoError(t, inbox.SaveState(t.Context(), state, 0))
	service := &WorkspaceInboxService{State: inbox, Alerts: &WorkspaceAlertService{Jobs: jobs, Memberships: member, Environments: alertWorkerEnvironment{models.Environment{ID: rule.EnvironmentID, WorkspaceID: rule.WorkspaceID}}, Agents: repositories.NewAgentRegistrationRepositoryWithDatabase(db)}}
	return inboxLiveFixture{service, db, access, member, rule, state, at}
}

func (f inboxLiveFixture) event(t *testing.T, fired time.Time) models.WorkspaceAlertEvent {
	t.Helper()
	object := models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: f.rule.Namespace, Name: "failed-pod", UID: uuid.NewString(), ObservedAt: fired, Fields: map[string]any{"phase": "Failed"}}
	event, match, err := workspaceAlertFailureFact(f.rule, object, fired)
	require.NoError(t, err)
	require.True(t, match)
	event.FiredAt = fired
	_, err = f.db.Collection("workspace_alert_events").InsertOne(t.Context(), event)
	require.NoError(t, err)
	return event
}

func TestWorkspaceInboxMongoCrossCoreSnapshotsNoBackfillAndLateInsert(t *testing.T) {
	f := workspaceInboxLiveFixture(t)
	before := f.event(t, f.at.Add(-2*time.Minute))
	first := f.event(t, f.at.Add(-20*time.Second))
	second := f.event(t, f.at.Add(-10*time.Second))
	selection := WorkspaceInboxSelection{Limit: 1}
	page, err := f.service.Snapshot(t.Context(), f.access, selection)
	require.NoError(t, err)
	require.Equal(t, 2, page.Total)
	require.Equal(t, 2, page.UnreadCount)
	require.Equal(t, second.ID, page.Items[0].ID)
	require.True(t, page.PageInfo.HasMore)
	other := *f.service
	other.State = repositories.NewWorkspaceInboxRepository(t.Context(), f.db)
	otherAlerts := *f.service.Alerts
	otherAlerts.Jobs = repositories.NewWorkspaceAlertRepository(t.Context(), f.db)
	other.Alerts = &otherAlerts
	selection.Cursor = *page.PageInfo.NextCursor
	continued, err := other.Snapshot(t.Context(), f.access, selection)
	require.NoError(t, err)
	require.Equal(t, first.ID, continued.Items[0].ID)
	ids, err := other.MarkAllIDs(t.Context(), f.access, f.state, page.MarkAllToken)
	require.NoError(t, err)
	require.ElementsMatch(t, []primitive.ObjectID{first.ID, second.ID}, ids)
	_, err = other.Item(t.Context(), f.access, before.ID)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxNotFound)
	serverNow, err := f.service.State.ServerTime(t.Context())
	require.NoError(t, err)
	claim, err := decodeInboxSnapshot(page.MarkAllToken, "all", serverNow)
	require.NoError(t, err)
	postCutoff := f.event(t, time.UnixMilli(claim.Cutoff).Add(time.Millisecond))
	ids, err = other.MarkAllIDs(t.Context(), f.access, f.state, page.MarkAllToken)
	require.NoError(t, err)
	require.NotContains(t, ids, postCutoff.ID, "a post-cutoff occurrence must remain unread")
	late := f.event(t, f.at.Add(-15*time.Second))
	_, err = other.MarkAllIDs(t.Context(), f.access, f.state, page.MarkAllToken)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict, "new pre-cutoff occurrence was not in the original population")
	_, err = other.Snapshot(t.Context(), f.access, selection)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict)
	selection.Cursor = ""
	fresh, err := other.Snapshot(t.Context(), f.access, selection)
	require.NoError(t, err)
	require.Equal(t, 4, fresh.Total)
	require.NotEqual(t, late.ID, before.ID)
}

func TestWorkspaceInboxMongoPermanentOccurrenceBoundsFailClosed(t *testing.T) {
	f := workspaceInboxLiveFixture(t)
	for range 128 {
		f.event(t, f.at.Add(-time.Second))
	}
	page, err := f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 128, page.Total)
	require.Equal(t, 128, page.UnreadCount)
	f.event(t, f.at.Add(-time.Second))
	_, err = f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 100})
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable, "overflow must never look like an empty/healthy inbox")
	_, err = f.db.Collection("workspace_alert_events").DeleteMany(t.Context(), bson.M{})
	require.NoError(t, err)
	rows := make([]any, 0, models.WorkspaceInboxReadLimit+1)
	for range models.WorkspaceInboxReadLimit + 1 {
		rows = append(rows, bson.M{"_id": primitive.NewObjectID(), "workspace_id": f.access.w, "rule_id": f.rule.ID, "object_uid": uuid.NewString(), "fired_at": f.at.Add(-time.Second)})
	}
	_, err = f.db.Collection("workspace_alert_events").InsertMany(t.Context(), rows)
	require.NoError(t, err)
	_, err = f.service.Alerts.Jobs.InboxEvents(t.Context(), f.access.w, f.state.Follows, f.at)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable, "repository scan stops at4096 plus one overflow sentinel")
}

func TestWorkspaceInboxMongoPersonalStateCurrentGrantsAndHistoricalSource(t *testing.T) {
	f := workspaceInboxLiveFixture(t)
	event := f.event(t, f.at.Add(-time.Second))
	page, err := f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 25})
	require.NoError(t, err)
	require.Equal(t, 1, page.UnreadCount)
	foreign := f.access
	foreign.u = primitive.NewObjectID()
	f.member.memberships[ExtensionScope{foreign.w, foreign.u}] = models.Membership{ID: primitive.NewObjectID(), WorkspaceID: foreign.w, UserID: foreign.u, Role: foreign.role, Status: models.MembershipStatusActive}
	other, err := f.service.Snapshot(t.Context(), foreign, WorkspaceInboxSelection{Limit: 25})
	require.NoError(t, err)
	require.Empty(t, other.Items)
	_, err = f.service.MarkAllIDs(t.Context(), foreign, repositories.EmptyWorkspaceInboxState(foreign.w, foreign.u), page.MarkAllToken)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict)
	_, err = f.db.Collection("alert_rules").UpdateOne(t.Context(), bson.M{"_id": f.rule.ID}, bson.M{"$set": bson.M{"enabled": false, "evaluation_status": "disabled", "archived_at": f.at}})
	require.NoError(t, err)
	_, err = f.db.Collection("agent_registrations").InsertOne(t.Context(), bson.M{"_id": f.rule.RegistrationID, "revoked_at": f.at, "status": "revoked"})
	require.NoError(t, err)
	item, err := f.service.Item(t.Context(), f.access, event.ID)
	require.NoError(t, err, "legitimate history remains after archive and Agent revoke")
	require.False(t, item.Read)
	changed := f.state
	changed.ReadEventIDs = []primitive.ObjectID{event.ID}
	changed.Revision++
	changed.Receipts = append(changed.Receipts, models.WorkspaceInboxReceipt{Key: importHash("read-key"), Digest: importHash("read-body"), ActorID: f.access.u, Operation: "read", Revision: changed.Revision})
	require.NoError(t, f.service.State.SaveState(t.Context(), changed, f.state.Revision))
	read, err := f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 25})
	require.NoError(t, err)
	require.Zero(t, read.UnreadCount)
	require.True(t, read.Items[0].Read)
	_, err = f.service.MarkAllIDs(t.Context(), f.access, changed, page.MarkAllToken)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict)
	member := f.member.memberships[ExtensionScope{f.access.w, f.access.u}]
	member.AccessScope, member.AccessScopeRevision = &models.ResourceAccessScope{}, 1
	f.member.memberships[ExtensionScope{f.access.w, f.access.u}] = member
	_, err = f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 25})
	require.ErrorIs(t, err, ErrWorkspaceInboxAuthorization, "stale authorization cannot return queued data")
	current := f.access
	current.scope, current.rev = member.AccessScope, member.AccessScopeRevision
	denied, err := f.service.Snapshot(t.Context(), current, WorkspaceInboxSelection{Limit: 25})
	require.NoError(t, err)
	require.Zero(t, denied.Total)
	require.Zero(t, denied.UnreadCount)
	_, err = f.service.Item(t.Context(), current, event.ID)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxNotFound)
}

func TestWorkspaceInboxMongoProjectionQuarantinesMalformedAndOversizedSource(t *testing.T) {
	f := workspaceInboxLiveFixture(t)
	event := f.event(t, f.at.Add(-time.Second))
	_, err := f.db.Collection("workspace_alert_events").UpdateOne(t.Context(), bson.M{"_id": event.ID}, bson.M{"$set": bson.M{"rule_name": "raw custom source name", "details": bson.M{"secret": "never-load-source-secret"}, "deliveries": bson.A{bson.M{"credential": "never-load-channel-secret"}}}})
	require.NoError(t, err)
	projection, err := f.service.Alerts.Jobs.InboxEvents(t.Context(), f.access.w, f.state.Follows, f.at)
	require.NoError(t, err)
	require.Empty(t, projection[0].RuleName)
	require.Nil(t, projection[0].Deliveries)
	require.Nil(t, projection[0].Receipts)
	page, err := f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 25})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	_, err = f.db.Collection("workspace_alert_events").UpdateOne(t.Context(), bson.M{"_id": event.ID}, bson.M{"$unset": bson.M{"fired_at": ""}})
	require.NoError(t, err)
	_, err = f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 25})
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable, "unknown occurrence time cannot silently appear outside the follow range")
	_, err = f.db.Collection("workspace_alert_events").UpdateOne(t.Context(), bson.M{"_id": event.ID}, bson.M{"$set": bson.M{"fired_at": "untrusted-string"}})
	require.NoError(t, err)
	_, err = f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 25})
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable)
	_, err = f.db.Collection("workspace_alert_events").UpdateOne(t.Context(), bson.M{"_id": event.ID}, bson.M{"$set": bson.M{"fired_at": bson.A{f.at.Add(-2 * time.Minute)}}})
	require.NoError(t, err)
	_, err = f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 25})
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable, "a date array is not one canonical occurrence time, including outside the follow range")
	_, err = f.db.Collection("workspace_alert_events").UpdateOne(t.Context(), bson.M{"_id": event.ID}, bson.M{"$set": bson.M{"phase": "Unknown", "fired_at": event.FiredAt}})
	require.NoError(t, err)
	_, err = f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 25})
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable)
	_, err = f.db.Collection("workspace_alert_events").UpdateOne(t.Context(), bson.M{"_id": event.ID}, bson.M{"$set": bson.M{"phase": "Failed", "fired_at": event.FiredAt, "details": strings.Repeat("x", 70000)}})
	require.NoError(t, err)
	_, err = f.service.Snapshot(t.Context(), f.access, WorkspaceInboxSelection{Limit: 25})
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable)
}
