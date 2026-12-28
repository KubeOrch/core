package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestLiveResourceGrantRemovalEmptyAndWideningWithoutSessionExpansion(t *testing.T) {
	ctx := context.Background()
	store := services.NewMemoryAgentStore()
	agents := services.NewAgentRegistrationService(store)
	pods := models.AgentResource{Version: "v1", Resource: "pods"}
	svcs := models.AgentResource{Version: "v1", Resource: "services"}
	maps := models.AgentResource{Version: "v1", Resource: "configmaps"}
	originalBound := []models.AgentResource{pods, svcs}
	r, secret, err := agents.CreateScopedContext(ctx, primitive.NewObjectID(), primitive.NewObjectID(), "observed", "agent", []string{"observe"}, originalBound)
	if err != nil {
		t.Fatal(err)
	}
	session, bearer, err := agents.EnrollCredentialContext(ctx, r.ID, secret)
	if err != nil {
		t.Fatal(err)
	}
	observations := services.NewAgentObservationService(store, repositories.NewMemoryAgentObservationStore())
	batch := func(resource string, sequence uint64) models.AgentObservationBatch {
		return models.AgentObservationBatch{WorkspaceID: r.WorkspaceID.Hex(), EnvironmentID: r.EnvironmentID.Hex(), Capability: "observe", Sequence: sequence, Events: []models.AgentObservationEvent{{Type: "ADDED", Object: models.AgentObservedObject{Namespace: r.Namespace, GroupVersion: "v1", Resource: resource, Name: "fixture"}}}}
	}
	if _, err = observations.IngestMTLS(ctx, session.ID, r.ID, bearer, batch("pods", 1)); err != nil {
		t.Fatal(err)
	}
	registration, _ := store.GetRegistration(r.ID)
	registration.Resources = []models.AgentResource{svcs}
	if err = store.PutRegistration(registration); err != nil {
		t.Fatal(err)
	}
	if _, err = observations.IngestMTLS(ctx, session.ID, r.ID, bearer, batch("pods", 2)); !errors.Is(err, services.ErrObservationScope) {
		t.Fatalf("removed type accepted by existing session: %v", err)
	}
	response, err := agents.HeartbeatMTLSContext(ctx, session.ID, r.ID, bearer, 1)
	if err != nil || !reflect.DeepEqual(response.Resources, []models.AgentResource{svcs}) {
		t.Fatalf("heartbeat did not narrow: %#v %v", response.Resources, err)
	}
	registration.Resources = []models.AgentResource{svcs, maps}
	if err := store.PutRegistration(registration); err != nil {
		t.Fatal(err)
	}
	response, err = agents.HeartbeatMTLSContext(ctx, session.ID, r.ID, bearer, 2)
	if err != nil || !reflect.DeepEqual(response.Resources, []models.AgentResource{svcs}) {
		t.Fatalf("registration widening expanded session: %#v %v", response.Resources, err)
	}
	if _, err = observations.IngestMTLS(ctx, session.ID, r.ID, bearer, batch("configmaps", 2)); !errors.Is(err, services.ErrObservationScope) {
		t.Fatalf("new type exceeded enrollment upper bound: %v", err)
	}
	if _, err = observations.IngestMTLS(ctx, session.ID, r.ID, bearer, batch("services", 2)); err != nil {
		t.Fatalf("retained type denied: %v", err)
	}
	registration.Resources = []models.AgentResource{}
	if err := store.PutRegistration(registration); err != nil {
		t.Fatal(err)
	}
	response, err = agents.HeartbeatMTLSContext(ctx, session.ID, r.ID, bearer, 3)
	if err != nil || response.Resources == nil || len(response.Resources) != 0 {
		t.Fatalf("empty registration not deny-all: %#v %v", response.Resources, err)
	}
	encoded, _ := json.Marshal(response)
	if !strings.Contains(string(encoded), `"resources":[]`) {
		t.Fatal("heartbeat empty resources encoded as legacy null")
	}
	if _, err = observations.IngestMTLS(ctx, session.ID, r.ID, bearer, batch("services", 3)); !errors.Is(err, services.ErrObservationScope) {
		t.Fatalf("explicit empty grant allowed resource: %v", err)
	}
	persisted, _ := store.GetSession(session.ID)
	if !reflect.DeepEqual(persisted.Resources, originalBound) {
		t.Fatal("original enrollment upper bound was mutated")
	}
	// Nil is the legacy registration fallback, still bounded by the original session.
	registration.Resources = nil
	if err := store.PutRegistration(registration); err != nil {
		t.Fatal(err)
	}
	response, err = agents.HeartbeatMTLSContext(ctx, session.ID, r.ID, bearer, 4)
	if err != nil || !reflect.DeepEqual(response.Resources, originalBound) {
		t.Fatalf("legacy fallback lost original bound: %#v %v", response.Resources, err)
	}
	if _, err = observations.IngestMTLS(ctx, session.ID, r.ID, bearer, batch("configmaps", 3)); !errors.Is(err, services.ErrObservationScope) {
		t.Fatalf("legacy fallback expanded session: %v", err)
	}
}

func TestLiveObserveCapabilityRemovalPreservesCostsWithoutSessionExpansion(t *testing.T) {
	ctx := context.Background()
	store := services.NewMemoryAgentStore()
	agents := services.NewAgentRegistrationService(store)
	r, secret, err := agents.CreateScopedContext(ctx, primitive.NewObjectID(), primitive.NewObjectID(), "observed", "agent", []string{"observe"}, []models.AgentResource{{Version: "v1", Resource: "pods"}})
	if err != nil {
		t.Fatal(err)
	}
	session, bearer, err := agents.EnrollCredentialContext(ctx, r.ID, secret)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a persisted mixed Observe/cost fixture. The companion feature owns
	// costs.read creation; this test exercises shared authorization independently.
	session.Capabilities = []string{"observe", "costs.read"}
	if err := store.PutSession(session); err != nil {
		t.Fatal(err)
	}
	registration, _ := store.GetRegistration(r.ID)
	registration.Capabilities = []string{"costs.read"}
	if err := store.PutRegistration(registration); err != nil {
		t.Fatal(err)
	}
	response, err := agents.HeartbeatMTLSContext(ctx, session.ID, r.ID, bearer, 1)
	if err != nil || !reflect.DeepEqual(response.Capabilities, []string{"costs.read"}) {
		t.Fatalf("heartbeat did not remove Observe: %#v %v", response.Capabilities, err)
	}
	response, _, err = agents.AuthorizeSessionContext(ctx, session.ID, r.ID, bearer)
	if err != nil || !reflect.DeepEqual(response.Capabilities, []string{"costs.read"}) {
		t.Fatalf("shared auth did not remove Observe: %#v %v", response.Capabilities, err)
	}
	registration.Capabilities = []string{"costs.read", "metrics"}
	if err := store.PutRegistration(registration); err != nil {
		t.Fatal(err)
	}
	response, err = agents.HeartbeatMTLSContext(ctx, session.ID, r.ID, bearer, 2)
	if err != nil || !reflect.DeepEqual(response.Capabilities, []string{"costs.read"}) {
		t.Fatalf("new registration capability expanded original session: %#v %v", response.Capabilities, err)
	}
	persisted, _ := store.GetSession(session.ID)
	if !reflect.DeepEqual(persisted.Capabilities, []string{"observe", "costs.read"}) {
		t.Fatal("stored original capability bound changed")
	}
	registration.Capabilities = []string{}
	if err := store.PutRegistration(registration); err != nil {
		t.Fatal(err)
	}
	response, err = agents.HeartbeatMTLSContext(ctx, session.ID, r.ID, bearer, 3)
	if err != nil || response.Capabilities == nil || len(response.Capabilities) != 0 {
		t.Fatalf("empty capability grant not denied: %#v %v", response.Capabilities, err)
	}
}
