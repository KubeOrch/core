package repositories

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"strconv"
	"time"
)

var ErrAgentCostQueueFull = errors.New("agent cost queue full")
var ErrAgentCostTaskNotFound = errors.New("agent cost task not found")
var ErrAgentCostResultConflict = errors.New("agent cost result conflict")

type AgentCostTaskRepository struct{ tasks, slots *mongo.Collection }

func NewAgentCostTaskRepository(db *mongo.Database) *AgentCostTaskRepository {
	if db == nil {
		return &AgentCostTaskRepository{}
	}
	return &AgentCostTaskRepository{tasks: db.Collection("agent_cost_tasks"), slots: db.Collection("agent_cost_slots")}
}
func (r *AgentCostTaskRepository) EnsureIndexes(ctx context.Context) error {
	if r.tasks == nil || r.slots == nil {
		return errors.New("agent cost persistence unavailable")
	}
	_, err := r.tasks.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "task_id", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "registration_id", Value: 1}, {Key: "state", Value: 1}, {Key: "expires_at", Value: 1}}},
		{Keys: bson.D{{Key: "purge_at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
	})
	if err != nil {
		return err
	}
	_, err = r.slots.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "purge_at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)})
	return err
}

// Slots are a bounded in-flight semaphore separate from task/result history.
// Reserve a lease before publishing a task; completed receipts do not consume
// capacity. Reservation and expired replacement are atomic across instances.
func (r *AgentCostTaskRepository) Enqueue(ctx context.Context, t models.AgentCostTask, now time.Time) error {
	if t.ID.IsZero() || t.RegistrationID.IsZero() || t.WorkspaceID.IsZero() || t.EnvironmentID.IsZero() || t.Namespace == "" || t.State != "pending" || !t.SessionID.IsZero() || t.Result != nil || t.ResultHash != "" || t.LeaseReleased || !t.ExpiresAt.After(now) || t.ExpiresAt.After(now.Add(12*time.Second)) || t.PurgeAt != t.ExpiresAt.Add(time.Minute) {
		return errors.New("invalid agent cost task")
	}
	if r.tasks == nil || r.slots == nil {
		return errors.New("agent cost persistence unavailable")
	}
	for slot := 0; slot < models.AgentCostQueueSlots; slot++ {
		t.SlotKey = t.RegistrationID.Hex() + "." + strconv.Itoa(slot)
		lease := bson.M{"_id": t.SlotKey, "task_id": t.ID, "expires_at": t.ExpiresAt, "purge_at": t.PurgeAt}
		_, err := r.slots.InsertOne(ctx, lease)
		if err != nil {
			if !mongo.IsDuplicateKeyError(err) {
				return err
			}
			res, replaceErr := r.slots.ReplaceOne(ctx, bson.M{"_id": t.SlotKey, "expires_at": bson.M{"$lte": now}}, lease)
			if replaceErr != nil {
				return replaceErr
			}
			if res.MatchedCount != 1 {
				continue
			}
		}
		// If the insert outcome is ambiguous, retain the lease until deadline:
		// a published task can never outlive a slot reservation accidentally freed.
		_, err = r.tasks.InsertOne(ctx, t)
		return err
	}
	return ErrAgentCostQueueFull
}
func (r *AgentCostTaskRepository) Claim(ctx context.Context, reg, workspace, environment, session primitive.ObjectID, namespace string, now time.Time) (*models.AgentCostTask, error) {
	if r.tasks == nil || r.slots == nil {
		return nil, errors.New("agent cost persistence unavailable")
	}
	var task models.AgentCostTask
	err := r.tasks.FindOneAndUpdate(ctx, bson.M{"registration_id": reg, "workspace_id": workspace, "environment_id": environment, "namespace": namespace, "slot_key": bson.M{"$type": "string", "$ne": ""}, "state": "pending", "expires_at": bson.M{"$gt": now}}, bson.M{"$set": bson.M{"state": "claimed", "session_id": session}}, options.FindOneAndUpdate().SetReturnDocument(options.After).SetSort(bson.D{{Key: "expires_at", Value: 1}})).Decode(&task)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Repeat the lease binding at delivery. Missing/expired/foreign leases and
	// lookup failure consume no permission to execute a job.
	if err = r.slots.FindOne(ctx, bson.M{"_id": task.SlotKey, "task_id": task.ID, "expires_at": bson.M{"$gt": now}}).Err(); err != nil {
		return nil, err
	}
	return &task, nil
}
func (r *AgentCostTaskRepository) Get(ctx context.Context, id primitive.ObjectID) (models.AgentCostTask, error) {
	var task models.AgentCostTask
	if r.tasks == nil || r.slots == nil {
		return task, errors.New("agent cost persistence unavailable")
	}
	err := r.tasks.FindOne(ctx, bson.M{"task_id": id}).Decode(&task)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return task, ErrAgentCostTaskNotFound
	}
	return task, err
}
func (r *AgentCostTaskRepository) Complete(ctx context.Context, t models.AgentCostTask, session primitive.ObjectID, result models.AgentCostResult, digest string, now time.Time) error {
	if r.tasks == nil || r.slots == nil {
		return errors.New("agent cost persistence unavailable")
	}
	filter := bson.M{"task_id": t.ID, "registration_id": t.RegistrationID, "workspace_id": t.WorkspaceID, "environment_id": t.EnvironmentID, "namespace": t.Namespace, "session_id": session, "state": "claimed", "expires_at": bson.M{"$gt": now}}
	_, err := r.tasks.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"state": "complete", "result": result, "result_hash": digest}})
	if err != nil {
		return err
	}
	prior, err := r.Get(ctx, t.ID)
	if err != nil {
		return err
	}
	if prior.SessionID != session || prior.SlotKey == "" || !prior.ExpiresAt.After(now) {
		return ErrAgentCostTaskNotFound
	}
	if prior.State == "complete" && prior.ResultHash == digest {
		// Always reattempt cleanup, including identical result retries after an
		// interrupted durable write. taskID CAS cannot remove a replacement lease.
		if _, err = r.slots.DeleteOne(ctx, bson.M{"_id": prior.SlotKey, "task_id": prior.ID}); err != nil {
			return err
		}
		released, err := r.tasks.UpdateOne(ctx, bson.M{"task_id": prior.ID, "session_id": session, "state": "complete", "result_hash": digest, "expires_at": bson.M{"$gt": now}}, bson.M{"$set": bson.M{"lease_released": true}})
		if err != nil {
			return err
		}
		if released.MatchedCount != 1 {
			return ErrAgentCostTaskNotFound
		}
		return nil
	}
	return ErrAgentCostResultConflict
}
