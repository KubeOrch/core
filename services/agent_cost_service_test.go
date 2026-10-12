package services

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"sync"
	"testing"
	"time"
)

// This store exists only in tests. Production construction always uses Mongo.
type costTestStore struct {
	mu    sync.Mutex
	items map[primitive.ObjectID]models.AgentCostTask
}

func newCostTestStore() *costTestStore {
	return &costTestStore{items: map[primitive.ObjectID]models.AgentCostTask{}}
}
func (s *costTestStore) Enqueue(_ context.Context, t models.AgentCostTask, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[t.ID] = t
	return nil
}
func (s *costTestStore) Claim(_ context.Context, r, w, e, id primitive.ObjectID, ns string, now time.Time) (*models.AgentCostTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, t := range s.items {
		if t.RegistrationID == r && t.WorkspaceID == w && t.EnvironmentID == e && t.Namespace == ns && t.State == "pending" && t.ExpiresAt.After(now) {
			t.SessionID = id
			t.State = "claimed"
			s.items[key] = t
			return &t, nil
		}
	}
	return nil, nil
}
func (s *costTestStore) Get(_ context.Context, id primitive.ObjectID) (models.AgentCostTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.items[id]
	if !ok {
		return t, repositories.ErrAgentCostTaskNotFound
	}
	return t, nil
}
func (s *costTestStore) Complete(_ context.Context, t models.AgentCostTask, id primitive.ObjectID, result models.AgentCostResult, hash string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.items[t.ID]
	if current.SessionID != id || !current.ExpiresAt.After(now) {
		return repositories.ErrAgentCostTaskNotFound
	}
	if current.State == "complete" {
		if current.ResultHash == hash {
			return nil
		}
		return repositories.ErrAgentCostResultConflict
	}
	current.State = "complete"
	current.Result = &result
	current.ResultHash = hash
	current.LeaseReleased = true
	s.items[t.ID] = current
	return nil
}
func costServiceFixture(t *testing.T) (*AgentCostService, *MemoryAgentStore, models.AgentRegistration, models.AgentSession, string) {
	agents := NewMemoryAgentStore()
	registration := NewAgentRegistrationService(agents)
	reg, secret, err := registration.Create(primitive.NewObjectID(), primitive.NewObjectID(), "team-a", "costs", []string{models.AgentCostCapability})
	require.NoError(t, err)
	sess, credential, err := registration.EnrollCredential(reg.ID, secret)
	require.NoError(t, err)
	return NewAgentCostService(agents, newCostTestStore()), agents, reg, sess, credential
}
func waitCostTask(t *testing.T, s *AgentCostService, sess models.AgentSession, credential string) *models.AgentCostTask {
	t.Helper()
	var task *models.AgentCostTask
	require.Eventually(t, func() bool {
		var err error
		task, err = s.Poll(t.Context(), sess.ID, sess.RegistrationID, credential)
		require.NoError(t, err)
		return task != nil
	}, time.Second, time.Millisecond)
	return task
}
func TestAgentCostDispatchResultReplayAndTenantScope(t *testing.T) {
	s, _, reg, sess, credential := costServiceFixture(t)
	ctx := agentCostContext(t.Context(), reg.WorkspaceID, reg.EnvironmentID, reg.ID)
	done := make(chan error, 1)
	go func() {
		response, body, err := s.Request(ctx, models.AgentCostRequest{Operation: "installInfo"})
		if err == nil && (response.StatusCode != 200 || string(body) != `{"version":"1.120.0"}`) {
			err = errors.New("bad returned result")
		}
		done <- err
	}()
	task := waitCostTask(t, s, sess, credential)
	require.Equal(t, reg.WorkspaceID, task.WorkspaceID)
	require.Equal(t, reg.EnvironmentID, task.EnvironmentID)
	require.Equal(t, reg.Namespace, task.Namespace)
	require.Equal(t, sess.ID, task.SessionID)
	_, err := s.Poll(t.Context(), sess.ID, primitive.NewObjectID(), credential)
	require.Error(t, err)
	require.Error(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, "wrong", models.AgentCostResult{StatusCode: 200, Body: json.RawMessage(`{"version":"1.120.0"}`)}))
	result := models.AgentCostResult{StatusCode: 200, Body: json.RawMessage(`{"version":"1.120.0"}`)}
	require.NoError(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, credential, result))
	require.NoError(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, credential, result))
	conflict := result
	conflict.Body = json.RawMessage(`{"version":"1.119.0"}`)
	require.ErrorIs(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, credential, conflict), repositories.ErrAgentCostResultConflict)
	require.NoError(t, <-done)
	require.Error(t, s.ValidateConnection(t.Context(), primitive.NewObjectID(), reg.EnvironmentID, reg.ID, map[string]string{"currency": "USD"}))
	require.Error(t, s.ValidateConnection(t.Context(), reg.WorkspaceID, primitive.NewObjectID(), reg.ID, map[string]string{"currency": "USD"}))
	require.Error(t, s.ValidateConnection(t.Context(), reg.WorkspaceID, reg.EnvironmentID, reg.ID, map[string]string{"currency": "USD", "baseUrl": "http://metadata"}))
	require.NoError(t, s.ValidateConnection(t.Context(), reg.WorkspaceID, reg.EnvironmentID, reg.ID, map[string]string{"currency": "USD"}))
}
func TestAgentCostExpiryRevocationAndNarrowing(t *testing.T) {
	for _, scenario := range []string{"deadline", "revocation", "namespace", "capability", "session-expiry", "session-scope"} {
		t.Run(scenario, func(t *testing.T) {
			s, agents, reg, sess, credential := costServiceFixture(t)
			ctx, cancel := context.WithTimeout(agentCostContext(t.Context(), reg.WorkspaceID, reg.EnvironmentID, reg.ID), 150*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { _, _, err := s.Request(ctx, models.AgentCostRequest{Operation: "installInfo"}); done <- err }()
			task := waitCostTask(t, s, sess, credential)
			switch scenario {
			case "deadline":
				time.Sleep(160 * time.Millisecond)
			case "revocation":
				require.NoError(t, NewAgentRegistrationService(agents).Revoke(reg.ID))
			case "namespace":
				agents.mu.Lock()
				r := agents.registrations[reg.ID]
				r.Namespace = "other"
				agents.registrations[reg.ID] = r
				agents.mu.Unlock()
			case "capability":
				agents.mu.Lock()
				r := agents.registrations[reg.ID]
				r.Capabilities = []string{"observe"}
				agents.registrations[reg.ID] = r
				agents.mu.Unlock()
			case "session-expiry":
				agents.mu.Lock()
				v := agents.sessions[sess.ID]
				v.ExpiresAt = time.Now().Add(-time.Second)
				agents.sessions[sess.ID] = v
				agents.mu.Unlock()
			case "session-scope":
				agents.mu.Lock()
				v := agents.sessions[sess.ID]
				v.WorkspaceID = primitive.NewObjectID()
				agents.sessions[sess.ID] = v
				agents.mu.Unlock()
			}
			result := models.AgentCostResult{StatusCode: 200, Body: json.RawMessage(`{"version":"1.120.0"}`)}
			require.Error(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, credential, result))
			require.Error(t, <-done)
		})
	}
}
func TestAgentCostResponsePersistenceBoundaryAndReadOnlyValidation(t *testing.T) {
	s, _, reg, sess, credential := costServiceFixture(t)
	ctx, cancel := context.WithTimeout(agentCostContext(t.Context(), reg.WorkspaceID, reg.EnvironmentID, reg.ID), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, _, err := s.Request(ctx, models.AgentCostRequest{Operation: "installInfo"}); done <- err }()
	task := waitCostTask(t, s, sess, credential)
	for _, result := range []models.AgentCostResult{
		{StatusCode: 200, Body: json.RawMessage(`{"version":"1.120.0","token":"secret"}`)},
		{StatusCode: 200, Body: json.RawMessage(`{"version":{"secret":"secret"}}`)},
		{StatusCode: 200, Body: json.RawMessage(`bad-json`)}, {ErrorCode: "arbitrary provider error"},
		{ErrorCode: "unavailable", Body: json.RawMessage(`{"token":"secret"}`)},
	} {
		require.ErrorIs(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, credential, result), ErrAgentCostInvalid)
	}
	require.NoError(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, credential, models.AgentCostResult{ErrorCode: "unauthorized"}))
	require.ErrorIs(t, <-done, ErrOpenCostUnauthorized)
	for _, req := range []models.AgentCostRequest{{Operation: "DELETE"}, {Operation: "installInfo", Aggregate: "namespace"}, {Operation: "allocation", Start: time.Now().Add(-8 * 24 * time.Hour), End: time.Now(), Aggregate: "container"}} {
		_, _, err := s.Request(ctx, req)
		require.Error(t, err)
	}
}
func TestAgentCostIntegrationExplicitTransportAndNoCredentialRelay(t *testing.T) {
	s, _, reg, _, _ := costServiceFixture(t)
	connections := repositories.NewIntegrationConnectionMemoryStore()
	integration := NewIntegrationConnectionService(connections, testCipher{"encrypted"}, FakeIntegrationAdapter{ProviderName: OpenCostProvider}).WithAgentCosts(s)
	request := models.CreateIntegrationConnectionRequest{Provider: OpenCostProvider, Name: "Private", Transport: "agent", AgentRegistrationID: reg.ID.Hex(), EnvironmentID: reg.EnvironmentID.Hex(), Credentials: map[string]string{"currency": "USD"}}
	response, err := integration.Create(t.Context(), reg.WorkspaceID, primitive.NewObjectID(), "create", request)
	require.NoError(t, err)
	require.Equal(t, "agent", response.Transport)
	require.Equal(t, reg.ID.Hex(), response.AgentRegistrationID)
	request.Credentials["token"] = "never-forward"
	_, err = integration.Create(t.Context(), reg.WorkspaceID, primitive.NewObjectID(), "token", request)
	require.Error(t, err)
	request.Transport = "direct"
	_, err = integration.Create(t.Context(), reg.WorkspaceID, primitive.NewObjectID(), "direct", request)
	require.Error(t, err)
}

func TestAgentCostAllocationRejectsUnknownProviderDataAndForeignAttribution(t *testing.T) {
	task := models.AgentCostTask{WorkspaceID: primitive.NewObjectID(), EnvironmentID: primitive.NewObjectID(), Namespace: "team-a", Request: models.AgentCostRequest{Operation: "allocation"}}
	app := primitive.NewObjectID()
	allocation := map[string]any{"properties": map[string]any{"namespace": "team-a", "labels": map[string]string{"kubeorch.io/workspace-id": task.WorkspaceID.Hex(), "kubeorch.io/environment-id": task.EnvironmentID.Hex(), "kubeorch.io/application-id": app.Hex()}}, "totalCost": 12.0}
	envelope := map[string]any{"data": []any{map[string]any{"allocation-0": allocation}}}
	body, _ := json.Marshal(envelope)
	require.True(t, validAgentCostBody(task, body))
	allocation["credential"] = "secret"
	body, _ = json.Marshal(envelope)
	require.False(t, validAgentCostBody(task, body))
	delete(allocation, "credential")
	properties := allocation["properties"].(map[string]any)
	properties["namespace"] = "foreign"
	body, _ = json.Marshal(envelope)
	require.False(t, validAgentCostBody(task, body))
	properties["namespace"] = "team-a"
	labels := properties["labels"].(map[string]string)
	labels["kubeorch.io/workspace-id"] = primitive.NewObjectID().Hex()
	body, _ = json.Marshal(envelope)
	require.False(t, validAgentCostBody(task, body))
	labels["kubeorch.io/workspace-id"] = task.WorkspaceID.Hex()
	labels["token"] = "secret"
	body, _ = json.Marshal(envelope)
	require.False(t, validAgentCostBody(task, body))
	delete(labels, "token")
	labels["kubeorch.io/application-id"] = ""
	body, _ = json.Marshal(envelope)
	require.False(t, validAgentCostBody(task, body))
}

type interruptedCostCompletionStore struct {
	*costTestStore
	attempts int
}

func (s *interruptedCostCompletionStore) Complete(ctx context.Context, task models.AgentCostTask, session primitive.ObjectID, result models.AgentCostResult, hash string, now time.Time) error {
	if err := s.costTestStore.Complete(ctx, task, session, result, hash, now); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts++
	current := s.items[task.ID]
	current.LeaseReleased = s.attempts > 1
	s.items[task.ID] = current
	if !current.LeaseReleased {
		return errors.New("slot cleanup unavailable")
	}
	return nil
}
func TestAgentCostResultConsumptionWaitsForDurableLeaseRelease(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(map[bool]string{false: "failed-cleanup", true: "retry-repairs"}[retry], func(t *testing.T) {
			s, _, reg, sess, credential := costServiceFixture(t)
			s.tasks = &interruptedCostCompletionStore{costTestStore: s.tasks.(*costTestStore)}
			ctx, cancel := context.WithTimeout(agentCostContext(t.Context(), reg.WorkspaceID, reg.EnvironmentID, reg.ID), 200*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { _, _, err := s.Request(ctx, models.AgentCostRequest{Operation: "installInfo"}); done <- err }()
			task := waitCostTask(t, s, sess, credential)
			result := models.AgentCostResult{StatusCode: 200, Body: json.RawMessage(`{"version":"1.120.0"}`)}
			require.Error(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, credential, result))
			if retry {
				require.NoError(t, s.Complete(t.Context(), sess.ID, reg.ID, task.ID, credential, result))
				require.NoError(t, <-done)
			} else {
				require.ErrorIs(t, <-done, ErrOpenCostDisconnected)
			}
		})
	}
}
