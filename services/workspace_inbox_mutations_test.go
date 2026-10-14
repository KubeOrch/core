package services

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func workspaceInboxCRUD(t *testing.T) (alertCrudFixture, *WorkspaceInboxService, models.WorkspaceAlertRule, importTestAccess, primitive.ObjectID) {
	t.Helper()
	uri := os.Getenv("INBOX_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set INBOX_TEST_MONGO_URI to disposable MongoDB")
	}
	t.Setenv("ALERT_TEST_MONGO_URI", uri)
	f := workspaceAlertCRUD(t)
	inboxTestKey(t)
	rule, _, err := f.s.Create(t.Context(), f.a, f.request(), uuid.NewString())
	require.NoError(t, err)
	v := importTestAccess{w: f.a.w, u: primitive.NewObjectID(), role: models.MembershipRoleViewer, scope: &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: f.e.Hex(), Namespaces: []string{"apps"}}}}}
	member := primitive.NewObjectID()
	_, err = f.db.Collection("workspaces").UpdateOne(t.Context(), bson.M{"_id": v.w}, bson.M{"$push": bson.M{"memberships": models.Membership{ID: member, WorkspaceID: v.w, UserID: v.u, Role: v.role, Status: models.MembershipStatusActive, AccessScope: v.scope}}})
	require.NoError(t, err)
	state := repositories.NewWorkspaceInboxRepository(t.Context(), f.db)
	require.True(t, state.Ready())
	s := &WorkspaceInboxService{State: state, Alerts: f.s, Policies: f.s.Memberships.(InboxMemberships)}
	return f, s, rule, v, member
}
func inboxInsertFact(t *testing.T, f alertCrudFixture, rule models.WorkspaceAlertRule, at time.Time) models.WorkspaceAlertEvent {
	t.Helper()
	object := models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: rule.Namespace, Name: "failed-pod", UID: uuid.NewString(), ObservedAt: at, Fields: map[string]any{"phase": "Failed"}}
	event, match, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	require.True(t, match)
	event.FiredAt = at
	_, err = f.db.Collection("workspace_alert_events").InsertOne(t.Context(), event)
	require.NoError(t, err)
	return event
}
func TestWorkspaceInboxMongoSelfReadReplayResumeAndCrossCoreCAS(t *testing.T) {
	f, s, rule, viewer, _ := workspaceInboxCRUD(t)
	key := uuid.NewString()
	created, replay, err := s.SetFollow(t.Context(), viewer, rule.ID, true, key, 0)
	require.NoError(t, err)
	require.False(t, replay)
	require.EqualValues(t, 1, created.StateRevision)
	state, err := s.State.GetState(t.Context(), viewer.w, viewer.u)
	require.NoError(t, err)
	before := inboxInsertFact(t, f, rule, state.Follows[0].StartedAt.Add(-time.Second))
	now, err := s.State.ServerTime(t.Context())
	require.NoError(t, err)
	require.True(t, now.After(state.Follows[0].StartedAt))
	event := inboxInsertFact(t, f, rule, now)
	page, err := s.Snapshot(t.Context(), viewer, WorkspaceInboxSelection{Limit: 25})
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.Equal(t, event.ID, page.Items[0].ID)
	_, _, err = s.MarkRead(t.Context(), viewer, before.ID, uuid.NewString(), 1)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxNotFound)
	foreign := viewer
	foreign.w = f.b.w
	_, _, err = s.MarkRead(t.Context(), foreign, event.ID, uuid.NewString(), 1)
	require.ErrorIs(t, err, ErrWorkspaceInboxAuthorization)
	readKey := uuid.NewString()
	read, replay, err := s.MarkRead(t.Context(), viewer, event.ID, readKey, 1)
	require.NoError(t, err)
	require.False(t, replay)
	require.EqualValues(t, 2, read.StateRevision)
	_, replay, err = s.MarkRead(t.Context(), viewer, event.ID, readKey, 1)
	require.NoError(t, err)
	require.True(t, replay)
	_, _, err = s.MarkRead(t.Context(), viewer, before.ID, readKey, 1)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict)
	shared, err := f.s.Jobs.GetEvent(t.Context(), viewer.w, event.ID)
	require.NoError(t, err)
	require.Equal(t, models.AlertEventFiring, shared.Status)
	page, err = s.Snapshot(t.Context(), viewer, WorkspaceInboxSelection{Limit: 25})
	require.NoError(t, err)
	require.Zero(t, page.UnreadCount)
	other, err := s.Snapshot(t.Context(), f.a, WorkspaceInboxSelection{Limit: 25})
	require.NoError(t, err)
	require.Empty(t, other.Items)
	_, _, err = s.SetFollow(t.Context(), viewer, rule.ID, true, uuid.NewString(), 2)
	require.NoError(t, err)
	still, err := s.State.GetState(t.Context(), viewer.w, viewer.u)
	require.NoError(t, err)
	require.Equal(t, state.Follows[0].StartedAt, still.Follows[0].StartedAt)
	_, _, err = s.SetFollow(t.Context(), viewer, rule.ID, false, uuid.NewString(), 3)
	require.NoError(t, err)
	page, err = s.Snapshot(t.Context(), viewer, WorkspaceInboxSelection{Limit: 25})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	second := *s
	second.State = repositories.NewWorkspaceInboxRepository(t.Context(), f.db)
	var group sync.WaitGroup
	results := make(chan error, 2)
	for _, service := range []*WorkspaceInboxService{s, &second} {
		group.Add(1)
		go func(service *WorkspaceInboxService) {
			defer group.Done()
			_, _, e := service.SetFollow(t.Context(), viewer, rule.ID, true, uuid.NewString(), 4)
			results <- e
		}(service)
	}
	group.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else {
			require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict)
		}
	}
	require.Equal(t, 1, wins)
	resumed, err := s.State.GetState(t.Context(), viewer.w, viewer.u)
	require.NoError(t, err)
	require.True(t, resumed.Follows[0].StartedAt.After(state.Follows[0].StartedAt))
	require.Contains(t, resumed.ReadEventIDs, event.ID)
	page, err = second.Snapshot(t.Context(), viewer, WorkspaceInboxSelection{Limit: 25})
	require.NoError(t, err)
	require.Empty(t, page.Items, "resume never backfills old or disabled-interval occurrences")
}
func TestWorkspaceInboxMongoMembershipFenceCurrentGrantsAndMalformedState(t *testing.T) {
	f, s, rule, viewer, member := workspaceInboxCRUD(t)
	m, err := s.authorize(t.Context(), viewer)
	require.NoError(t, err)
	claim := primitive.NewObjectID()
	_, err = s.Policies.AcquireInboxPolicy(t.Context(), m, claim)
	require.NoError(t, err)
	wrepo := f.s.Memberships.(*repositories.WorkspaceRepository)
	_, err = wrepo.SetMembershipAccessScope(t.Context(), viewer.w, f.a.u, member, nil, 0)
	require.ErrorIs(t, err, repositories.ErrConcurrentUpdate)
	_, _, err = s.SetFollow(t.Context(), viewer, rule.ID, true, uuid.NewString(), 0)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict)
	require.NoError(t, s.Policies.ReleaseBuildPublicationPolicy(t.Context(), viewer.w, claim))
	_, _, err = s.SetFollow(t.Context(), viewer, rule.ID, true, uuid.NewString(), 0)
	require.NoError(t, err)
	_, err = wrepo.SetMembershipAccessScope(t.Context(), viewer.w, f.a.u, member, &models.ResourceAccessScope{}, 0)
	require.NoError(t, err)
	_, err = s.Follows(t.Context(), viewer)
	require.ErrorIs(t, err, ErrWorkspaceInboxAuthorization, "stale request scope revision is refused")
	viewer.rev = 1
	viewer.scope = &models.ResourceAccessScope{}
	follows, err := s.Follows(t.Context(), viewer)
	require.NoError(t, err)
	require.Empty(t, follows.Follows)
	_, _, err = s.SetFollow(t.Context(), viewer, rule.ID, false, uuid.NewString(), 1)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxNotFound)
	_, _, err = s.Pause(t.Context(), viewer, uuid.NewString(), 1)
	require.NoError(t, err, "caller can always stop all own follows")
	row, err := s.State.GetState(t.Context(), viewer.w, viewer.u)
	require.NoError(t, err)
	bad := row
	bad.Receipts = append([]models.WorkspaceInboxReceipt(nil), row.Receipts...)
	bad.Receipts[len(bad.Receipts)-1].Operation = "read"
	require.False(t, validWorkspaceInboxState(bad), "paused must have a terminal pause receipt")
	bad = row
	bad.Follows = append([]models.WorkspaceInboxFollow(nil), row.Follows...)
	bad.Follows[0].StartedAt = bad.UpdatedAt.Add(time.Hour)
	require.False(t, validWorkspaceInboxState(bad), "future follows cannot silently hide malformed state")
	_, err = f.db.Collection("workspace_inbox_states").UpdateOne(t.Context(), bson.M{"_id": row.ID}, bson.M{"$set": bson.M{"injected": strings.Repeat("x", models.WorkspaceInboxMaxBytes)}})
	require.NoError(t, err)
	_, err = s.State.GetState(t.Context(), viewer.w, viewer.u)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable)
	wrong := repositories.EmptyWorkspaceInboxState(f.a.w, f.a.u)
	wrong.ID = primitive.NewObjectID()
	_, err = f.db.Collection("workspace_inbox_states").InsertOne(t.Context(), wrong)
	require.NoError(t, err)
	_, err = s.State.GetState(t.Context(), f.a.w, f.a.u)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable, "a wrong-id row occupying the recipient scope cannot fabricate an empty inbox")
}
func TestWorkspaceInboxMongoPermanentQuotaReservesTerminalPause(t *testing.T) {
	f, s, rule, viewer, _ := workspaceInboxCRUD(t)
	_, _, err := s.SetFollow(t.Context(), viewer, rule.ID, true, uuid.NewString(), 0)
	require.NoError(t, err)
	row, err := s.State.GetState(t.Context(), viewer.w, viewer.u)
	require.NoError(t, err)
	for i := 2; i <= models.WorkspaceInboxReceiptLimit-1; i++ {
		row.Receipts = append(row.Receipts, models.WorkspaceInboxReceipt{Key: importHash(i), Digest: importHash("body" + string(rune(i))), ActorID: viewer.u, Operation: "follow", Revision: int64(i)})
	}
	row.Revision = int64(len(row.Receipts))
	require.True(t, validWorkspaceInboxState(row))
	_, err = f.db.Collection("workspace_inbox_states").ReplaceOne(t.Context(), bson.M{"_id": row.ID}, row)
	require.NoError(t, err)
	_, _, err = s.SetFollow(t.Context(), viewer, rule.ID, false, uuid.NewString(), row.Revision)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxLimit)
	key := uuid.NewString()
	paused, replay, err := s.Pause(t.Context(), viewer, key, row.Revision)
	require.NoError(t, err)
	require.False(t, replay)
	require.True(t, paused.Paused)
	require.EqualValues(t, 512, paused.StateRevision)
	_, replay, err = s.Pause(t.Context(), viewer, key, row.Revision)
	require.NoError(t, err)
	require.True(t, replay)
	_, _, err = s.SetFollow(t.Context(), viewer, rule.ID, true, uuid.NewString(), 511)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict)
	follows, err := s.Follows(t.Context(), viewer)
	require.NoError(t, err)
	require.True(t, follows.Paused)
	require.Equal(t, 512, follows.Limits.UsedMutationReceipts)
	stored, err := s.State.GetState(t.Context(), viewer.w, viewer.u)
	require.NoError(t, err)
	require.Len(t, stored.Receipts, 512)
	raw, err := bson.Marshal(stored)
	require.NoError(t, err)
	require.Less(t, len(raw), models.WorkspaceInboxMaxBytes)
}
func TestWorkspaceInboxMongoLegacyMetadataOriginalOwnerAndPermanentArchive(t *testing.T) {
	f, s, _, viewer, _ := workspaceInboxCRUD(t)
	id, foreign := primitive.NewObjectID(), primitive.NewObjectID()
	now := time.Now().UTC().Truncate(time.Millisecond)
	_, err := f.db.Collection("notifications").InsertMany(t.Context(), []any{bson.M{"_id": id, "user_id": f.a.u, "read": true, "created_at": now, "updated_at": now, "title": "source-secret", "message": "private", "link": "https://evil.invalid", "ref_id": "untrusted"}, bson.M{"_id": foreign, "user_id": viewer.u, "read": false, "created_at": now, "updated_at": now, "message": "foreign-secret"}})
	require.NoError(t, err)
	rows, _, err := s.Legacy(t.Context(), f.a, 25, "")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, id, rows[0].ID)
	raw, err := json.Marshal(rows)
	require.NoError(t, err)
	for _, secret := range []string{"source-secret", "private", "evil", "ref_id", "title", "message", "link"} {
		require.NotContains(t, string(raw), secret)
	}
	_, _, err = s.Legacy(t.Context(), viewer, 25, "")
	require.ErrorIs(t, err, ErrWorkspaceInboxAuthorization)
	_, _, err = s.ArchiveLegacy(t.Context(), f.a, foreign, uuid.NewString(), 0)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxNotFound)
	key := uuid.NewString()
	archived, replay, err := s.ArchiveLegacy(t.Context(), f.a, id, key, 0)
	require.NoError(t, err)
	require.False(t, replay)
	require.NotNil(t, archived.ArchivedAt)
	require.True(t, archived.Read)
	_, replay, err = s.ArchiveLegacy(t.Context(), f.a, id, key, 0)
	require.NoError(t, err)
	require.True(t, replay)
	_, _, err = s.ArchiveLegacy(t.Context(), f.b, id, key, 0)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict, "archive receipt binds the explicit workspace but never assigns source ownership")
	var stored bson.M
	require.NoError(t, f.db.Collection("notifications").FindOne(t.Context(), bson.M{"_id": id}).Decode(&stored))
	for _, field := range []string{"title", "message", "link", "ref_id", "updated_at"} {
		require.NotContains(t, stored, field)
	}
	require.Equal(t, primitive.NilObjectID, stored["workspace_id"])
	require.Equal(t, f.a.u, stored["user_id"])
	require.Contains(t, stored, "legacy_archive_receipt")
	raceID := primitive.NewObjectID()
	_, err = f.db.Collection("notifications").InsertOne(t.Context(), bson.M{"_id": raceID, "user_id": f.a.u, "read": false, "created_at": now, "updated_at": now, "message": "race-private-content"})
	require.NoError(t, err)
	second := *s
	second.State = repositories.NewWorkspaceInboxRepository(t.Context(), f.db)
	var group sync.WaitGroup
	results := make(chan error, 2)
	for i, service := range []*WorkspaceInboxService{s, &second} {
		access := f.a
		if i == 1 {
			access = f.b
		}
		group.Add(1)
		go func(service *WorkspaceInboxService, access importTestAccess) {
			defer group.Done()
			_, _, err := service.ArchiveLegacy(t.Context(), access, raceID, uuid.NewString(), 0)
			results <- err
		}(service, access)
	}
	group.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else {
			require.ErrorIs(t, err, models.ErrWorkspaceInboxConflict)
		}
	}
	require.Equal(t, 1, wins, "one original row has exactly one archive winner despite separate workspace policy leases")
	malformed := primitive.NewObjectID()
	_, err = f.db.Collection("notifications").InsertOne(t.Context(), bson.M{"_id": malformed, "user_id": f.a.u, "read": false, "updated_at": now, "message": "missing-created-date"})
	require.NoError(t, err)
	_, _, err = s.Legacy(t.Context(), f.a, 25, "")
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable)
	_, _, err = s.ArchiveLegacy(t.Context(), f.a, malformed, uuid.NewString(), 0)
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable, "archive cannot legitimize unknown legacy creation time")
	_, err = f.db.Collection("notifications").UpdateOne(t.Context(), bson.M{"_id": malformed}, bson.M{"$set": bson.M{"created_at": now.Add(time.Hour)}})
	require.NoError(t, err)
	_, _, err = s.Legacy(t.Context(), f.a, 25, "")
	require.ErrorIs(t, err, models.ErrWorkspaceInboxUnavailable, "inverted legacy chronology is unavailable")
}
