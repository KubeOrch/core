package repositories

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type WorkspaceInboxRepository struct {
	states, legacy *mongo.Collection
	ready          error
}

func NewWorkspaceInboxRepository(ctx context.Context, db *mongo.Database) *WorkspaceInboxRepository {
	r := &WorkspaceInboxRepository{states: db.Collection("workspace_inbox_states"), legacy: db.Collection("notifications")}
	_, r.ready = r.states.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "user_id", Value: 1}}, Options: options.Index().SetName("workspace_inbox_recipient").SetUnique(true)})
	return r
}
func (r *WorkspaceInboxRepository) Ready() bool { return r != nil && r.ready == nil }
func inboxError(err error) error {
	if errors.Is(err, mongo.ErrNoDocuments) || mongo.IsDuplicateKeyError(err) {
		return models.ErrWorkspaceInboxConflict
	}
	return err
}
func inboxStateID(w, u primitive.ObjectID) primitive.ObjectID {
	h := sha256.Sum256([]byte("workspace-inbox:v1:" + w.Hex() + ":" + u.Hex()))
	var id primitive.ObjectID
	copy(id[:], h[:12])
	return id
}
func EmptyWorkspaceInboxState(w, u primitive.ObjectID) models.WorkspaceInboxState {
	return models.WorkspaceInboxState{ID: inboxStateID(w, u), WorkspaceID: w, UserID: u, SchemaVersion: 1, Follows: []models.WorkspaceInboxFollow{}, ReadEventIDs: []primitive.ObjectID{}, Receipts: []models.WorkspaceInboxReceipt{}}
}
func inboxStateFilter(w, u primitive.ObjectID) bson.M {
	return bson.M{"_id": inboxStateID(w, u), "workspace_id": w, "user_id": u, "schema_version": 1}
}
func (r *WorkspaceInboxRepository) GetState(ctx context.Context, w, u primitive.ObjectID) (models.WorkspaceInboxState, error) {
	row := EmptyWorkspaceInboxState(w, u)
	if !r.Ready() || w.IsZero() || u.IsZero() {
		return row, models.ErrWorkspaceInboxUnavailable
	}
	filter := inboxStateFilter(w, u)
	filter["$expr"] = bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, models.WorkspaceInboxMaxBytes}}
	err := r.states.FindOne(ctx, filter).Decode(&row)
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return row, err
	}
	n, err := r.states.CountDocuments(ctx, bson.M{"$or": bson.A{bson.M{"_id": inboxStateID(w, u)}, bson.M{"workspace_id": w, "user_id": u}}}, options.Count().SetLimit(1))
	if err != nil {
		return row, err
	}
	if n != 0 {
		return row, models.ErrWorkspaceInboxUnavailable
	}
	return EmptyWorkspaceInboxState(w, u), nil
}
func (r *WorkspaceInboxRepository) ServerTime(ctx context.Context) (time.Time, error) {
	if !r.Ready() {
		return time.Time{}, models.ErrWorkspaceInboxUnavailable
	}
	var reply struct {
		LocalTime time.Time `bson:"localTime"`
	}
	if err := r.states.Database().RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&reply); err != nil {
		return time.Time{}, err
	}
	if reply.LocalTime.IsZero() {
		return time.Time{}, models.ErrWorkspaceInboxUnavailable
	}
	return reply.LocalTime.UTC().Truncate(time.Millisecond), nil
}

// SaveState writes one bounded document, so state revision, preference/read
// changes and the permanent operation receipt have one atomic commit point.
func (r *WorkspaceInboxRepository) SaveState(ctx context.Context, row models.WorkspaceInboxState, expected int64) error {
	if !r.Ready() || row.ID != inboxStateID(row.WorkspaceID, row.UserID) || row.Revision != expected+1 {
		return models.ErrWorkspaceInboxUnavailable
	}
	raw, err := bson.Marshal(row)
	if err != nil {
		return err
	}
	if len(raw) > models.WorkspaceInboxMaxBytes {
		return models.ErrWorkspaceInboxLimit
	}
	if expected == 0 {
		quotaFinish, quotaErr := AdmitMetadata(ctx, r.states, row.WorkspaceID, "inbox_recipients", &row, nil)
		if quotaErr != nil {
			return quotaErr
		}
		_, err = r.states.InsertOne(ctx, row)
		quotaFinish(err)
		err = AdmissionWriteError(err)
		return inboxError(err)
	}
	filter := inboxStateFilter(row.WorkspaceID, row.UserID)
	filter["revision"] = expected
	result, err := r.states.ReplaceOne(ctx, filter, row)
	if err != nil {
		return inboxError(err)
	}
	if result.MatchedCount != 1 {
		return models.ErrWorkspaceInboxConflict
	}
	return nil
}
