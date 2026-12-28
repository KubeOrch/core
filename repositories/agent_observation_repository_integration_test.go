package repositories

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestMongoObservationCASReplaySnapshotAndTenantIsolation(t *testing.T) {
	uri := os.Getenv("OBSERVATION_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set OBSERVATION_TEST_MONGO_URI for isolated Mongo integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()
	if err := client.Ping(ctx, nil); err != nil {
		t.Fatal(err)
	}
	database := client.Database("kubeorch_observe_test_" + primitive.NewObjectID().Hex())
	defer func() { _ = database.Drop(context.Background()) }()
	repositoryA, repositoryB := NewAgentObservationRepository(database), NewAgentObservationRepository(database)
	id := primitive.NewObjectID()
	workspace, environment, session := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	incoming := models.AgentObservedState{ID: id, RegistrationID: id, WorkspaceID: workspace, EnvironmentID: environment, SessionID: session, Sequence: 1, ReceivedAt: time.Now().UTC()}
	events := []models.AgentObservationEvent{{Type: "ADDED", Object: models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: "team-a", Name: "web", Fields: map[string]any{"phase": "Running"}}}}
	var wg sync.WaitGroup
	result := make(chan error, 2)
	for _, repository := range []*AgentObservationRepository{repositoryA, repositoryB} {
		wg.Add(1)
		go func(r *AgentObservationRepository) {
			defer wg.Done()
			_, err := r.Apply(ctx, incoming, events, true)
			result <- err
		}(repository)
	}
	wg.Wait()
	close(result)
	accepted, rejected := 0, 0
	for err := range result {
		if err == nil {
			accepted++
		} else if errors.Is(err, models.ErrAgentObservationReplay) {
			rejected++
		} else {
			t.Fatal(err)
		}
	}
	if accepted != 1 || rejected != 1 {
		t.Fatalf("CAS accepted=%d replay rejected=%d", accepted, rejected)
	}
	state, err := repositoryB.Get(ctx, workspace, environment, id)
	if err != nil || len(state.Objects) != 1 {
		t.Fatalf("projection not durable: %#v %v", state, err)
	}
	if _, err := repositoryB.Get(ctx, primitive.NewObjectID(), environment, id); !errors.Is(err, mongo.ErrNoDocuments) {
		t.Fatalf("wrong workspace leaked state: %v", err)
	}
	incoming.Sequence = 2
	state, err = repositoryA.Apply(ctx, incoming, nil, true)
	if err != nil || len(state.Objects) != 0 {
		t.Fatalf("empty snapshot did not reconcile: %#v %v", state, err)
	}
	if _, err := repositoryB.Apply(ctx, incoming, events, true); !errors.Is(err, models.ErrAgentObservationReplay) {
		t.Fatalf("old sequence not rejected: %v", err)
	}
	incoming.Sequence = 3
	incoming.WorkspaceID = primitive.NewObjectID()
	if _, err := repositoryA.Apply(ctx, incoming, events, true); err == nil {
		t.Fatal("other workspace overwrote source _id")
	}
}
