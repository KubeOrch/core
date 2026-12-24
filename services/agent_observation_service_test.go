package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type observeFixture struct {
	agents       *services.MemoryAgentStore
	store        *repositories.MemoryAgentObservationStore
	service      *services.AgentObservationService
	reg          services.AgentRegistrationService
	registration models.AgentRegistration
	session      models.AgentSession
	credential   string
}

func newObserveFixture(t *testing.T) observeFixture {
	t.Helper()
	agents := services.NewMemoryAgentStore()
	registrationService := services.NewAgentRegistrationService(agents)
	r, secret, err := registrationService.Create(primitive.NewObjectID(), primitive.NewObjectID(), "team-a", "test", []string{"observe"})
	if err != nil {
		t.Fatal(err)
	}
	session, credential, err := registrationService.EnrollCredential(r.ID, secret)
	if err != nil {
		t.Fatal(err)
	}
	store := repositories.NewMemoryAgentObservationStore()
	return observeFixture{agents: agents, store: store, service: services.NewAgentObservationService(agents, store), reg: *registrationService, registration: r, session: session, credential: credential}
}
func (f observeFixture) batch(sequence uint64) models.AgentObservationBatch {
	return models.AgentObservationBatch{WorkspaceID: f.registration.WorkspaceID.Hex(), EnvironmentID: f.registration.EnvironmentID.Hex(), Capability: "observe", Sequence: sequence, Events: []models.AgentObservationEvent{{Type: "ADDED", Object: models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: "team-a", Name: "web", Fields: map[string]any{"phase": "Running"}}}}}
}

func TestObservationScopesCommandsAndRevocationFailClosed(t *testing.T) {
	f := newObserveFixture(t)
	for _, tc := range []struct {
		name   string
		change func(*models.AgentObservationBatch)
	}{
		{"workspace", func(b *models.AgentObservationBatch) { b.WorkspaceID = primitive.NewObjectID().Hex() }},
		{"environment", func(b *models.AgentObservationBatch) { b.EnvironmentID = primitive.NewObjectID().Hex() }},
		{"namespace", func(b *models.AgentObservationBatch) { b.Events[0].Object.Namespace = "team-b" }},
		{"cluster scope", func(b *models.AgentObservationBatch) { b.Events[0].Object.Namespace = "" }},
		{"resource", func(b *models.AgentObservationBatch) { b.Events[0].Object.Resource = "nodes" }},
		{"version", func(b *models.AgentObservationBatch) { b.Events[0].Object.GroupVersion = "fake/v1" }},
		{"command", func(b *models.AgentObservationBatch) { b.Capability = "exec" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := f.batch(1)
			tc.change(&b)
			if _, err := f.service.Ingest(context.Background(), f.session.ID, f.credential, b); !errors.Is(err, services.ErrObservationScope) {
				t.Fatalf("scope was allowed: %v", err)
			}
		})
	}
	if _, err := f.service.Ingest(context.Background(), f.session.ID, "bad-credential", f.batch(1)); !errors.Is(err, services.ErrAgentNotFound) {
		t.Fatalf("wrong credential accepted: %v", err)
	}
	if err := f.reg.Revoke(f.registration.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Ingest(context.Background(), f.session.ID, f.credential, f.batch(1)); !errors.Is(err, services.ErrAgentRevoked) {
		t.Fatalf("revocation ignored: %v", err)
	}
}

func TestObservationProjectionBecomesStaleWhenSessionResumes(t *testing.T) {
	f := newObserveFixture(t)
	ctx := context.Background()
	if _, err := f.service.Ingest(ctx, f.session.ID, f.credential, f.batch(1)); err != nil {
		t.Fatal(err)
	}
	state, err := f.service.Get(ctx, f.registration.WorkspaceID, f.registration.EnvironmentID, f.registration.ID)
	if err != nil || !state.Connected {
		t.Fatalf("initial projection: %v %+v", err, state)
	}
	if _, _, err := f.reg.ResumeCredentialContext(ctx, f.registration.ID, f.session.ID); err != nil {
		t.Fatal(err)
	}
	state, err = f.service.Get(ctx, f.registration.WorkspaceID, f.registration.EnvironmentID, f.registration.ID)
	if err != nil || state.Connected || !state.Stale {
		t.Fatalf("old projection fresh after resume: %v %+v", err, state)
	}
	if _, err = f.service.Ingest(ctx, f.session.ID, f.credential, f.batch(2)); !errors.Is(err, services.ErrAgentRevoked) {
		t.Fatalf("old session ingest accepted: %v", err)
	}
}

func TestObservationRedactionSnapshotReconciliationFreshnessAndTenantIsolation(t *testing.T) {
	f := newObserveFixture(t)
	batch := f.batch(1)
	batch.Events[0].Object.Fields["spec"] = map[string]any{"password": "sensitive-value"}
	batch.Events[0].Object.Fields["data"] = map[string]any{"innocent": "sensitive-value"}
	batch.Events[0].Object.Fields["message"] = "sensitive-value"
	batch.Events[0].Object.Labels = map[string]string{"app": "web", "arbitrary": "sensitive-value"}
	batch.Events[0].Object.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "sensitive-value"}
	batch.Events[0].Object.ObservedAt = time.Now().Add(48 * time.Hour)
	state, err := f.service.Ingest(context.Background(), f.session.ID, f.credential, batch)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(state)
	if strings.Contains(string(encoded), "sensitive-value") {
		t.Fatalf("secret persisted: %s", encoded)
	}
	if state.Objects[0].ObservedAt.After(time.Now().Add(time.Second)) {
		t.Fatal("untrusted agent timestamp retained")
	}
	if _, err = f.service.Get(context.Background(), primitive.NewObjectID(), f.registration.EnvironmentID, f.registration.ID); err == nil {
		t.Fatal("workspace boundary ignored")
	}
	state.ReceivedAt = time.Now().Add(-3 * time.Minute)
	state.Sequence++
	if _, err = f.store.Apply(context.Background(), state, nil, false); err != nil {
		t.Fatal(err)
	}
	read, err := f.service.Get(context.Background(), f.registration.WorkspaceID, f.registration.EnvironmentID, f.registration.ID)
	if err != nil || !read.Stale || read.Connected {
		t.Fatalf("old state reported fresh: %#v %v", read, err)
	}
	batch = f.batch(3)
	batch.Snapshot = true
	batch.Events = nil
	state, err = f.service.Ingest(context.Background(), f.session.ID, f.credential, batch)
	if err != nil || len(state.Objects) != 0 {
		t.Fatalf("empty snapshot did not reconcile: %#v %v", state, err)
	}
}

func TestObservationReplayIsAtomicAcrossConcurrentHandlers(t *testing.T) {
	f := newObserveFixture(t)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.service.Ingest(context.Background(), f.session.ID, f.credential, f.batch(1))
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	accepted, rejected := 0, 0
	for err := range results {
		if err == nil {
			accepted++
		} else if errors.Is(err, services.ErrAgentReplay) {
			rejected++
		} else {
			t.Fatal(err)
		}
	}
	if accepted != 1 || rejected != 1 {
		t.Fatalf("non-atomic replay guard: accepted=%d rejected=%d", accepted, rejected)
	}
}

func TestObservationExpiryAndCurrentCapabilityAreRechecked(t *testing.T) {
	f := newObserveFixture(t)
	session := f.session
	session.ExpiresAt = time.Now().Add(-time.Second)
	if err := f.agents.PutSession(session); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Ingest(context.Background(), f.session.ID, f.credential, f.batch(1)); !errors.Is(err, services.ErrAgentExpired) {
		t.Fatalf("expired source accepted: %v", err)
	}
	session.ExpiresAt = time.Now().Add(time.Minute)
	if err := f.agents.PutSession(session); err != nil {
		t.Fatal(err)
	}
	registration, _ := f.agents.GetRegistration(f.registration.ID)
	registration.Capabilities = []string{"metrics"}
	if err := f.agents.PutRegistration(registration); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Ingest(context.Background(), f.session.ID, f.credential, f.batch(1)); !errors.Is(err, services.ErrAgentCapability) {
		t.Fatalf("capability demotion ignored: %v", err)
	}
}
