package services

import (
	"context"
	"encoding/json"
	"errors"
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

type evidenceAccess struct{ membership models.Membership }

func (a evidenceAccess) WorkspaceID() primitive.ObjectID  { return a.membership.WorkspaceID }
func (a evidenceAccess) UserID() primitive.ObjectID       { return a.membership.UserID }
func (a evidenceAccess) MembershipID() primitive.ObjectID { return a.membership.ID }
func (a evidenceAccess) Role() models.MembershipRole      { return a.membership.Role }
func (a evidenceAccess) AccessScopeRevision() int64       { return a.membership.AccessScopeRevision }
func (a evidenceAccess) Restricted() bool                 { return a.membership.AccessScope != nil }
func (a evidenceAccess) AllowsNamespace(e primitive.ObjectID, ns string) bool {
	return a.membership.AccessScope.AllowsNamespace(e, ns)
}

type evidenceFixture struct {
	a, b       *AgentEventService
	db         *mongo.Database
	access     evidenceAccess
	owner      primitive.ObjectID
	reg        models.AgentRegistration
	sess       models.AgentSession
	source     models.AgentEvidenceSource
	now        time.Time
	credential string
}

func evidenceMongo(t *testing.T) evidenceFixture {
	t.Helper()
	uri := os.Getenv("AGENT_EVENT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set AGENT_EVENT_TEST_MONGO_URI for disposable Mongo evidence tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(ctx, nil))
	db := client.Database("agent_evidence_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		clean, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		require.NoError(t, db.Drop(clean))
		require.NoError(t, client.Disconnect(clean))
	})
	now := time.Now().UTC().Truncate(time.Millisecond)
	w, e, user, owner := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	m := models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: user, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive}
	manager := models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: owner, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}
	_, err = db.Collection("workspaces").InsertOne(ctx, models.Workspace{ID: w, Memberships: []models.Membership{m, manager}, OwnerCount: 1})
	require.NoError(t, err)
	_, err = db.Collection("environments").InsertOne(ctx, models.Environment{ID: e, WorkspaceID: w})
	require.NoError(t, err)
	reg := models.AgentRegistration{ID: primitive.NewObjectID(), WorkspaceID: w, EnvironmentID: e, Namespace: "apps", Name: "observed", Status: models.AgentActive, Capabilities: []string{"observe", models.AgentEventsCapability, models.AgentLogsCapability}, Resources: []models.AgentResource{{Version: "v1", Resource: "pods"}, {Group: "batch", Version: "v1", Resource: "jobs"}}, CurrentSessionID: primitive.NewObjectID()}
	sess := models.AgentSession{ID: reg.CurrentSessionID, RegistrationID: reg.ID, WorkspaceID: w, EnvironmentID: e, Namespace: "apps", Capabilities: reg.Capabilities, Resources: reg.Resources, CredentialHash: HashAgentSecret("evidence-test-credential"), ExpiresAt: now.Add(time.Hour), LastHeartbeat: now}
	a, b := NewAgentEventService(db, []byte(strings.Repeat("k", 32))), NewAgentEventService(db, []byte(strings.Repeat("k", 32)))
	require.NoError(t, a.Store.EnsureIndexes(ctx))
	require.NoError(t, b.Store.EnsureIndexes(ctx))
	require.NoError(t, a.Agents.CreateRegistrationContext(ctx, reg))
	require.NoError(t, a.Agents.CreateSessionContext(ctx, sess))
	object := models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: "apps", Name: "worker", UID: uuid.NewString(), ObservedAt: now}
	source := models.AgentEvidenceSource{RegistrationID: reg.ID.Hex(), SessionID: sess.ID.Hex(), WorkspaceID: w.Hex(), EnvironmentID: e.Hex(), Namespace: "apps", ResourceID: observedResourceID(object), Resource: models.AgentEvidenceResource{Version: "v1", Resource: "pods", Name: object.Name, UID: object.UID}}
	_, err = db.Collection("agent_observed_state").InsertOne(ctx, models.AgentObservedState{ID: reg.ID, WorkspaceID: w, EnvironmentID: e, RegistrationID: reg.ID, SessionID: sess.ID, Sequence: 1, Revision: 1, ReceivedAt: now, Objects: []models.AgentObservedObject{object}})
	require.NoError(t, err)
	return evidenceFixture{a: a, b: b, db: db, access: evidenceAccess{m}, owner: owner, reg: reg, sess: sess, source: source, now: now, credential: "evidence-test-credential"}
}
func (f evidenceFixture) query() AgentEvidenceQuery {
	return AgentEvidenceQuery{EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", ResourceID: f.source.ResourceID, Limit: 1}
}
func (f evidenceFixture) batch(seq uint64) models.AgentEventBatch {
	return models.AgentEventBatch{SchemaVersion: "kubeorch.agent.event-batch.v1", BatchID: uuid.NewString(), Sequence: seq, Source: f.source, Events: []models.AgentEventEnvelope{{SchemaVersion: "kubeorch.agent.event.v1", EventID: uuid.NewString(), Sequence: seq, OccurredAt: f.now, Source: f.source, Kind: "STATUS", State: models.AgentEventState{Phase: "Running"}}}}
}
func evidenceJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return raw
}
func (f evidenceFixture) ingest(t *testing.T, batch models.AgentEventBatch) {
	t.Helper()
	replayed, err := f.a.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, batch))
	require.NoError(t, err)
	require.False(t, replayed)
}
func TestAgentEvidenceMongoReplayCursorAndCurrentUID(t *testing.T) {
	f := evidenceMongo(t)
	one := f.batch(1)
	f.ingest(t, one)
	f.ingest(t, f.batch(2))
	replayed, err := f.b.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, one))
	require.NoError(t, err)
	require.True(t, replayed)
	_, err = f.db.Collection("environments").UpdateOne(t.Context(), bson.M{"_id": f.reg.EnvironmentID}, bson.M{"$set": bson.M{"workspace_id": primitive.NewObjectID()}})
	require.NoError(t, err)
	_, err = f.b.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, one))
	require.ErrorIs(t, err, ErrAgentEventScope)
	_, err = f.db.Collection("environments").UpdateOne(t.Context(), bson.M{"_id": f.reg.EnvironmentID}, bson.M{"$set": bson.M{"workspace_id": f.reg.WorkspaceID}})
	require.NoError(t, err)
	changed := one
	changed.Events = append([]models.AgentEventEnvelope(nil), one.Events...)
	changed.Events[0].State.Phase = "Failed"
	_, err = f.b.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, changed))
	require.ErrorIs(t, err, models.ErrAgentEvidenceReplay)
	duplicateEvent := f.batch(3)
	duplicateEvent.Events[0].EventID = one.Events[0].EventID
	_, err = f.b.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, duplicateEvent))
	require.ErrorIs(t, err, models.ErrAgentEvidenceReplay)
	duplicateSequence := f.batch(3)
	duplicateSequence.Events[0].Sequence = 1
	_, err = f.b.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, duplicateSequence))
	require.ErrorIs(t, err, models.ErrAgentEvidenceReplay)
	raw, err := f.b.Events(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.NoError(t, err)
	page := raw.(models.AgentEventsPage)
	require.Len(t, page.Items, 1)
	require.Equal(t, uint64(2), page.Items[0].Sequence)
	require.True(t, page.PageInfo.HasMore)
	require.NotNil(t, page.PageInfo.NextCursor)
	q := f.query()
	q.Cursor = *page.PageInfo.NextCursor
	raw, err = f.a.Events(t.Context(), f.access, nil, f.reg.ID, q)
	require.NoError(t, err)
	require.Equal(t, uint64(1), raw.(models.AgentEventsPage).Items[0].Sequence)
	q.Cursor = "x" + q.Cursor
	_, err = f.a.Events(t.Context(), f.access, nil, f.reg.ID, q)
	require.ErrorIs(t, err, ErrAgentEventCursor)
	cursor, _ := f.a.parseCursor(*page.PageInfo.NextCursor)
	cursor.Expires = time.Now().Add(-time.Second).Unix()
	q.Cursor = f.a.cursor(cursor)
	_, err = f.a.Events(t.Context(), f.access, nil, f.reg.ID, q)
	require.ErrorIs(t, err, ErrAgentEventCursor)
	_, err = f.db.Collection("agent_observed_state").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$set": bson.M{"objects.0.uid": uuid.NewString()}})
	require.NoError(t, err)
	q.Cursor = *page.PageInfo.NextCursor
	_, err = f.a.Events(t.Context(), f.access, nil, f.reg.ID, q)
	require.ErrorIs(t, err, ErrAgentEventCursor)
	_, err = f.a.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, f.batch(3)))
	require.ErrorIs(t, err, ErrAgentEventScope)
	_, err = f.a.Events(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
}
func TestAgentEvidenceMongoCurrentAuthorityAndTokenFence(t *testing.T) {
	f := evidenceMongo(t)
	f.ingest(t, f.batch(1))
	token := models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: f.reg.WorkspaceID, UserID: f.access.UserID(), Hash: "test-hash", RotationCount: 0, Scopes: []string{"agents:events:read"}, EnvironmentIDs: []string{f.reg.EnvironmentID.Hex()}, Namespaces: []string{"apps"}, ExpiresAt: time.Now().Add(time.Hour)}
	require.NoError(t, f.a.Tokens.Insert(t.Context(), token))
	_, err := f.a.Events(t.Context(), f.access, &token, f.reg.ID, f.query())
	require.NoError(t, err)
	claim := primitive.NewObjectID()
	require.NoError(t, f.a.Tokens.AcquireAgentEvidenceToken(t.Context(), token, claim))
	require.Error(t, f.b.Tokens.Rotate(t.Context(), token, "rotated", time.Now()))
	require.ErrorIs(t, f.b.Tokens.Revoke(t.Context(), token, time.Now()), models.ErrAgentEvidenceBusy)
	require.NoError(t, f.a.Tokens.ReleaseAgentEvidenceToken(t.Context(), token.ID, claim))
	require.NoError(t, f.b.Tokens.Rotate(t.Context(), token, "rotated", time.Now()))
	_, err = f.a.Events(t.Context(), f.access, &token, f.reg.ID, f.query())
	require.ErrorIs(t, err, ErrAgentEventScope)
	repo := repositories.NewAgentEvidenceWorkspaceRepository(f.db)
	scope := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: f.reg.EnvironmentID.Hex(), Namespaces: []string{"other"}}}}
	_, err = repo.SetMembershipAccessScope(t.Context(), f.reg.WorkspaceID, f.owner, f.access.MembershipID(), scope, 0)
	require.NoError(t, err)
	_, err = f.a.Events(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.ErrorIs(t, err, ErrAgentEventScope)
	current, found, err := repo.FindMembership(t.Context(), f.reg.WorkspaceID, f.access.UserID())
	require.NoError(t, err)
	require.True(t, found)
	_, err = f.b.Events(t.Context(), evidenceAccess{current}, nil, f.reg.ID, f.query())
	require.ErrorIs(t, err, ErrAgentEventScope)
}
func TestAgentEvidenceMongoReadClaimsBlockMembershipResumeRevokeAndObserve(t *testing.T) {
	f := evidenceMongo(t)
	f.ingest(t, f.batch(1))
	entered, release := make(chan struct{}), make(chan struct{})
	f.a.afterReadClaim = func(ctx context.Context) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	result := make(chan error, 1)
	go func() { _, err := f.a.Events(t.Context(), f.access, nil, f.reg.ID, f.query()); result <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("read claim not acquired")
	}
	repo := repositories.NewAgentEvidenceWorkspaceRepository(f.db)
	_, err := repo.SetMembershipAccessScope(t.Context(), f.reg.WorkspaceID, f.owner, f.access.MembershipID(), nil, 0)
	require.Error(t, err)
	require.ErrorIs(t, NewAgentRegistrationService(f.b.Agents).RevokeScopedContext(t.Context(), f.reg.WorkspaceID, f.reg.ID), models.ErrAgentSourceBusy)
	_, _, err = NewAgentRegistrationService(f.b.Agents).ResumeCredentialContext(t.Context(), f.reg.ID, f.sess.ID)
	require.ErrorIs(t, err, models.ErrAgentSourceBusy)
	observer := NewAgentObservationService(f.b.Agents, repositories.NewAgentObservationRepository(f.db))
	_, err = observer.IngestMTLS(t.Context(), f.sess.ID, f.reg.ID, f.credential, models.AgentObservationBatch{WorkspaceID: f.reg.WorkspaceID.Hex(), EnvironmentID: f.reg.EnvironmentID.Hex(), Capability: "observe", Sequence: 2, Snapshot: true, Events: []models.AgentObservationEvent{}})
	require.ErrorIs(t, err, models.ErrAgentEvidenceBusy)
	close(release)
	require.NoError(t, <-result)
	f.a.afterReadClaim = nil
	_, err = repo.SetMembershipAccessScope(t.Context(), f.reg.WorkspaceID, f.owner, f.access.MembershipID(), nil, 0)
	require.NoError(t, err)
	_, err = f.b.Events(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.ErrorIs(t, err, ErrAgentEventScope)
}
func TestAgentEvidenceMongoQuotaCorruptionAndRedactionRefusal(t *testing.T) {
	f := evidenceMongo(t)
	one := f.batch(1)
	f.ingest(t, one)
	raw := string(evidenceJSON(t, f.batch(2)))
	raw = strings.Replace(raw, "\"state\":{", "\"state\":{\"message\":\"PRIVATE_TOKEN=secret\",", 1)
	_, err := f.b.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, []byte(raw))
	require.ErrorIs(t, err, models.ErrAgentEvidenceInvalid)
	raw = string(evidenceJSON(t, f.batch(2)))
	raw = strings.Replace(raw, "\"phase\":\"Running\"", "\"phase\":\"token=PRIVATE_TOKEN\"", 1)
	_, err = f.b.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, []byte(raw))
	require.ErrorIs(t, err, models.ErrAgentEvidenceInvalid)
	row, found, err := f.a.Store.Load(t.Context(), f.reg.WorkspaceID, f.reg.ID, f.sess.ID, time.Now())
	require.NoError(t, err)
	require.True(t, found)
	original := row
	for i := 2; i <= models.AgentEvidenceMaxBatches; i++ {
		b := f.batch(uint64(i))
		body := evidenceJSON(t, b)
		row.Batches = append(row.Batches, repositories.AgentEvidenceBatchRecord{Kind: "events", BatchID: b.BatchID, Sequence: b.Sequence, Source: b.Source, ReceivedAt: f.now, Digest: repositories.AgentEvidenceDigest(body), Body: body})
	}
	row.LastEvents = models.AgentEvidenceMaxBatches
	row.Revision = models.AgentEvidenceMaxBatches
	require.NoError(t, f.a.Store.Save(t.Context(), &original, row))
	before, err := f.db.Collection("agent_evidence_v1").FindOne(t.Context(), bson.M{"_id": row.ID}).Raw()
	require.NoError(t, err)
	_, err = f.b.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, f.batch(129)))
	require.ErrorIs(t, err, models.ErrAgentEvidenceLimit)
	after, err := f.db.Collection("agent_evidence_v1").FindOne(t.Context(), bson.M{"_id": row.ID}).Raw()
	require.NoError(t, err)
	require.Equal(t, []byte(before), []byte(after))
	_, err = f.db.Collection("agent_evidence_v1").UpdateOne(t.Context(), bson.M{"_id": row.ID}, bson.M{"$set": bson.M{"unknown": "PRIVATE_TOKEN"}})
	require.NoError(t, err)
	_, err = f.a.Events(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
	_, err = f.db.Collection("agent_evidence_v1").UpdateOne(t.Context(), bson.M{"_id": row.ID}, bson.M{"$unset": bson.M{"unknown": ""}, "$set": bson.M{"padding": strings.Repeat("x", 10*1024*1024)}})
	require.NoError(t, err)
	_, _, err = f.a.Store.Load(t.Context(), f.reg.WorkspaceID, f.reg.ID, f.sess.ID, time.Now())
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
	count, err := f.db.Collection("agent_evidence_v1").CountDocuments(t.Context(), bson.M{"batches.body": bson.M{"$regex": "PRIVATE_TOKEN"}})
	require.NoError(t, err)
	require.Zero(t, count)
}

type uncertainObservation struct{ store AgentObservationStore }

func (s uncertainObservation) Get(ctx context.Context, w, e, r primitive.ObjectID) (models.AgentObservedState, error) {
	return s.store.Get(ctx, w, e, r)
}
func (s uncertainObservation) Apply(context.Context, models.AgentObservedState, []models.AgentObservationEvent, bool) (models.AgentObservedState, error) {
	return models.AgentObservedState{}, errors.New("ambiguous Mongo write reply")
}
func TestAgentEvidenceMongoAmbiguousObservationAndCancellationRetainClaims(t *testing.T) {
	f := evidenceMongo(t)
	f.ingest(t, f.batch(1))
	observer := NewAgentObservationService(f.b.Agents, uncertainObservation{repositories.NewAgentObservationRepository(f.db)})
	_, err := observer.IngestMTLS(t.Context(), f.sess.ID, f.reg.ID, f.credential, models.AgentObservationBatch{WorkspaceID: f.reg.WorkspaceID.Hex(), EnvironmentID: f.reg.EnvironmentID.Hex(), Capability: "observe", Sequence: 2, Snapshot: true, Events: []models.AgentObservationEvent{}})
	require.Error(t, err)
	_, err = f.a.Events(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.ErrorIs(t, err, models.ErrAgentEvidenceBusy)
	var registration bson.M
	require.NoError(t, f.db.Collection("agent_registrations").FindOne(t.Context(), bson.M{"_id": f.reg.ID}).Decode(&registration))
	require.Contains(t, registration, "alert_source")
	_, err = f.db.Collection("agent_registrations").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$unset": bson.M{"alert_source": ""}})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	f.a.afterReadClaim = func(context.Context) { cancel() }
	_, err = f.a.Events(ctx, f.access, nil, f.reg.ID, f.query())
	require.Error(t, err)
	_, err = f.b.Events(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.ErrorIs(t, err, models.ErrAgentEvidenceBusy)
}

func TestAgentEvidenceMongoStructuredLogsAndUnavailableHistory(t *testing.T) {
	f := evidenceMongo(t)
	_, err := f.a.Logs(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
	batch := models.AgentLogBatch{SchemaVersion: "kubeorch.agent.log-page.v1", DataPolicy: "kubeorch.workload-log.v1", BatchID: uuid.NewString(), Sequence: 1, Source: f.source, WindowStart: f.now.Add(-time.Second), WindowEnd: f.now, Entries: []models.AgentLogEntry{{Sequence: 1, Timestamp: f.now, Level: "info", EventCode: "READY", Count: 0, DurationMs: 0, Untrusted: true}}, OmittedCount: 1}
	replay, err := f.a.IngestLogs(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, batch))
	require.NoError(t, err)
	require.False(t, replay)
	replay, err = f.b.IngestLogs(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, batch))
	require.NoError(t, err)
	require.True(t, replay)
	duplicateRow := batch
	duplicateRow.BatchID = uuid.NewString()
	duplicateRow.Sequence = 2
	_, err = f.b.IngestLogs(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, duplicateRow))
	require.ErrorIs(t, err, models.ErrAgentEvidenceReplay)
	page, err := f.b.Logs(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.NoError(t, err)
	data := page.(models.AgentLogsPage)
	require.Len(t, data.Items, 1)
	require.Equal(t, "READY", data.Items[0].EventCode)
	encoded := evidenceJSON(t, page)
	require.LessOrEqual(t, len(encoded), models.AgentEvidenceMaxBytes)
	require.NotContains(t, string(encoded), "PRIVATE_")
	bad := strings.Replace(string(evidenceJSON(t, batch)), "\"level\":\"info\"", "\"level\":\"token=PRIVATE_TOKEN\"", 1)
	_, err = f.a.IngestLogs(t.Context(), f.sess.ID, f.reg.ID, f.credential, []byte(bad))
	require.ErrorIs(t, err, models.ErrAgentEvidenceInvalid)
	bad = strings.Replace(string(evidenceJSON(t, batch)), "\"eventCode\":\"READY\"", "\"eventCode\":\"READY\",\"line\":\"PRIVATE_LOG_PASSWORD\"", 1)
	_, err = f.a.IngestLogs(t.Context(), f.sess.ID, f.reg.ID, f.credential, []byte(bad))
	require.ErrorIs(t, err, models.ErrAgentEvidenceInvalid)
	_, err = f.db.Collection("agent_evidence_v1").UpdateOne(t.Context(), bson.M{"_id": repositories.AgentEvidenceDocumentID(f.reg.ID, f.sess.ID)}, bson.M{"$set": bson.M{"expires_at": time.Now().Add(-time.Second)}})
	require.NoError(t, err)
	_, err = f.a.Logs(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
	batch.Sequence = 2
	batch.BatchID = uuid.NewString()
	batch.Entries[0].Sequence = 2
	_, err = f.a.IngestLogs(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, batch))
	require.NoError(t, err)
}

func TestAgentEvidenceMongoIndexReadinessGatesAndIndexPreservation(t *testing.T) {
	f := evidenceMongo(t)
	unready := NewAgentEventService(f.db, []byte(strings.Repeat("k", 32)))
	_, err := unready.Events(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
	_, err = unready.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, f.batch(1)))
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
	count, err := f.db.Collection("agent_evidence_v1").CountDocuments(t.Context(), bson.M{})
	require.NoError(t, err)
	require.Zero(t, count)
	_, err = f.db.Collection("agent_evidence_v1").Indexes().CreateOne(t.Context(), mongo.IndexModel{Keys: bson.D{{Key: "legacy_test", Value: 1}}, Options: options.Index().SetName("legacy_evidence_keep")})
	require.NoError(t, err)
	require.NoError(t, unready.Store.EnsureIndexes(t.Context()))
	indexes, err := f.db.Collection("agent_evidence_v1").Indexes().List(t.Context())
	require.NoError(t, err)
	var specs []bson.M
	require.NoError(t, indexes.All(t.Context(), &specs))
	names := map[string]bool{}
	for _, spec := range specs {
		names[spec["name"].(string)] = true
		if spec["name"] == "agent_evidence_expiry" {
			require.Equal(t, int32(0), spec["expireAfterSeconds"])
		}
	}
	require.True(t, names["_id_"])
	require.True(t, names["agent_evidence_expiry"])
	require.True(t, names["legacy_evidence_keep"])
	brokenDB := f.db.Client().Database("agent_evidence_broken_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() { _ = brokenDB.Drop(context.Background()) })
	_, err = brokenDB.Collection("agent_evidence_v1").Indexes().CreateOne(t.Context(), mongo.IndexModel{Keys: bson.D{{Key: "wrong", Value: 1}}, Options: options.Index().SetName("agent_evidence_expiry")})
	require.NoError(t, err)
	broken := NewAgentEventService(brokenDB, []byte(strings.Repeat("k", 32)))
	require.Error(t, broken.Store.EnsureIndexes(t.Context()))
	require.False(t, broken.Store.Ready())
	_, err = broken.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, evidenceJSON(t, f.batch(1)))
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
}

func TestAgentEvidenceMongoTwoInstanceFinalSlotCapacity(t *testing.T) {
	f := evidenceMongo(t)
	f.ingest(t, f.batch(1))
	row, found, err := f.a.Store.Load(t.Context(), f.reg.WorkspaceID, f.reg.ID, f.sess.ID, time.Now())
	require.NoError(t, err)
	require.True(t, found)
	old := row
	for i := 2; i < models.AgentEvidenceMaxBatches; i++ {
		batch := f.batch(uint64(i))
		body := evidenceJSON(t, batch)
		row.Batches = append(row.Batches, repositories.AgentEvidenceBatchRecord{Kind: "events", BatchID: batch.BatchID, Sequence: batch.Sequence, Source: batch.Source, ReceivedAt: f.now, Digest: repositories.AgentEvidenceDigest(body), Body: body})
	}
	row.LastEvents = 127
	row.Revision = 127
	require.NoError(t, f.a.Store.Save(t.Context(), &old, row))
	start := make(chan struct{})
	results := make(chan error, 2)
	for i, svc := range []*AgentEventService{f.a, f.b} {
		batch := f.batch(uint64(128 + i))
		raw := evidenceJSON(t, batch)
		go func(service *AgentEventService, body []byte) {
			<-start
			_, err := service.IngestEvents(t.Context(), f.sess.ID, f.reg.ID, f.credential, body)
			results <- err
		}(svc, raw)
	}
	close(start)
	successes := 0
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			successes++
		} else {
			require.True(t, errors.Is(err, models.ErrAgentEvidenceBusy) || errors.Is(err, models.ErrAgentEvidenceLimit))
		}
	}
	require.Equal(t, 1, successes)
	row, found, err = f.a.Store.Load(t.Context(), f.reg.WorkspaceID, f.reg.ID, f.sess.ID, time.Now())
	require.NoError(t, err)
	require.True(t, found)
	require.Len(t, row.Batches, 128)
}

func TestAgentEvidenceMongoHeldReadProvesAuthorityUntilResponse(t *testing.T) {
	f := evidenceMongo(t)
	f.ingest(t, f.batch(1))
	page, lease, err := f.a.ReadHeld(t.Context(), f.access, nil, f.reg.ID, f.query(), false)
	require.NoError(t, err)
	require.NotNil(t, page)
	require.NoError(t, lease.Validate())
	repo := repositories.NewAgentEvidenceWorkspaceRepository(f.db)
	_, err = repo.SetMembershipAccessScope(t.Context(), f.reg.WorkspaceID, f.owner, f.access.MembershipID(), nil, 0)
	require.Error(t, err)
	require.ErrorIs(t, NewAgentRegistrationService(f.b.Agents).RevokeScopedContext(t.Context(), f.reg.WorkspaceID, f.reg.ID), models.ErrAgentSourceBusy)
	_, err = f.db.Collection("agent_observed_state").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$set": bson.M{"objects.0.uid": uuid.NewString()}})
	require.NoError(t, err)
	require.Error(t, lease.Validate())
	lease.Finish(nil)
	_, err = repo.SetMembershipAccessScope(t.Context(), f.reg.WorkspaceID, f.owner, f.access.MembershipID(), nil, 0)
	require.NoError(t, err)
}

func TestAgentEvidenceMongoObserveLegacyRegistrationAndEmptySessionGrants(t *testing.T) {
	f := evidenceMongo(t)
	_, err := f.db.Collection("agent_registrations").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$unset": bson.M{"resources": ""}})
	require.NoError(t, err)
	observer := NewAgentObservationService(f.b.Agents, repositories.NewAgentObservationRepository(f.db))
	batch := models.AgentObservationBatch{WorkspaceID: f.reg.WorkspaceID.Hex(), EnvironmentID: f.reg.EnvironmentID.Hex(), Capability: "observe", Sequence: 2, Snapshot: true, Events: []models.AgentObservationEvent{{Type: "MODIFIED", Object: models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: "apps", Name: "worker", UID: f.source.Resource.UID}}}}
	_, err = observer.IngestMTLS(t.Context(), f.sess.ID, f.reg.ID, f.credential, batch)
	require.NoError(t, err)
	_, err = f.db.Collection("agent_sessions").UpdateOne(t.Context(), bson.M{"_id": f.sess.ID}, bson.M{"$unset": bson.M{"resources": ""}})
	require.NoError(t, err)
	batch.Sequence = 3
	_, err = observer.IngestMTLS(t.Context(), f.sess.ID, f.reg.ID, f.credential, batch)
	require.ErrorIs(t, err, ErrObservationScope)
	batch.Events = []models.AgentObservationEvent{}
	_, err = observer.IngestMTLS(t.Context(), f.sess.ID, f.reg.ID, f.credential, batch)
	require.NoError(t, err)
}
