package services

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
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

type alertWorkerEnvironment struct{ environment models.Environment }

func (e alertWorkerEnvironment) GetEnvironment(_ context.Context, w, id primitive.ObjectID) (*models.Environment, error) {
	if w != e.environment.WorkspaceID || id != e.environment.ID {
		return nil, models.ErrWorkspaceAlertNotFound
	}
	return &e.environment, nil
}

type alertWorkerAudit struct{ rejected atomic.Bool }

func (a *alertWorkerAudit) Record(context.Context, models.AuditEvent) error {
	if a.rejected.Load() {
		return errors.New("audit unavailable")
	}
	return nil
}

type alertWorkerFixture struct {
	service      *WorkspaceAlertService
	database     *mongo.Database
	observations *repositories.AgentObservationRepository
	memberships  *extensionTestMemberships
	rule         models.WorkspaceAlertRule
	state        models.AgentObservedState
	object       models.AgentObservedObject
	audit        *alertWorkerAudit
}

func workspaceAlertWorkerFixture(t *testing.T) alertWorkerFixture {
	t.Helper()
	uri := os.Getenv("ALERT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set ALERT_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("alert_evaluator_test_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	rule, object, at := workspaceAlertFactFixture()
	rule.Name = "Scoped fixture"
	rule.Enabled = true
	rule.SchemaVersion = 1
	rule.CreatedAt, rule.UpdatedAt = at, at
	rule.EvaluationStatus = "pending"
	rule.Channels = []models.WorkspaceAlertChannelRef{}
	rule.Receipts = []models.WorkspaceAlertReceipt{{Key: importHash("fixture-key"), Digest: importHash("fixture-body"), ActorID: rule.UserID, Operation: "create", Revision: 1}}
	memberships := &extensionTestMemberships{memberships: map[ExtensionScope]models.Membership{{rule.WorkspaceID, rule.UserID}: {ID: primitive.NewObjectID(), WorkspaceID: rule.WorkspaceID, UserID: rule.UserID, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}}, busy: map[primitive.ObjectID]primitive.ObjectID{}}
	agents := repositories.NewAgentRegistrationRepositoryWithDatabase(db)
	session := primitive.NewObjectID()
	require.NoError(t, agents.CreateRegistrationContext(t.Context(), models.AgentRegistration{ID: rule.RegistrationID, WorkspaceID: rule.WorkspaceID, EnvironmentID: rule.EnvironmentID, Namespace: rule.Namespace, Status: models.AgentActive, Capabilities: []string{"observe"}, Resources: models.Stage1AgentResources(), CurrentSessionID: session}))
	require.NoError(t, agents.CreateSessionContext(t.Context(), models.AgentSession{ID: session, RegistrationID: rule.RegistrationID, WorkspaceID: rule.WorkspaceID, EnvironmentID: rule.EnvironmentID, Namespace: rule.Namespace, Capabilities: []string{"observe"}, Resources: models.Stage1AgentResources(), ExpiresAt: at.Add(time.Hour)}))
	store := repositories.NewAgentObservationRepository(db)
	state := models.AgentObservedState{ID: rule.RegistrationID, WorkspaceID: rule.WorkspaceID, EnvironmentID: rule.EnvironmentID, RegistrationID: rule.RegistrationID, SessionID: session, Sequence: 1, ReceivedAt: at}
	state, err = store.Apply(t.Context(), state, []models.AgentObservationEvent{{Type: "ADDED", Object: object}}, true)
	require.NoError(t, err)
	jobs := repositories.NewWorkspaceAlertRepository(t.Context(), db)
	require.True(t, jobs.Ready())
	require.NoError(t, jobs.Insert(t.Context(), rule))
	audit := &alertWorkerAudit{}
	s := &WorkspaceAlertService{Jobs: jobs, Memberships: memberships, Environments: alertWorkerEnvironment{models.Environment{ID: rule.EnvironmentID, WorkspaceID: rule.WorkspaceID}}, Agents: agents, Observations: NewAgentObservationService(agents, store), Channels: NewNotificationChannelService(repositories.NewNotificationChannelRepositoryWithCollection(db.Collection("notification_channels")), notificationTestCipher(t)), Audit: audit}
	s.Channels.Memberships = memberships
	return alertWorkerFixture{s, db, store, memberships, rule, state, object, audit}
}

func (f *alertWorkerFixture) due(t *testing.T) {
	t.Helper()
	_, err := f.database.Collection("alert_rules").UpdateOne(t.Context(), bson.M{"_id": f.rule.ID}, bson.M{"$set": bson.M{"next_evaluation_at": time.Unix(0, 0)}})
	require.NoError(t, err)
}

func (f *alertWorkerFixture) project(t *testing.T, objects []models.AgentObservedObject, receivedAt time.Time) {
	t.Helper()
	f.state.Sequence++
	f.state.ReceivedAt = receivedAt
	events := make([]models.AgentObservationEvent, 0, len(objects))
	for _, object := range objects {
		events = append(events, models.AgentObservationEvent{Type: "ADDED", Object: object})
	}
	state, err := f.observations.Apply(t.Context(), f.state, events, true)
	require.NoError(t, err)
	f.state = state
	f.due(t)
}

func (f *alertWorkerFixture) events(t *testing.T) []models.WorkspaceAlertEvent {
	t.Helper()
	events, err := f.service.Jobs.ListEvents(t.Context(), repositories.WorkspaceAlertListQuery{WorkspaceID: f.rule.WorkspaceID, Limit: 100})
	require.NoError(t, err)
	return events
}

func TestWorkspaceAlertMongoTwoWorkersOncePerUIDAndNoAutomaticResolution(t *testing.T) {
	f := workspaceAlertWorkerFixture(t)
	second := *f.service
	var workers sync.WaitGroup
	errors := make(chan error, 2)
	for _, service := range []*WorkspaceAlertService{f.service, &second} {
		workers.Add(1)
		go func(s *WorkspaceAlertService) { defer workers.Done(); errors <- s.EvaluateNext(t.Context()) }(service)
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	events := f.events(t)
	require.Len(t, events, 1)
	firstID := events[0].ID
	f.due(t)
	require.NoError(t, second.EvaluateNext(t.Context()), "a restarted worker must not repeat a UID")
	require.Len(t, f.events(t), 1)
	newObject := f.object
	newObject.UID = uuid.NewString()
	newObject.Name = "second-failed-pod"
	f.project(t, []models.AgentObservedObject{f.object, newObject}, time.Now().UTC())
	require.NoError(t, f.service.EvaluateNext(t.Context()))
	require.Len(t, f.events(t), 2)
	f.project(t, []models.AgentObservedObject{}, time.Now().UTC())
	require.NoError(t, f.service.EvaluateNext(t.Context()))
	rule, err := f.service.Jobs.GetRule(t.Context(), f.rule.WorkspaceID, f.rule.ID)
	require.NoError(t, err)
	require.Equal(t, "not_firing", rule.EvaluationStatus)
	for _, event := range f.events(t) {
		require.Equal(t, models.AlertEventFiring, event.Status, "an empty fresh snapshot never resolves historical terminal evidence")
	}
	f.project(t, []models.AgentObservedObject{f.object}, time.Now().Add(-3*time.Minute))
	require.NoError(t, f.service.EvaluateNext(t.Context()))
	rule, err = f.service.Jobs.GetRule(t.Context(), f.rule.WorkspaceID, f.rule.ID)
	require.NoError(t, err)
	require.Equal(t, "unavailable", rule.EvaluationStatus)
	first, err := f.service.Jobs.GetEvent(t.Context(), f.rule.WorkspaceID, firstID)
	require.NoError(t, err)
	require.Equal(t, models.AlertEventFiring, first.Status)
}

func TestWorkspaceAlertMongoCreatorAndSourceRevocationDenyEvaluation(t *testing.T) {
	for _, scenario := range []string{"creator-demoted", "source-revoked", "grant-narrowed", "session-expiring", "audit-unavailable", "no-projection"} {
		t.Run(scenario, func(t *testing.T) {
			f := workspaceAlertWorkerFixture(t)
			switch scenario {
			case "creator-demoted":
				f.memberships.mu.Lock()
				key := ExtensionScope{f.rule.WorkspaceID, f.rule.UserID}
				m := f.memberships.memberships[key]
				m.Role = models.MembershipRoleViewer
				f.memberships.memberships[key] = m
				f.memberships.mu.Unlock()
			case "source-revoked":
				_, err := f.service.Agents.RevokeRegistrationContext(t.Context(), f.rule.WorkspaceID, f.rule.RegistrationID, time.Now())
				require.NoError(t, err)
			case "grant-narrowed":
				_, err := f.database.Collection("agent_registrations").UpdateOne(t.Context(), bson.M{"_id": f.rule.RegistrationID}, bson.M{"$set": bson.M{"resources": []models.AgentResource{{Version: "v1", Resource: "services"}}}})
				require.NoError(t, err)
			case "session-expiring":
				_, err := f.database.Collection("agent_sessions").UpdateOne(t.Context(), bson.M{"_id": f.state.SessionID}, bson.M{"$set": bson.M{"expires_at": time.Now().Add(5 * time.Second)}})
				require.NoError(t, err)
			case "audit-unavailable":
				f.audit.rejected.Store(true)
			case "no-projection":
				_, err := f.database.Collection("agent_observed_state").DeleteOne(t.Context(), bson.M{"_id": f.rule.RegistrationID})
				require.NoError(t, err)
			}
			require.NoError(t, f.service.EvaluateNext(t.Context()))
			require.Empty(t, f.events(t))
			rule, err := f.service.Jobs.GetRule(t.Context(), f.rule.WorkspaceID, f.rule.ID)
			require.NoError(t, err)
			require.Equal(t, "unavailable", rule.EvaluationStatus)
			f.memberships.mu.Lock()
			busy := f.memberships.busy[f.rule.WorkspaceID]
			f.memberships.mu.Unlock()
			require.Zero(t, busy, "a known missing or denied source must not quarantine workspace mutations")
		})
	}
}

func TestWorkspaceAlertMongoPermanentAttemptAndDistinctUIDDelivery(t *testing.T) {
	f := workspaceAlertWorkerFixture(t)
	var calls atomic.Int64
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(http.StatusNoContent) }))
	defer receiver.Close()
	t.Setenv("NOTIFICATION_ALLOWED_ORIGINS", receiver.URL)
	channel := insertPreupgradeChannelFixture(t, f.service.Channels, f.database.Collection("notification_channels"), NotificationChannelScope{WorkspaceID: f.rule.WorkspaceID, UserID: f.rule.UserID}, notificationFixtureRequest(receiver.URL))
	var err error
	require.NoError(t, err)
	f.rule.Channels = []models.WorkspaceAlertChannelRef{{ID: channel.ID, Revision: channel.Revision}}
	_, err = f.database.Collection("alert_rules").UpdateOne(t.Context(), bson.M{"_id": f.rule.ID}, bson.M{"$set": bson.M{"channels": f.rule.Channels}})
	require.NoError(t, err)
	require.NoError(t, f.service.EvaluateNext(t.Context()))
	second := *f.service
	var workers sync.WaitGroup
	results := make(chan error, 2)
	for _, service := range []*WorkspaceAlertService{f.service, &second} {
		workers.Add(1)
		go func(s *WorkspaceAlertService) { defer workers.Done(); results <- s.DeliverNext(t.Context()) }(service)
	}
	workers.Wait()
	close(results)
	for err := range results {
		require.NoError(t, err)
	}
	require.Equal(t, int64(1), calls.Load())
	events := f.events(t)
	require.Len(t, events, 1)
	require.Equal(t, "succeeded", events[0].Deliveries[0].Status)
	newObject := f.object
	newObject.Name = "another-failed-pod"
	newObject.UID = uuid.NewString()
	f.project(t, []models.AgentObservedObject{f.object, newObject}, time.Now().UTC())
	require.NoError(t, f.service.EvaluateNext(t.Context()))
	require.NoError(t, second.DeliverNext(t.Context()))
	require.Equal(t, int64(2), calls.Load())
	current, err := f.service.Channels.store.Find(t.Context(), NotificationChannelScope{WorkspaceID: f.rule.WorkspaceID, UserID: f.rule.UserID}, channel.ID)
	require.NoError(t, err)
	require.Equal(t, channel.Revision, current.Revision)
	// A crash immediately after the durable attempt claim cannot replay HTTP.
	third := newObject
	third.Name, third.UID = "crash-failed-pod", uuid.NewString()
	f.project(t, []models.AgentObservedObject{third}, time.Now().UTC())
	require.NoError(t, f.service.EvaluateNext(t.Context()))
	pending, index, err := f.service.Jobs.NextDelivery(t.Context())
	require.NoError(t, err)
	rule, err := f.service.Jobs.ClaimRule(t.Context(), f.rule.WorkspaceID, f.rule.ID, f.rule.Revision, uuid.NewString())
	require.NoError(t, err)
	claimed, err := f.service.Jobs.ClaimDelivery(t.Context(), rule, pending.ID, index)
	require.NoError(t, err)
	require.Equal(t, "unknown", claimed.Deliveries[index].Status, "the receipt must be permanently consumed before HTTP")
	require.Equal(t, rule.EvaluationToken, claimed.Deliveries[index].AttemptToken)
	require.NotNil(t, claimed.Deliveries[index].AttemptedAt)
	_, _, err = f.service.Jobs.NextDelivery(t.Context())
	require.ErrorIs(t, err, models.ErrWorkspaceAlertNotFound)
	require.NoError(t, f.service.Jobs.ReleaseEvaluation(t.Context(), rule))
	require.NoError(t, second.DeliverNext(t.Context()))
	require.Equal(t, int64(2), calls.Load(), "an unknown consumed attempt must never automatically replay")
	unknown, err := f.service.Jobs.GetEvent(t.Context(), f.rule.WorkspaceID, pending.ID)
	require.NoError(t, err)
	require.Equal(t, "unknown", unknown.Deliveries[0].Status)
}

func TestWorkspaceAlertMongoExistingUIDsDoNotStarveLaterFailures(t *testing.T) {
	f := workspaceAlertWorkerFixture(t)
	objects := []models.AgentObservedObject{}
	for i := 0; i < 20; i++ {
		object := f.object
		object.Name = "failed-" + primitive.NewObjectID().Hex()
		object.UID = uuid.NewString()
		objects = append(objects, object)
	}
	f.project(t, objects, time.Now().UTC())
	require.NoError(t, f.service.EvaluateNext(t.Context()))
	require.Len(t, f.events(t), 16)
	f.due(t)
	require.NoError(t, f.service.EvaluateNext(t.Context()))
	require.Len(t, f.events(t), 20, "previously persisted first-page UIDs must not consume the new-event budget")
}

func TestWorkspaceAlertMongoOversizedJobCounterDoesNotPoisonHistory(t *testing.T) {
	f := workspaceAlertWorkerFixture(t)
	f.rule.Condition = "job_failed"
	_, err := f.database.Collection("alert_rules").UpdateOne(t.Context(), bson.M{"_id": f.rule.ID}, bson.M{"$set": bson.M{"condition": "job_failed"}})
	require.NoError(t, err)
	object := f.object
	object.GroupVersion = "batch/v1"
	object.Resource = "jobs"
	object.Fields = map[string]any{"failed": int64(math.MaxInt32) + 1}
	f.project(t, []models.AgentObservedObject{object}, time.Now().UTC())
	require.NoError(t, f.service.EvaluateNext(t.Context()))
	require.Empty(t, f.events(t))
	current, err := f.service.Jobs.GetRule(t.Context(), f.rule.WorkspaceID, f.rule.ID)
	require.NoError(t, err)
	require.Equal(t, "unavailable", current.EvaluationStatus)
	require.Equal(t, "invalid_observation", current.EvaluationReason)
}
