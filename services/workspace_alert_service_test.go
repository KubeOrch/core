package services

import (
	"context"
	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

type alertCrudFixture struct {
	s                              *WorkspaceAlertService
	db                             *mongo.Database
	a, b                           importTestAccess
	e, other, reg, second, session primitive.ObjectID
}

func workspaceAlertCRUD(t *testing.T) alertCrudFixture {
	t.Helper()
	uri := os.Getenv("ALERT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set ALERT_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(t.Context(), nil))
	db := client.Database("alert_test_" + primitive.NewObjectID().Hex())
	oldW, oldE := database.WorkspaceColl, database.EnvironmentColl
	database.WorkspaceColl, database.EnvironmentColl = db.Collection("workspaces"), db.Collection("environments")
	t.Cleanup(func() {
		database.WorkspaceColl, database.EnvironmentColl = oldW, oldE
		ctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	a := importTestAccess{w: primitive.NewObjectID(), u: primitive.NewObjectID(), role: models.MembershipRoleOwner}
	b := importTestAccess{w: primitive.NewObjectID(), u: a.u, role: a.role}
	e, other, reg, second, session := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	members := repositories.NewWorkspaceRepository()
	envs := repositories.NewEnvironmentApplicationRepository()
	agents := repositories.NewAgentRegistrationRepositoryWithDatabase(db)
	for _, access := range []importTestAccess{a, b} {
		require.NoError(t, members.Create(t.Context(), &models.Workspace{ID: access.w, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: access.w, UserID: access.u, Role: access.role, Status: models.MembershipStatusActive}}, OwnerCount: 1, CreatedBy: access.u}))
	}
	for i, access := range []importTestAccess{a, b} {
		env, source, sid := e, reg, session
		if i == 1 {
			env, source, sid = other, second, primitive.NewObjectID()
		}
		require.NoError(t, envs.CreateEnvironment(t.Context(), &models.Environment{ID: env, WorkspaceID: access.w, Name: "test", CreatedBy: access.u, CreationKey: uuid.NewString()}))
		require.NoError(t, agents.CreateRegistrationContext(t.Context(), models.AgentRegistration{ID: source, WorkspaceID: access.w, EnvironmentID: env, Namespace: "apps", Status: models.AgentActive, Capabilities: []string{"observe"}, Resources: models.Stage1AgentResources(), CurrentSessionID: sid}))
		require.NoError(t, agents.CreateSessionContext(t.Context(), models.AgentSession{ID: sid, RegistrationID: source, WorkspaceID: access.w, EnvironmentID: env, Namespace: "apps", Capabilities: []string{"observe"}, Resources: models.Stage1AgentResources(), ExpiresAt: time.Now().Add(time.Hour)}))
	}
	jobs := repositories.NewWorkspaceAlertRepository(t.Context(), db)
	require.True(t, jobs.Ready())
	s := &WorkspaceAlertService{Jobs: jobs, Memberships: members, Environments: envs, Agents: agents}
	return alertCrudFixture{s, db, a, b, e, other, reg, second, session}
}
func (f alertCrudFixture) request() models.CreateWorkspaceAlertRequest {
	return models.CreateWorkspaceAlertRequest{EnvironmentID: f.e.Hex(), RegistrationID: f.reg.Hex(), Namespace: "apps", Condition: "pod_failed", Name: "Pod failure", Description: "Finite evidence", Severity: models.AlertSeverityWarning, Enabled: true, Channels: []models.WorkspaceAlertChannelRef{}}
}
func TestWorkspaceAlertMongoCRUDCASReplayAndPermanentHistory(t *testing.T) {
	f := workspaceAlertCRUD(t)
	ctx := t.Context()
	key := uuid.NewString()
	first, replay, err := f.s.Create(ctx, f.a, f.request(), key)
	require.NoError(t, err)
	require.False(t, replay)
	require.Equal(t, int64(1), first.Revision)
	_, replay, err = f.s.Create(ctx, f.a, f.request(), key)
	require.NoError(t, err)
	require.True(t, replay)
	wrong := f.request()
	wrong.EnvironmentID = f.other.Hex()
	_, _, err = f.s.Create(ctx, f.a, wrong, uuid.NewString())
	require.Error(t, err)
	_, err = f.s.Get(ctx, f.b, first.ID)
	require.ErrorIs(t, err, models.ErrWorkspaceAlertNotFound)
	req := models.UpdateWorkspaceAlertRequest{Name: "Renamed failure", Description: "Current revision", Severity: models.AlertSeverityCritical, Enabled: false, Channels: []models.WorkspaceAlertChannelRef{}}
	second := *f.s
	wins := 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, s := range []*WorkspaceAlertService{f.s, &second} {
		wg.Add(1)
		go func(s *WorkspaceAlertService) {
			defer wg.Done()
			_, _, e := s.Update(ctx, f.a, first.ID, req, uuid.NewString(), 1, false)
			mu.Lock()
			defer mu.Unlock()
			if e == nil {
				wins++
			} else {
				require.ErrorIs(t, e, models.ErrWorkspaceAlertConflict)
			}
		}(s)
	}
	wg.Wait()
	require.Equal(t, 1, wins)
	current, err := f.s.Get(ctx, f.a, first.ID)
	require.NoError(t, err)
	require.Equal(t, int64(2), current.Revision)
	require.Equal(t, first.RegistrationID, current.RegistrationID)
	require.Equal(t, first.Condition, current.Condition)
	for revision := int64(2); revision < 128; revision++ {
		if revision == 127 {
			enabled := req
			enabled.Enabled = true
			_, _, denied := f.s.Update(ctx, f.a, first.ID, enabled, uuid.NewString(), revision, false)
			require.ErrorIs(t, denied, models.ErrWorkspaceAlertLimit, "final permanent receipt remains reserved for safe pause/archive")
		}
		_, _, err = f.s.Update(ctx, f.a, first.ID, req, uuid.NewString(), revision, false)
		require.NoError(t, err)
	}
	_, _, err = f.s.Update(ctx, f.a, first.ID, req, uuid.NewString(), 128, false)
	require.ErrorIs(t, err, models.ErrWorkspaceAlertLimit)
	replayed, yes, err := f.s.Create(ctx, f.a, f.request(), key)
	require.NoError(t, err)
	require.True(t, yes)
	require.Equal(t, int64(128), replayed.Revision)
	var persisted models.WorkspaceAlertRule
	require.NoError(t, f.db.Collection("alert_rules").FindOne(ctx, bson.M{"_id": first.ID}).Decode(&persisted))
	require.Len(t, persisted.Receipts, 128)
}
func TestWorkspaceAlertMongoOriginalOwnerReplacementTwoTargetRace(t *testing.T) {
	f := workspaceAlertCRUD(t)
	ctx := t.Context()
	legacy := primitive.NewObjectID()
	_, err := f.db.Collection("alert_rules").InsertOne(ctx, bson.M{"_id": legacy, "user_id": f.a.u, "conditions": bson.A{bson.M{"metric": "SECRET_LEGACY_INPUT"}}, "cluster_ids": bson.A{"unsafe-name"}, "notification_channel_ids": bson.A{primitive.NewObjectID()}, "details": "PRIVATE_DETAILS", "created_at": time.Now(), "updated_at": time.Now()})
	require.NoError(t, err)
	f.s.Jobs = repositories.NewWorkspaceAlertRepository(ctx, f.db)
	rows, _, err := f.s.Legacy(ctx, f.a, WorkspaceAlertSelection{Limit: 20})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	req := models.MigrateWorkspaceAlertRequest{LegacyID: legacy.Hex(), CreateWorkspaceAlertRequest: f.request()}
	key := uuid.NewString()
	other := req
	other.EnvironmentID = f.other.Hex()
	other.RegistrationID = f.second.Hex()
	type result struct {
		row models.WorkspaceAlertRule
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for i, a := range []importTestAccess{f.a, f.b} {
		wg.Add(1)
		go func(i int, a importTestAccess) {
			defer wg.Done()
			r := req
			k := key
			if i == 1 {
				r = other
				k = uuid.NewString()
			}
			row, _, err := f.s.Migrate(ctx, a, r, k, 0)
			results <- result{row, err}
		}(i, a)
	}
	wg.Wait()
	close(results)
	wins := 0
	var winner models.WorkspaceAlertRule
	for r := range results {
		if r.err == nil {
			wins++
			winner = r.row
		} else {
			require.ErrorIs(t, r.err, models.ErrWorkspaceAlertConflict)
		}
	}
	require.Equal(t, 1, wins)
	require.Equal(t, legacy, winner.ID)
	require.Equal(t, f.a.u, winner.UserID)
	var raw bson.M
	require.NoError(t, f.db.Collection("alert_rules").FindOne(ctx, bson.M{"_id": legacy}).Decode(&raw))
	for _, unsafe := range []string{"conditions", "cluster_ids", "notification_channel_ids", "details", "workflow_ids", "trigger_count", "template_id"} {
		require.NotContains(t, raw, unsafe)
	}
	rows, _, err = f.s.Legacy(ctx, f.a, WorkspaceAlertSelection{Limit: 20})
	require.NoError(t, err)
	require.Empty(t, rows)
}
func TestWorkspaceAlertMongoCurrentGrantsCursorAndOversizedQuarantine(t *testing.T) {
	f := workspaceAlertCRUD(t)
	ctx := t.Context()
	first, _, err := f.s.Create(ctx, f.a, f.request(), uuid.NewString())
	require.NoError(t, err)
	secondReq := f.request()
	secondReq.Name = "Second"
	_, _, err = f.s.Create(ctx, f.a, secondReq, uuid.NewString())
	require.NoError(t, err)
	_, page, err := f.s.List(ctx, f.a, WorkspaceAlertSelection{Limit: 1})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	_, _, err = f.s.List(ctx, f.b, WorkspaceAlertSelection{Limit: 1, Cursor: *page.NextCursor})
	require.ErrorIs(t, err, ErrWorkspaceAlertInvalid)
	scope := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: f.e.Hex(), Namespaces: []string{"other"}}}}
	_, err = f.db.Collection("workspaces").UpdateOne(ctx, bson.M{"_id": f.a.w}, bson.M{"$set": bson.M{"memberships.0.role": models.MembershipRoleViewer, "memberships.0.access_scope": scope, "memberships.0.access_scope_revision": int64(1)}})
	require.NoError(t, err)
	_, err = f.s.Get(ctx, f.a, first.ID)
	require.ErrorIs(t, err, ErrWorkspaceAlertAuthorization)
	viewer := f.a
	viewer.role = models.MembershipRoleViewer
	viewer.rev = 1
	viewer.scope = scope
	rows, _, err := f.s.List(ctx, viewer, WorkspaceAlertSelection{Limit: 20})
	require.NoError(t, err)
	require.Empty(t, rows)
	_, err = f.s.Get(ctx, viewer, first.ID)
	require.ErrorIs(t, err, models.ErrWorkspaceAlertNotFound)
	scope.Environments[0].Namespaces = []string{"apps"}
	_, err = f.db.Collection("workspaces").UpdateOne(ctx, bson.M{"_id": f.a.w}, bson.M{"$set": bson.M{"memberships.0.access_scope": scope, "memberships.0.access_scope_revision": int64(2)}})
	require.NoError(t, err)
	viewer.rev = 2
	viewer.scope = scope
	rows, _, err = f.s.List(ctx, viewer, WorkspaceAlertSelection{Limit: 20})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	_, err = f.db.Collection("alert_rules").UpdateOne(ctx, bson.M{"_id": first.ID}, bson.M{"$set": bson.M{"unsafe_padding": strings.Repeat("x", 65536)}})
	require.NoError(t, err)
	_, _, err = f.s.List(ctx, viewer, WorkspaceAlertSelection{Limit: 20})
	require.ErrorIs(t, err, models.ErrWorkspaceAlertUnavailable)
}
func TestWorkspaceAlertMongoSourceLeaseBlocksOfficialRevokeAndResume(t *testing.T) {
	f := workspaceAlertCRUD(t)
	ctx := t.Context()
	row, _, err := f.s.Create(ctx, f.a, f.request(), uuid.NewString())
	require.NoError(t, err)
	token := uuid.NewString()
	require.NoError(t, f.s.Agents.AcquireAlertSource(ctx, &row, f.session, token, time.Now().Add(-time.Second)))
	require.NoError(t, f.s.Agents.CheckAlertSource(ctx, &row, f.session, token, time.Now().Add(-time.Second)))
	revoked, err := f.s.Agents.RevokeRegistrationContext(ctx, f.a.w, f.reg, time.Now())
	require.ErrorIs(t, err, models.ErrAgentSourceBusy)
	require.False(t, revoked)
	require.ErrorIs(t, NewAgentRegistrationService(f.s.Agents).RevokeScopedContext(ctx, f.a.w, f.reg), models.ErrAgentSourceBusy)
	_, credential, resumeErr := NewAgentRegistrationService(f.s.Agents).ResumeCredentialContext(ctx, f.reg, f.session)
	require.ErrorIs(t, resumeErr, models.ErrAgentSourceBusy)
	require.Empty(t, credential)
	swapped, err := f.s.Agents.SwapActiveSessionContext(ctx, f.reg, f.session, primitive.NewObjectID(), time.Now())
	require.ErrorIs(t, err, models.ErrAgentSourceBusy)
	require.False(t, swapped)
	require.NoError(t, f.s.Agents.ReleaseAlertSource(ctx, f.reg, token))
	swapped, err = f.s.Agents.SwapActiveSessionContext(ctx, f.reg, f.session, primitive.NewObjectID(), time.Now())
	require.NoError(t, err)
	require.True(t, swapped)
	require.ErrorIs(t, f.s.Agents.AcquireAlertSource(ctx, &row, f.session, uuid.NewString(), time.Now().Add(-time.Second)), models.ErrWorkspaceAlertConflict)
	revoked, err = f.s.Agents.RevokeRegistrationContext(ctx, f.a.w, f.reg, time.Now())
	require.NoError(t, err)
	require.True(t, revoked)
	require.ErrorIs(t, f.s.Agents.AcquireAlertSource(ctx, &row, f.session, uuid.NewString(), time.Now().Add(-time.Second)), models.ErrWorkspaceAlertConflict)
}

func TestWorkspaceAlertMongoDisableAfterSourceRevocationPreservesSafePause(t *testing.T) {
	f := workspaceAlertCRUD(t)
	ctx := t.Context()
	row, _, err := f.s.Create(ctx, f.a, f.request(), uuid.NewString())
	require.NoError(t, err)
	revoked, err := f.s.Agents.RevokeRegistrationContext(ctx, f.a.w, f.reg, time.Now())
	require.NoError(t, err)
	require.True(t, revoked)
	req := models.UpdateWorkspaceAlertRequest{Name: row.Name, Description: row.Description, Severity: row.Severity, Enabled: false, Channels: row.Channels}
	key := uuid.NewString()
	disabled, replayed, err := f.s.Update(ctx, f.a, row.ID, req, key, row.Revision, false)
	require.NoError(t, err)
	require.False(t, replayed)
	require.False(t, disabled.Enabled)
	again, replayed, err := f.s.Update(ctx, f.a, row.ID, req, key, row.Revision, false)
	require.NoError(t, err)
	require.True(t, replayed)
	require.Equal(t, disabled.Revision, again.Revision)
	req.Enabled = true
	_, _, err = f.s.Update(ctx, f.a, row.ID, req, uuid.NewString(), disabled.Revision, false)
	require.ErrorIs(t, err, models.ErrWorkspaceAlertNotFound)
	req.Enabled = false
	req.Channels = []models.WorkspaceAlertChannelRef{{ID: primitive.NewObjectID(), Revision: 1}}
	_, _, err = f.s.Update(ctx, f.a, row.ID, req, uuid.NewString(), disabled.Revision, false)
	require.Error(t, err, "paused rule cannot silently adopt a foreign channel")
}

func TestWorkspaceAlertMongoEventsChronologyAndScopedTimeCursor(t *testing.T) {
	f := workspaceAlertCRUD(t)
	ctx := t.Context()
	rule, _, err := f.s.Create(ctx, f.a, f.request(), uuid.NewString())
	require.NoError(t, err)
	base := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	want := []models.WorkspaceAlertEvent{}
	for i := 0; i < 7; i++ {
		object := models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: "apps", Name: "failed-pod", UID: uuid.NewString(), ObservedAt: base.Add(-time.Second), Fields: map[string]any{"phase": "Failed"}}
		event, positive, err := workspaceAlertFailureFact(rule, object, base)
		require.NoError(t, err)
		require.True(t, positive)
		event.FiredAt = base.Add(time.Duration(i/2) * time.Second)
		_, err = f.db.Collection("workspace_alert_events").InsertOne(ctx, event)
		require.NoError(t, err)
		want = append(want, event)
	}
	sort.Slice(want, func(i, j int) bool {
		if want[i].FiredAt.Equal(want[j].FiredAt) {
			return want[i].ID.Hex() > want[j].ID.Hex()
		}
		return want[i].FiredAt.After(want[j].FiredAt)
	})
	seen := []primitive.ObjectID{}
	cursor := ""
	for pages := 0; pages < 4; pages++ {
		rows, page, err := f.s.ListEvents(ctx, f.a, WorkspaceAlertSelection{Limit: 2, Cursor: cursor})
		require.NoError(t, err)
		for _, row := range rows {
			seen = append(seen, row.ID)
		}
		if !page.HasMore {
			break
		}
		cursor = *page.NextCursor
		if pages == 0 {
			_, _, err = f.s.ListEvents(ctx, f.b, WorkspaceAlertSelection{Limit: 2, Cursor: cursor})
			require.ErrorIs(t, err, ErrWorkspaceAlertInvalid)
			_, _, err = f.s.ListEvents(ctx, f.a, WorkspaceAlertSelection{Limit: 2, Cursor: cursor, Namespace: "apps"})
			require.ErrorIs(t, err, ErrWorkspaceAlertInvalid)
		}
	}
	require.Len(t, seen, len(want))
	for i, event := range want {
		require.Equal(t, event.ID, seen[i])
	}
}

func TestWorkspaceAlertMongoResolutionPreservesOriginalAcknowledgement(t *testing.T) {
	f := workspaceAlertCRUD(t)
	ctx := t.Context()
	rule, _, err := f.s.Create(ctx, f.a, f.request(), uuid.NewString())
	require.NoError(t, err)
	admin := importTestAccess{w: f.a.w, u: primitive.NewObjectID(), role: models.MembershipRoleAdmin}
	_, err = f.db.Collection("workspaces").UpdateOne(ctx, bson.M{"_id": f.a.w}, bson.M{"$push": bson.M{"memberships": models.Membership{ID: primitive.NewObjectID(), WorkspaceID: admin.w, UserID: admin.u, Role: admin.role, Status: models.MembershipStatusActive}}})
	require.NoError(t, err)
	newEvent := func() models.WorkspaceAlertEvent {
		at := time.Now().UTC().Add(-time.Second)
		event, positive, err := workspaceAlertFailureFact(rule, models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: "apps", Name: "failed-pod", UID: uuid.NewString(), ObservedAt: at, Fields: map[string]any{"phase": "Failed"}}, at)
		require.NoError(t, err)
		require.True(t, positive)
		event.FiredAt = at
		_, err = f.db.Collection("workspace_alert_events").InsertOne(ctx, event)
		require.NoError(t, err)
		return event
	}
	event := newEvent()
	ack, _, err := f.s.EventStatus(ctx, f.a, event.ID, uuid.NewString(), 1, false)
	require.NoError(t, err)
	require.Equal(t, f.a.u, ack.AcknowledgedBy)
	require.NotNil(t, ack.AcknowledgedAt)
	resolved, _, err := f.s.EventStatus(ctx, admin, event.ID, uuid.NewString(), ack.Revision, true)
	require.NoError(t, err)
	require.Equal(t, ack.AcknowledgedBy, resolved.AcknowledgedBy)
	require.Equal(t, ack.AcknowledgedAt, resolved.AcknowledgedAt)
	require.NotNil(t, resolved.ResolvedAt)
	require.Equal(t, models.AlertEventResolved, resolved.Status)
	direct := newEvent()
	closed, _, err := f.s.EventStatus(ctx, admin, direct.ID, uuid.NewString(), 1, true)
	require.NoError(t, err)
	require.Nil(t, closed.AcknowledgedAt)
	require.True(t, closed.AcknowledgedBy.IsZero())
	require.NotNil(t, closed.ResolvedAt)
}
