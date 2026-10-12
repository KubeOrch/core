package services

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type replayFailureStore struct {
	*repositories.IntegrationConnectionMemoryStore
	inserted bool
}

func (s *replayFailureStore) FindIdempotent(context.Context, primitive.ObjectID, primitive.ObjectID, string) (models.IntegrationConnection, error) {
	return models.IntegrationConnection{}, errors.New("durable replay lookup failed")
}
func (s *replayFailureStore) Insert(ctx context.Context, item models.IntegrationConnection) error {
	s.inserted = true
	return s.IntegrationConnectionMemoryStore.Insert(ctx, item)
}

func TestIntegrationDurableReplayLookupFailureDoesNotCreate(t *testing.T) {
	store := &replayFailureStore{IntegrationConnectionMemoryStore: repositories.NewIntegrationConnectionMemoryStore()}
	service := NewIntegrationConnectionService(store, testCipher{"encrypted"})
	_, err := service.Create(context.Background(), primitive.NewObjectID(), primitive.NewObjectID(), "replay-key", models.CreateIntegrationConnectionRequest{Provider: "fixture", Name: "Costs"})
	require.ErrorContains(t, err, "durable replay lookup failed")
	assert.False(t, store.inserted)
}

type barrierIntegrationAdapter struct {
	ready   chan struct{}
	release chan struct{}
}

func (a *barrierIntegrationAdapter) Provider() string { return "fixture" }
func (a *barrierIntegrationAdapter) Check(ctx context.Context, _ map[string]string) (IntegrationCheckResult, error) {
	select {
	case a.ready <- struct{}{}:
	case <-ctx.Done():
		return IntegrationCheckResult{}, ctx.Err()
	}
	select {
	case <-a.release:
		return IntegrationCheckResult{Status: models.IntegrationHealthy}, nil
	case <-ctx.Done():
		return IntegrationCheckResult{}, ctx.Err()
	}
}

func verifyIntegrationConcurrentDurableReplay(t *testing.T, store IntegrationConnectionStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	workspaceID, actorID := primitive.NewObjectID(), primitive.NewObjectID()
	request := models.CreateIntegrationConnectionRequest{Provider: "fixture", Name: "Costs"}
	adapter := &barrierIntegrationAdapter{ready: make(chan struct{}, 2), release: make(chan struct{})}
	left, right := NewIntegrationConnectionService(store, testCipher{"enc"}, adapter), NewIntegrationConnectionService(store, testCipher{"enc"}, adapter)
	type result struct {
		response models.IntegrationConnectionResponse
		err      error
	}
	results := make(chan result, 2)
	for _, service := range []*IntegrationConnectionService{left, right} {
		go func(service *IntegrationConnectionService) {
			response, err := service.Create(ctx, workspaceID, actorID, "shared-key", request)
			results <- result{response, err}
		}(service)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-adapter.ready:
		case <-ctx.Done():
			t.Fatal("concurrent callers did not reach create")
		}
	}
	close(adapter.release)
	one, two := <-results, <-results
	require.NoError(t, one.err)
	require.NoError(t, two.err)
	assert.Equal(t, one.response.ID, two.response.ID)
	restarted := NewIntegrationConnectionService(store, testCipher{"enc"})
	response, err := restarted.Create(ctx, workspaceID, actorID, "shared-key", request)
	require.NoError(t, err)
	assert.Equal(t, one.response.ID, response.ID)
	request.Name = "Different request"
	_, err = restarted.Create(ctx, workspaceID, actorID, "shared-key", request)
	assert.ErrorIs(t, err, ErrInvalidIntegration)
	items, err := store.List(ctx, workspaceID)
	require.NoError(t, err)
	assert.Len(t, items, 1)
}

func TestIntegrationConcurrentMemoryReplay(t *testing.T) {
	verifyIntegrationConcurrentDurableReplay(t, repositories.NewIntegrationConnectionMemoryStore())
}

func TestIntegrationConcurrentMongoReplay(t *testing.T) {
	uri := os.Getenv("KUBEORCH_INTEGRATION_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set KUBEORCH_INTEGRATION_TEST_MONGO_URI for isolated Mongo acceptance")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Disconnect(cleanupCtx)
	})
	db := client.Database("kubeorch_integration_test_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(cleanupCtx)
	})
	collection := db.Collection("integration_connections")
	_, err = collection.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "created_by", Value: 1}, {Key: "idempotency_key", Value: 1}}, Options: options.Index().SetUnique(true).SetPartialFilterExpression(bson.M{"idempotency_key": bson.M{"$exists": true}})})
	require.NoError(t, err)
	verifyIntegrationConcurrentDurableReplay(t, repositories.NewIntegrationConnectionRepository(collection))
}
