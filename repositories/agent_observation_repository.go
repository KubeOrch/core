package repositories

import (
	"context"
	"errors"
	"sync"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// AgentObservationRepository stores only observed summaries. It does not
// write applications, releases, plans, or Kubernetes resources.
type AgentObservationRepository struct{ collection *mongo.Collection }

func NewAgentObservationRepository(database *mongo.Database) *AgentObservationRepository {
	if database == nil {
		return &AgentObservationRepository{}
	}
	return &AgentObservationRepository{collection: database.Collection("agent_observed_state")}
}
func (r *AgentObservationRepository) Get(ctx context.Context, workspace, environment, registration primitive.ObjectID) (models.AgentObservedState, error) {
	var state models.AgentObservedState
	if r.collection == nil {
		return state, errors.New("observation store unavailable")
	}
	err := r.collection.FindOne(ctx, bson.M{"_id": registration, "workspace_id": workspace, "environment_id": environment}).Decode(&state)
	return state, err
}
func (r *AgentObservationRepository) Apply(ctx context.Context, incoming models.AgentObservedState, events []models.AgentObservationEvent, snapshot bool) (models.AgentObservedState, error) {
	if r.collection == nil {
		return incoming, errors.New("observation store unavailable")
	}
	for attempt := 0; attempt < 5; attempt++ {
		previous, err := r.Get(ctx, incoming.WorkspaceID, incoming.EnvironmentID, incoming.RegistrationID)
		if err != nil && err != mongo.ErrNoDocuments {
			return incoming, err
		}
		next, applyErr := models.ApplyObservationEvents(previous, incoming, events, snapshot)
		if applyErr != nil {
			return next, applyErr
		}
		if err == mongo.ErrNoDocuments {
			_, err = r.collection.InsertOne(ctx, next)
			if mongo.IsDuplicateKeyError(err) {
				continue
			}
			return next, err
		}
		result, updateErr := r.collection.ReplaceOne(ctx, bson.M{"_id": incoming.ID, "workspace_id": incoming.WorkspaceID, "environment_id": incoming.EnvironmentID, "revision": previous.Revision}, next)
		if updateErr != nil {
			return next, updateErr
		}
		if result.MatchedCount == 1 {
			return next, nil
		}
	}
	return incoming, models.ErrAgentObservationReplay
}

type MemoryAgentObservationStore struct {
	mu     sync.Mutex
	states map[primitive.ObjectID]models.AgentObservedState
}

func NewMemoryAgentObservationStore() *MemoryAgentObservationStore {
	return &MemoryAgentObservationStore{states: map[primitive.ObjectID]models.AgentObservedState{}}
}
func (r *MemoryAgentObservationStore) Get(_ context.Context, workspace, environment, registration primitive.ObjectID) (models.AgentObservedState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, ok := r.states[registration]
	if !ok || state.WorkspaceID != workspace || state.EnvironmentID != environment {
		return models.AgentObservedState{}, mongo.ErrNoDocuments
	}
	return state, nil
}
func (r *MemoryAgentObservationStore) Apply(_ context.Context, incoming models.AgentObservedState, events []models.AgentObservationEvent, snapshot bool) (models.AgentObservedState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	previous := r.states[incoming.RegistrationID]
	if !previous.ID.IsZero() && (previous.WorkspaceID != incoming.WorkspaceID || previous.EnvironmentID != incoming.EnvironmentID) {
		return incoming, errors.New("observation scope denied")
	}
	next, err := models.ApplyObservationEvents(previous, incoming, events, snapshot)
	if err == nil {
		r.states[incoming.RegistrationID] = next
	}
	return next, err
}
