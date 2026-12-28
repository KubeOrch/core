package repositories_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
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
	defer func() { _ = client.Disconnect(context.Background()) }()
	db := client.Database("kubeorch_cost_task_test_" + primitive.NewObjectID().Hex())
	defer func() { _ = db.Drop(context.Background()) }()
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
	active, err := db.Collection("agent_cost_slots").CountDocuments(ctx, bson.M{"expires_at": bson.M{"$gt": now}})
	require.NoError(t, err)
	require.Equal(t, int64(8), active)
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
	active, err = db.Collection("agent_cost_slots").CountDocuments(ctx, bson.M{"expires_at": bson.M{"$gt": now}})
	require.NoError(t, err)
	require.Equal(t, int64(7), active, "completed receipt still consumes capacity")
	// One freed lease is immediately reusable while all eight old receipts
	// remain. Concurrent old completion retries must not delete its replacement.
	replacement := task()
	require.NoError(t, b.Enqueue(ctx, replacement, now))
	replaced, err := b.Claim(ctx, reg, w, e, session, "team-a", now)
	require.NoError(t, err)
	require.NotNil(t, replaced)
	require.Equal(t, one.SlotKey, replaced.SlotKey)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := a.Complete(ctx, one, session, result, "same", now); err != nil {
				t.Errorf("old result replay: %v", err)
			}
		}()
	}
	wg.Wait()
	var replacementLease bson.M
	require.NoError(t, db.Collection("agent_cost_slots").FindOne(ctx, bson.M{"_id": one.SlotKey, "task_id": replacement.ID}).Decode(&replacementLease))
	active, err = db.Collection("agent_cost_slots").CountDocuments(ctx, bson.M{"expires_at": bson.M{"$gt": now}})
	require.NoError(t, err)
	require.Equal(t, int64(8), active)
	history, err := db.Collection("agent_cost_tasks").CountDocuments(ctx, bson.M{})
	require.NoError(t, err)
	require.Equal(t, int64(9), history)
	require.NoError(t, b.Complete(ctx, one, session, result, "same", now))
	require.ErrorIs(t, b.Complete(ctx, one, session, result, "different", now), repositories.ErrAgentCostResultConflict)
	require.ErrorIs(t, b.Complete(ctx, one, primitive.NewObjectID(), result, "same", now), repositories.ErrAgentCostTaskNotFound)
	require.ErrorIs(t, b.Complete(ctx, one, session, result, "same", now.Add(11*time.Second)), repositories.ErrAgentCostTaskNotFound)
	durable, err := repositories.NewAgentCostTaskRepository(db).Get(ctx, one.ID)
	require.NoError(t, err)
	require.Equal(t, "complete", durable.State)
	require.True(t, durable.LeaseReleased)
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

func TestAgentCostMongoInterruptedCompletionRepairsAndInsertFailureFailsClosed(t *testing.T) {
	uri := os.Getenv("AGENT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set AGENT_TEST_MONGO_URI for disposable Mongo fault boundaries")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer func() { _ = client.Disconnect(context.Background()) }()
	db := client.Database("kubeorch_cost_fault_test_" + primitive.NewObjectID().Hex())
	defer func() { _ = db.Drop(context.Background()) }()
	repo := repositories.NewAgentCostTaskRepository(db)
	require.NoError(t, repo.EnsureIndexes(ctx))
	now := time.Now().UTC().Truncate(time.Millisecond)
	reg, w, e, session := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	makeTask := func(at time.Time) models.AgentCostTask {
		return models.AgentCostTask{ID: primitive.NewObjectID(), RegistrationID: reg, WorkspaceID: w, EnvironmentID: e, Namespace: "team-a", State: "pending", Request: models.AgentCostRequest{Operation: "installInfo"}, ExpiresAt: at.Add(10 * time.Second), PurgeAt: at.Add(70 * time.Second)}
	}
	task := makeTask(now)
	require.NoError(t, repo.Enqueue(ctx, task, now))
	claimed, err := repo.Claim(ctx, reg, w, e, session, "team-a", now)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	result := models.AgentCostResult{StatusCode: 200, Body: json.RawMessage(`{"version":"1.120.0"}`)}
	// Simulate a process stopping after durable result write, before cleanup.
	_, err = db.Collection("agent_cost_tasks").UpdateOne(ctx, bson.M{"task_id": task.ID}, bson.M{"$set": bson.M{"state": "complete", "result": result, "result_hash": "same", "lease_released": false}})
	require.NoError(t, err)
	before, err := repo.Get(ctx, task.ID)
	require.NoError(t, err)
	require.False(t, before.LeaseReleased)
	restarted := repositories.NewAgentCostTaskRepository(db)
	require.NoError(t, restarted.Complete(ctx, *claimed, session, result, "same", now))
	after, err := restarted.Get(ctx, task.ID)
	require.NoError(t, err)
	require.True(t, after.LeaseReleased)
	// Simulate stopping after slot deletion but before release-flag write.
	_, err = db.Collection("agent_cost_tasks").UpdateOne(ctx, bson.M{"task_id": task.ID}, bson.M{"$set": bson.M{"lease_released": false}})
	require.NoError(t, err)
	next := makeTask(now)
	require.NoError(t, restarted.Enqueue(ctx, next, now))
	require.NoError(t, restarted.Complete(ctx, *claimed, session, result, "same", now))
	require.NoError(t, db.Collection("agent_cost_slots").FindOne(ctx, bson.M{"_id": claimed.SlotKey, "task_id": next.ID}).Err())
	// Missing leases are not permission to deliver work.
	_, err = db.Collection("agent_cost_slots").DeleteOne(ctx, bson.M{"task_id": next.ID})
	require.NoError(t, err)
	missing, err := repo.Claim(ctx, reg, w, e, session, "team-a", now)
	require.Error(t, err)
	require.Nil(t, missing)
	// Rejecting task publication after reservation retains a bounded lease; no
	// unpublished job can execute and expiry later permits safe slot reuse.
	require.NoError(t, db.RunCommand(ctx, bson.D{{Key: "collMod", Value: "agent_cost_tasks"}, {Key: "validator", Value: bson.M{"required_field_never_supplied": true}}}).Err())
	failed := makeTask(now)
	require.Error(t, restarted.Enqueue(ctx, failed, now))
	_, err = restarted.Get(ctx, failed.ID)
	require.ErrorIs(t, err, repositories.ErrAgentCostTaskNotFound)
	unpublished, err := repo.Claim(ctx, reg, w, e, session, "team-a", now)
	require.NoError(t, err)
	require.Nil(t, unpublished)
	require.NoError(t, db.Collection("agent_cost_slots").FindOne(ctx, bson.M{"task_id": failed.ID}).Err())
	require.NoError(t, db.RunCommand(ctx, bson.D{{Key: "collMod", Value: "agent_cost_tasks"}, {Key: "validator", Value: bson.M{}}}).Err())
	later := now.Add(11 * time.Second)
	fresh := makeTask(later)
	require.NoError(t, restarted.Enqueue(ctx, fresh, later))
	got, err := restarted.Claim(ctx, reg, w, e, session, "team-a", later)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, fresh.ID, got.ID)
}
