package repositories

import (
	"context"
	"errors"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var ErrBuildConflict = errors.New("build state conflict")

type WorkspaceBuildRepository struct{ Collection *mongo.Collection }

func NewWorkspaceBuildRepository(db *mongo.Database) *WorkspaceBuildRepository {
	return &WorkspaceBuildRepository{Collection: db.Collection("workspace_build_jobs")}
}
func (r *WorkspaceBuildRepository) EnsureIndexes(ctx context.Context) error {
	_, err := r.Collection.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "actor_id", Value: 1}, {Key: "creation_key", Value: 1}}, Options: options.Index().SetUnique(true).SetName("build_creation_key")},
		{Keys: bson.D{{Key: "workspace_id", Value: 1}}, Options: options.Index().SetUnique(true).SetName("one_active_workspace_build").SetPartialFilterExpression(bson.M{"active": true})},
		{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "application_id", Value: 1}, {Key: "_id", Value: -1}}},
	})
	return err
}
func (r *WorkspaceBuildRepository) Create(ctx context.Context, j *models.WorkspaceBuildJob) error {
	quotaFinish, quotaErr := AdmitMetadata(ctx, r.Collection, j.WorkspaceID, "build_jobs", j, nil)
	if quotaErr != nil {
		return quotaErr
	}
	_, err := r.Collection.InsertOne(ctx, j)
	quotaFinish(err)
	err = AdmissionWriteError(err)
	if mongo.IsDuplicateKeyError(err) {
		return ErrBuildConflict
	}
	return err
}
func (r *WorkspaceBuildRepository) Existing(ctx context.Context, w, u primitive.ObjectID, key string) (*models.WorkspaceBuildJob, error) {
	var j models.WorkspaceBuildJob
	err := r.Collection.FindOne(ctx, bson.M{"workspace_id": w, "actor_id": u, "creation_key": key}).Decode(&j)
	return &j, err
}
func (r *WorkspaceBuildRepository) Get(ctx context.Context, w, a, id primitive.ObjectID) (*models.WorkspaceBuildJob, error) {
	var j models.WorkspaceBuildJob
	err := r.Collection.FindOne(ctx, bson.M{"workspace_id": w, "application_id": a, "_id": id}).Decode(&j)
	return &j, err
}
func (r *WorkspaceBuildRepository) List(ctx context.Context, w, a primitive.ObjectID, limit int, before primitive.ObjectID) ([]models.WorkspaceBuildJob, error) {
	filter := bson.M{"workspace_id": w, "application_id": a}
	if !before.IsZero() {
		filter["_id"] = bson.M{"$lt": before}
	}
	cur, err := r.Collection.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "_id", Value: -1}}).SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = cur.Close(ctx) }()
	jobs := []models.WorkspaceBuildJob{}
	err = cur.All(ctx, &jobs)
	return jobs, err
}
func buildLiveLease(id primitive.ObjectID, token, status string) bson.M {
	return bson.M{"_id": id, "lease_token": token, "status": status, "cancel_requested": false, "$expr": bson.M{"$gt": bson.A{"$lease_until", "$$NOW"}}}
}
func buildLeaseUpdate(token, status string) bson.M {
	return bson.M{"status": status, "lease_token": token, "lease_until": bson.M{"$dateAdd": bson.M{"startDate": "$$NOW", "unit": "second", "amount": 30}}, "updated_at": "$$NOW", "revision": bson.M{"$add": bson.A{"$revision", 1}}}
}
func (r *WorkspaceBuildRepository) Claim(ctx context.Context, token string) (*models.WorkspaceBuildJob, error) {
	var j models.WorkspaceBuildJob
	err := r.Collection.FindOneAndUpdate(ctx, bson.M{"status": "queued", "active": true, "cancel_requested": false}, mongo.Pipeline{{{Key: "$set", Value: buildLeaseUpdate(token, "running")}}}, options.FindOneAndUpdate().SetSort(bson.D{{Key: "_id", Value: 1}}).SetReturnDocument(options.After)).Decode(&j)
	return &j, err
}
func (r *WorkspaceBuildRepository) Heartbeat(ctx context.Context, id primitive.ObjectID, token, status string) error {
	result, err := r.Collection.UpdateOne(ctx, buildLiveLease(id, token, status), mongo.Pipeline{{{Key: "$set", Value: bson.M{"lease_until": bson.M{"$dateAdd": bson.M{"startDate": "$$NOW", "unit": "second", "amount": 30}}, "updated_at": "$$NOW"}}}})
	if err == nil && result.MatchedCount != 1 {
		return ErrBuildConflict
	}
	return err
}
func (r *WorkspaceBuildRepository) Stage(ctx context.Context, id primitive.ObjectID, token, stage string) error {
	result, err := r.Collection.UpdateOne(ctx, buildLiveLease(id, token, "running"), bson.M{"$set": bson.M{"stage": stage, "updated_at": time.Now().UTC()}, "$inc": bson.M{"revision": 1}, "$push": bson.M{"events": models.WorkspaceBuildEvent{Stage: stage, Code: "started", At: time.Now().UTC()}}})
	if err == nil && result.MatchedCount != 1 {
		return ErrBuildConflict
	}
	return err
}
func (r *WorkspaceBuildRepository) ImageReady(ctx context.Context, id primitive.ObjectID, token, image, digest string) error {
	result, err := r.Collection.UpdateOne(ctx, buildLiveLease(id, token, "running"), bson.M{"$set": bson.M{"image": image, "image_digest": digest, "stage": "image_ready", "updated_at": time.Now().UTC()}, "$inc": bson.M{"revision": 1}})
	if err == nil && result.MatchedCount != 1 {
		return ErrBuildConflict
	}
	return err
}
func (r *WorkspaceBuildRepository) ClaimPublication(ctx context.Context, w, a, id primitive.ObjectID, token string, retry bool, expectedRevision int64) (*models.WorkspaceBuildJob, error) {
	filter := bson.M{"workspace_id": w, "application_id": a, "_id": id, "image_digest": bson.M{"$ne": ""}, "cancel_requested": false}
	if retry {
		filter["status"] = "failed"
		filter["active"] = false
		filter["revision"] = expectedRevision
	} else {
		filter = buildLiveLease(id, token, "running")
		filter["image_digest"] = bson.M{"$ne": ""}
	}
	set := buildLeaseUpdate(token, "publishing")
	set["active"] = true
	set["stage"] = "publication"
	var j models.WorkspaceBuildJob
	err := r.Collection.FindOneAndUpdate(ctx, filter, mongo.Pipeline{{{Key: "$set", Value: set}}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&j)
	if mongo.IsDuplicateKeyError(err) {
		return nil, ErrBuildConflict
	}
	return &j, err
}
func (r *WorkspaceBuildRepository) Finish(ctx context.Context, id primitive.ObjectID, token, status string, pub *models.BuildPublicationResult, code string) error {
	filter := bson.M{"_id": id, "lease_token": token, "status": bson.M{"$in": []string{"running", "publishing"}}, "$expr": bson.M{"$gt": bson.A{"$lease_until", "$$NOW"}}}
	if status == "completed" {
		filter["status"] = "publishing"
		filter["cancel_requested"] = false
	}
	set := bson.M{"status": status, "active": false, "publication": pub, "updated_at": time.Now().UTC()}
	unset := bson.M{"lease_token": "", "lease_until": ""}
	if status == "completed" {
		unset["failure_code"] = ""
	} else {
		set["failure_code"] = code
	}
	result, err := r.Collection.UpdateOne(ctx, filter, bson.M{"$set": set, "$unset": unset, "$inc": bson.M{"revision": 1}, "$push": bson.M{"events": models.WorkspaceBuildEvent{Stage: status, Code: code, At: time.Now().UTC()}}})
	if err == nil && result.MatchedCount != 1 {
		return ErrBuildConflict
	}
	return err
}
func (r *WorkspaceBuildRepository) Cancel(ctx context.Context, w, a, id primitive.ObjectID, expectedRevision int64) error {
	filter := bson.M{"workspace_id": w, "application_id": a, "_id": id, "revision": expectedRevision, "cancel_requested": false, "status": bson.M{"$in": []string{"queued", "running"}}}
	result, err := r.Collection.UpdateOne(ctx, filter, mongo.Pipeline{{{Key: "$set", Value: bson.M{"cancel_requested": true, "status": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$status", "queued"}}, "cancelled", "$status"}}, "active": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$status", "queued"}}, false, "$active"}}, "updated_at": "$$NOW", "revision": bson.M{"$add": bson.A{"$revision", 1}}}}}})
	if err == nil && result.MatchedCount != 1 {
		return ErrBuildConflict
	}
	return err
}

// Expiry never re-executes a build: an interrupted push can have an unknown
// external outcome. Only a durably recorded digest permits publication retry.
func (r *WorkspaceBuildRepository) RecoverExpired(ctx context.Context) error {
	_, err := r.Collection.UpdateMany(ctx, bson.M{"status": bson.M{"$in": []string{"running", "publishing"}}, "$expr": bson.M{"$lte": bson.A{"$lease_until", "$$NOW"}}}, mongo.Pipeline{
		{{Key: "$set", Value: bson.M{"status": bson.M{"$cond": bson.A{"$cancel_requested", "cancelled", "failed"}}, "active": false, "failure_code": bson.M{"$cond": bson.A{"$cancel_requested", "cancelled", "worker_lease_expired"}}, "updated_at": "$$NOW", "revision": bson.M{"$add": bson.A{"$revision", 1}}}}},
		{{Key: "$unset", Value: bson.A{"lease_token", "lease_until"}}},
	})
	return err
}
