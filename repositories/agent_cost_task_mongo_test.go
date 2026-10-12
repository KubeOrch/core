package repositories_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentCostMongoEightSlotCASClaimReplayExpiryAndRestart(t *testing.T) {
	uri := os.Getenv("AGENT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set AGENT_TEST_MONGO_URI for disposable Mongo task concurrency test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer client.Disconnect(context.Background())
	db := client.Database("kubeorch_cost_task_test_" + primitive.NewObjectID().Hex())
	defer db.Drop(context.Background())
	a, b := repositories.NewAgentCostTaskRepository(db), repositories.NewAgentCostTaskRepository(db)
	require.NoError(t, a.EnsureIndexes(ctx))
	now := time.Now().UTC().Truncate(time.Millisecond)
	reg, w, e, session := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	task := func() models.AgentCostTask {
		return models.AgentCostTask{ID: primitive.NewObjectID(), RegistrationID: reg, WorkspaceID: w, EnvironmentID: e, Namespace: "team-a", ExpiresAt: now.Add(10 * time.Second), PurgeAt: now.Add(70 * time.Second), State: "pending", Request: models.AgentCostRequest{Operation: "installInfo"}}
	}
	var inserted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			repo := a
			if i%2 == 0 {
				repo = b
			}
			err := repo.Enqueue(ctx, task(), now)
			if err == nil {
				inserted.Add(1)
			} else if !errors.Is(err, repositories.ErrAgentCostQueueFull) {
				t.Errorf("unexpected enqueue error: %v", err)
			}
		}(i)
	}
	wg.Wait()
	require.Equal(t, int32(8), inserted.Load())
	foreign, err := b.Claim(ctx, reg, primitive.NewObjectID(), e, session, "team-a", now)
	require.NoError(t, err)
	require.Nil(t, foreign)
	foreign, err = b.Claim(ctx, reg, w, primitive.NewObjectID(), session, "team-a", now)
	require.NoError(t, err)
	require.Nil(t, foreign)
	foreign, err = b.Claim(ctx, reg, w, e, session, "other", now)
	require.NoError(t, err)
	require.Nil(t, foreign)
	var claimed atomic.Int32
	ids := sync.Map{}
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			repo := a
			if i%2 == 0 {
				repo = b
			}
			got, err := repo.Claim(ctx, reg, w, e, session, "team-a", now)
			if err != nil {
				t.Errorf("claim: %v", err)
				return
			}
			if got != nil {
				if _, dup := ids.LoadOrStore(got.ID, got); dup {
					t.Error("task claimed twice")
				}
				claimed.Add(1)
			}
		}(i)
	}
	wg.Wait()
	require.Equal(t, int32(8), claimed.Load())
	var one models.AgentCostTask
	ids.Range(func(_, value any) bool { one = *value.(*models.AgentCostTask); return false })
	result := models.AgentCostResult{StatusCode: 200, Body: json.RawMessage(`{"version":"1.120.0"}`)}
	require.NoError(t, a.Complete(ctx, one, session, result, "same", now))
	require.NoError(t, b.Complete(ctx, one, session, result, "same", now))
	require.ErrorIs(t, b.Complete(ctx, one, session, result, "different", now), repositories.ErrAgentCostResultConflict)
	require.ErrorIs(t, b.Complete(ctx, one, primitive.NewObjectID(), result, "same", now), repositories.ErrAgentCostTaskNotFound)
	require.ErrorIs(t, b.Complete(ctx, one, session, result, "same", now.Add(11*time.Second)), repositories.ErrAgentCostTaskNotFound)
	durable, err := repositories.NewAgentCostTaskRepository(db).Get(ctx, one.ID)
	require.NoError(t, err)
	require.Equal(t, "complete", durable.State)
	require.Equal(t, []byte(result.Body), []byte(durable.Result.Body))
	empty, err := a.Claim(ctx, reg, w, e, session, "team-a", now.Add(11*time.Second))
	require.NoError(t, err)
	require.Nil(t, empty)
	next := task()
	next.ExpiresAt = now.Add(20 * time.Second)
	next.PurgeAt = next.ExpiresAt.Add(time.Minute)
	require.NoError(t, b.Enqueue(ctx, next, now.Add(11*time.Second)))
	invalid := task()
	require.Error(t, a.Enqueue(ctx, invalid, now.Add(11*time.Second)), "expired enqueue accepted")
	next = task()
	next.ExpiresAt = now.Add(20 * time.Second)
	next.PurgeAt = next.ExpiresAt.Add(time.Minute)
	require.NoError(t, a.Enqueue(ctx, next, now.Add(11*time.Second)))
}
