package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var ErrImportConflict = errors.New("import state conflict")
var ErrImportNotFound = errors.New("import not found")
var ErrImportUnavailable = errors.New("import storage unavailable")

const ImportOperationTimeout = 10 * time.Second

type WorkspaceImportRepository struct {
	Collection *mongo.Collection
	ready      error
}

func NewWorkspaceImportRepository(ctx context.Context, coll *mongo.Collection) *WorkspaceImportRepository {
	r := &WorkspaceImportRepository{Collection: coll}
	r.ready = r.initialize(ctx)
	return r
}
func (r *WorkspaceImportRepository) initialize(ctx context.Context) error {
	// A sentinel leaves old rows unassigned; it does not grant ownership.
	if _, err := r.Collection.UpdateMany(ctx, bson.M{"workspace_id": bson.M{"$exists": false}}, bson.M{"$set": bson.M{"workspace_id": primitive.NilObjectID}}); err != nil {
		return err
	}
	_, err := r.Collection.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "user_id", Value: 1}, {Key: "creation_key", Value: 1}}, Options: options.Index().SetName("import_creation_key").SetUnique(true).SetPartialFilterExpression(bson.M{"schema_version": 1, "workspace_id": bson.M{"$gt": primitive.NilObjectID}})},
		{Keys: bson.D{{Key: "workspace_id", Value: 1}}, Options: options.Index().SetName("one_active_workspace_import").SetUnique(true).SetPartialFilterExpression(bson.M{"schema_version": 1, "active": true})},
		{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "_id", Value: -1}}},
	})
	return err
}
func (r *WorkspaceImportRepository) Ready() bool {
	return r != nil && r.Collection != nil && r.ready == nil
}
func importFilter(w primitive.ObjectID) bson.M { return bson.M{"workspace_id": w, "schema_version": 1} }
func (r *WorkspaceImportRepository) checkSize(ctx context.Context, filter bson.M) error {
	count, err := r.Collection.CountDocuments(ctx, bson.M{"$and": bson.A{filter, bson.M{"$expr": bson.M{"$gt": bson.A{bson.M{"$bsonSize": "$$ROOT"}, 1 << 20}}}}}, options.Count().SetLimit(1))
	if err != nil {
		return err
	}
	if count > 0 {
		return ErrImportUnavailable
	}
	return nil
}
func (r *WorkspaceImportRepository) find(ctx context.Context, filter bson.M) (*models.WorkspaceImportJob, error) {
	if !r.Ready() {
		return nil, ErrImportUnavailable
	}
	if err := r.checkSize(ctx, filter); err != nil {
		return nil, err
	}
	var job models.WorkspaceImportJob
	err := r.Collection.FindOne(ctx, filter).Decode(&job)
	if errors.Is(err, mongo.ErrNoDocuments) {
		err = ErrImportNotFound
	}
	return &job, err
}
func (r *WorkspaceImportRepository) Get(ctx context.Context, w, id primitive.ObjectID) (*models.WorkspaceImportJob, error) {
	f := importFilter(w)
	f["_id"] = id
	return r.find(ctx, f)
}
func (r *WorkspaceImportRepository) Existing(ctx context.Context, w, u primitive.ObjectID, key string) (*models.WorkspaceImportJob, error) {
	f := importFilter(w)
	f["user_id"] = u
	f["creation_key"] = key
	return r.find(ctx, f)
}
func (r *WorkspaceImportRepository) List(ctx context.Context, w primitive.ObjectID, scope *models.ResourceAccessScope, limit int, before primitive.ObjectID) ([]models.WorkspaceImportJob, error) {
	if !r.Ready() {
		return nil, ErrImportUnavailable
	}
	f := importFilter(w)
	if !before.IsZero() {
		f["_id"] = bson.M{"$lt": before}
	}
	if scope != nil {
		if scope.Validate() != nil {
			return nil, ErrImportUnavailable
		}
		grants := bson.A{}
		for _, g := range scope.Environments {
			id, _ := primitive.ObjectIDFromHex(g.EnvironmentID)
			grants = append(grants, bson.M{"environment_id": id, "namespace": bson.M{"$in": g.Namespaces}})
		}
		if len(grants) == 0 {
			return []models.WorkspaceImportJob{}, nil
		}
		f["$or"] = grants
	}
	if err := r.checkSize(ctx, f); err != nil {
		return nil, err
	}
	cur, err := r.Collection.Find(ctx, f, options.Find().SetSort(bson.D{{Key: "_id", Value: -1}}).SetLimit(int64(limit)).SetProjection(bson.M{"encrypted_input": 0, "scoped_analysis": 0}))
	if err != nil {
		return nil, err
	}
	defer func() { _ = cur.Close(ctx) }()
	rows := []models.WorkspaceImportJob{}
	err = cur.All(ctx, &rows)
	return rows, err
}
func (r *WorkspaceImportRepository) Legacy(ctx context.Context, u primitive.ObjectID) ([]models.LegacyWorkspaceImportResponse, error) {
	if !r.Ready() {
		return nil, ErrImportUnavailable
	}
	f := bson.M{"user_id": u, "workspace_id": primitive.NilObjectID, "schema_version": bson.M{"$exists": false}}
	cur, err := r.Collection.Find(ctx, f, options.Find().SetLimit(101).SetSort(bson.D{{Key: "_id", Value: -1}}).SetProjection(bson.M{"_id": 1, "revision": 1, "created_at": 1}))
	if err != nil {
		return nil, err
	}
	defer func() { _ = cur.Close(ctx) }()
	var rows []struct {
		ID        primitive.ObjectID `bson:"_id"`
		Revision  int64              `bson:"revision"`
		CreatedAt time.Time          `bson:"created_at"`
	}
	if err = cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	if len(rows) > 100 {
		return nil, ErrImportUnavailable
	}
	result := []models.LegacyWorkspaceImportResponse{}
	for _, row := range rows {
		if row.ID.IsZero() || row.Revision < 0 || row.Revision > 1<<53-2 {
			return nil, ErrImportUnavailable
		}
		result = append(result, models.LegacyWorkspaceImportResponse{ID: row.ID.Hex(), Revision: row.Revision, CreatedAt: row.CreatedAt})
	}
	return result, nil
}
func importWriteResult(result *mongo.UpdateResult, err error) error {
	if mongo.IsDuplicateKeyError(err) {
		return ErrImportConflict
	}
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return ErrImportConflict
	}
	return nil
}
func (r *WorkspaceImportRepository) Create(ctx context.Context, j *models.WorkspaceImportJob) error {
	if !r.Ready() {
		return ErrImportUnavailable
	}
	quotaFinish, quotaErr := AdmitMetadata(ctx, r.Collection, j.WorkspaceID, "import_jobs", j, nil)
	if quotaErr != nil {
		return quotaErr
	}
	_, err := r.Collection.InsertOne(ctx, j)
	quotaFinish(err)
	err = AdmissionWriteError(err)
	if mongo.IsDuplicateKeyError(err) {
		return ErrImportConflict
	}
	return err
}

// ReserveAdmission resolves the permanent job identity before encryption binds
// the input to it. Create/Migrate still enforce the same boundary themselves.
func (r *WorkspaceImportRepository) ReserveAdmission(ctx context.Context, j *models.WorkspaceImportJob) error {
	_, err := AdmitMetadata(ctx, r.Collection, j.WorkspaceID, "import_jobs", j, nil)
	return err
}
func (r *WorkspaceImportRepository) Migrate(ctx context.Context, j *models.WorkspaceImportJob, expected int64) error {
	if !r.Ready() {
		return ErrImportUnavailable
	}
	quotaFinish, quotaErr := AdmitMetadata(ctx, r.Collection, j.WorkspaceID, "import_jobs", j, nil)
	if quotaErr != nil {
		return quotaErr
	}
	f := bson.M{"_id": j.ID, "user_id": j.UserID, "workspace_id": primitive.NilObjectID, "schema_version": bson.M{"$exists": false}, "revision": extensionRevision(expected)}
	// Replacing the complete row atomically discards legacy raw analysis and logs.
	result, err := r.Collection.ReplaceOne(ctx, f, j)
	err = importWriteResult(result, AdmissionWriteError(err))
	quotaFinish(err)
	return err
}
func importLive(j *models.WorkspaceImportJob) bson.M {
	return bson.M{"_id": j.ID, "workspace_id": j.WorkspaceID, "environment_id": j.EnvironmentID, "user_id": j.UserID, "schema_version": 1, "lease_token": j.LeaseToken, "status": "running", "active": true, "cancel_requested": false, "$expr": bson.M{"$gt": bson.A{"$lease_until", "$$NOW"}}}
}
func validQueuedImport() bson.M {
	return bson.M{"schema_version": 1, "status": "queued", "active": true, "cancel_requested": false, "_id": bson.M{"$type": "objectId", "$gt": primitive.NilObjectID}, "workspace_id": bson.M{"$type": "objectId", "$gt": primitive.NilObjectID}, "environment_id": bson.M{"$type": "objectId", "$gt": primitive.NilObjectID}, "user_id": bson.M{"$type": "objectId", "$gt": primitive.NilObjectID}, "namespace": bson.M{"$type": "string", "$regex": "^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$"}, "file_name": bson.M{"$type": "string", "$regex": `(?i)^(?:[a-z0-9][a-z0-9._-]{0,122}\.yaml|[a-z0-9][a-z0-9._-]{0,123}\.yml)$`}, "source_sha256": bson.M{"$type": "string", "$regex": "^[0-9a-f]{64}$"}, "creation_key": bson.M{"$type": "string", "$regex": "^[0-9a-f]{64}$"}, "creation_hash": bson.M{"$type": "string", "$regex": "^[0-9a-f]{64}$"}, "revision": bson.M{"$type": bson.A{"int", "long"}, "$gte": 1, "$lt": int64(1<<53 - 2)}, "membership_revision": bson.M{"$type": bson.A{"int", "long"}, "$gte": 0}, "encrypted_input": bson.M{"$type": "string", "$ne": ""}, "created_at": bson.M{"$type": "date"}, "updated_at": bson.M{"$type": "date"}, "$expr": bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, 1 << 20}}}
}
func (r *WorkspaceImportRepository) Claim(ctx context.Context, token string) (*models.WorkspaceImportJob, error) {
	if !r.Ready() {
		return nil, ErrImportUnavailable
	}
	var job models.WorkspaceImportJob
	err := r.Collection.FindOneAndUpdate(ctx, validQueuedImport(), mongo.Pipeline{{{Key: "$set", Value: bson.M{"status": "running", "stage": "analysis", "lease_token": token, "lease_until": bson.M{"$add": bson.A{"$$NOW", 30000}}, "updated_at": "$$NOW", "revision": bson.M{"$add": bson.A{"$revision", 1}}}}}}, options.FindOneAndUpdate().SetReturnDocument(options.After).SetSort(bson.D{{Key: "_id", Value: 1}})).Decode(&job)
	return &job, err
}
func (r *WorkspaceImportRepository) Heartbeat(ctx context.Context, j *models.WorkspaceImportJob) error {
	result, err := r.Collection.UpdateOne(ctx, importLive(j), mongo.Pipeline{{{Key: "$set", Value: bson.M{"lease_until": bson.M{"$add": bson.A{"$$NOW", 30000}}, "updated_at": "$$NOW"}}}})
	return importWriteResult(result, err)
}
func (r *WorkspaceImportRepository) Complete(ctx context.Context, j *models.WorkspaceImportJob, analysis *models.WorkspaceImportAnalysis) error {
	result, err := r.Collection.UpdateOne(ctx, importLive(j), mongo.Pipeline{
		{{Key: "$set", Value: bson.M{"status": "completed", "stage": "completed", "active": false, "scoped_analysis": bson.M{"$literal": analysis}, "updated_at": "$$NOW", "completed_at": "$$NOW", "revision": bson.M{"$add": bson.A{"$revision", 1}}}}},
		{{Key: "$unset", Value: bson.A{"lease_token", "lease_until", "encrypted_input"}}},
	})
	return importWriteResult(result, err)
}
func (r *WorkspaceImportRepository) Fail(ctx context.Context, j *models.WorkspaceImportJob, code string) error {
	f := bson.M{"_id": j.ID, "workspace_id": j.WorkspaceID, "environment_id": j.EnvironmentID, "user_id": j.UserID, "schema_version": 1, "lease_token": j.LeaseToken, "status": "running", "$expr": bson.M{"$gt": bson.A{"$lease_until", "$$NOW"}}}
	result, err := r.Collection.UpdateOne(ctx, f, mongo.Pipeline{
		{{Key: "$set", Value: bson.M{"status": bson.M{"$cond": bson.A{"$cancel_requested", "cancelled", "failed"}}, "stage": bson.M{"$cond": bson.A{"$cancel_requested", "cancelled", "failed"}}, "failure_code": bson.M{"$cond": bson.A{"$cancel_requested", "cancelled", bson.M{"$literal": code}}}, "active": false, "updated_at": "$$NOW", "completed_at": "$$NOW", "revision": bson.M{"$add": bson.A{"$revision", 1}}}}},
		{{Key: "$unset", Value: bson.A{"lease_token", "lease_until", "encrypted_input"}}},
	})
	return importWriteResult(result, err)
}
func importRecoveryRevision() bson.M {
	return bson.M{"$cond": bson.A{bson.M{"$and": bson.A{bson.M{"$in": bson.A{bson.M{"$type": "$revision"}, bson.A{"int", "long"}}}, bson.M{"$gte": bson.A{"$revision", int64(1)}}, bson.M{"$lt": bson.A{"$revision", int64(1<<53 - 1)}}}}, bson.M{"$add": bson.A{"$revision", 1}}, int64(1)}}
}
func (r *WorkspaceImportRepository) RecoverExpired(ctx context.Context) error {
	if !r.Ready() {
		return ErrImportUnavailable
	}
	// Malformed queued rows are quarantined server-side before any source decode.
	_, err := r.Collection.UpdateMany(ctx, bson.M{"schema_version": 1, "status": "queued", "active": true, "$nor": bson.A{validQueuedImport()}}, mongo.Pipeline{
		{{Key: "$set", Value: bson.M{"status": "failed", "stage": "failed", "active": false, "failure_code": "input_unavailable", "updated_at": "$$NOW", "completed_at": "$$NOW", "revision": int64(1)}}},
		{{Key: "$unset", Value: bson.A{"lease_token", "lease_until", "encrypted_input", "scoped_analysis"}}},
	})
	if err != nil {
		return err
	}
	_, err = r.Collection.UpdateMany(ctx, bson.M{"schema_version": 1, "status": "running", "$expr": bson.M{"$or": bson.A{bson.M{"$ne": bson.A{bson.M{"$type": "$lease_until"}, "date"}}, bson.M{"$lte": bson.A{"$lease_until", "$$NOW"}}}}}, mongo.Pipeline{
		{{Key: "$set", Value: bson.M{"status": bson.M{"$cond": bson.A{"$cancel_requested", "cancelled", "failed"}}, "stage": bson.M{"$cond": bson.A{"$cancel_requested", "cancelled", "failed"}}, "failure_code": bson.M{"$cond": bson.A{"$cancel_requested", "cancelled", "worker_lease_expired"}}, "active": false, "updated_at": "$$NOW", "completed_at": "$$NOW", "revision": importRecoveryRevision()}}},
		{{Key: "$unset", Value: bson.A{"lease_token", "lease_until", "encrypted_input"}}},
	})
	return err
}
func (r *WorkspaceImportRepository) Cancel(ctx context.Context, w, id primitive.ObjectID, receipt models.ImportCancelReceipt) error {
	f := importFilter(w)
	f["_id"] = id
	f["revision"] = receipt.ExpectedRevision
	f["cancel_requested"] = false
	f["status"] = bson.M{"$in": bson.A{"queued", "running"}}
	result, err := r.Collection.UpdateOne(ctx, f, mongo.Pipeline{{{Key: "$set", Value: bson.M{"cancel_requested": true, "cancel_receipt": bson.M{"$literal": receipt}, "completed_at": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$status", "queued"}}, "$$NOW", "$completed_at"}}, "failure_code": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$status", "queued"}}, "cancelled", "$failure_code"}}, "status": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$status", "queued"}}, "cancelled", "$status"}}, "stage": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$status", "queued"}}, "cancelled", "$stage"}}, "active": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$status", "queued"}}, false, "$active"}}, "encrypted_input": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$status", "queued"}}, "$$REMOVE", "$encrypted_input"}}, "updated_at": "$$NOW", "revision": bson.M{"$add": bson.A{"$revision", 1}}}}}})
	return importWriteResult(result, err)
}
func (r *WorkspaceImportRepository) ReserveDraft(ctx context.Context, w, id primitive.ObjectID, receipt models.ImportDraftReceipt) error {
	f := importFilter(w)
	f["_id"] = id
	f["status"] = "completed"
	f["revision"] = receipt.ExpectedRevision
	f["scoped_analysis.digest"] = receipt.AnalysisDigest
	f["draft_receipt"] = bson.M{"$exists": false}
	result, err := r.Collection.UpdateOne(ctx, f, bson.M{"$set": bson.M{"draft_receipt": receipt}, "$inc": bson.M{"revision": 1}})
	return importWriteResult(result, err)
}
func (r *WorkspaceImportRepository) ClaimDraft(ctx context.Context, w, id, claim primitive.ObjectID, key string) error {
	f := importFilter(w)
	f["_id"] = id
	f["status"] = "completed"
	f["draft_receipt.key"] = key
	f["draft_receipt.application_id"] = bson.M{"$exists": false}
	f["$and"] = bson.A{bson.M{"$or": bson.A{bson.M{"draft_receipt.claim_id": bson.M{"$exists": false}}, bson.M{"$expr": bson.M{"$lte": bson.A{"$draft_receipt.claim_until", "$$NOW"}}}}}}
	result, err := r.Collection.UpdateOne(ctx, f, mongo.Pipeline{{{Key: "$set", Value: bson.M{"draft_receipt.claim_id": claim, "draft_receipt.claim_until": bson.M{"$add": bson.A{"$$NOW", 30000}}, "updated_at": "$$NOW"}}}})
	return importWriteResult(result, err)
}
func (r *WorkspaceImportRepository) FinishDraft(ctx context.Context, w, id, claim, app primitive.ObjectID) error {
	f := importFilter(w)
	f["_id"] = id
	f["status"] = "completed"
	f["draft_receipt.claim_id"] = claim
	f["draft_receipt.application_id"] = bson.M{"$exists": false}
	f["$and"] = bson.A{bson.M{"$expr": bson.M{"$gt": bson.A{"$draft_receipt.claim_until", "$$NOW"}}}}
	result, err := r.Collection.UpdateOne(ctx, f, mongo.Pipeline{{{Key: "$set", Value: bson.M{"draft_receipt.application_id": app, "updated_at": "$$NOW", "revision": bson.M{"$add": bson.A{"$revision", 1}}}}}, {{Key: "$unset", Value: bson.A{"draft_receipt.claim_id", "draft_receipt.claim_until"}}}})
	return importWriteResult(result, err)
}

func importCursorHash(user primitive.ObjectID, revision int64, scope *models.ResourceAccessScope) [8]byte {
	raw, _ := json.Marshal(struct {
		User     string
		Revision int64
		Scope    *models.ResourceAccessScope
	}{user.Hex(), revision, scope})
	hash := sha256.Sum256(raw)
	var result [8]byte
	copy(result[:], hash[:8])
	return result
}
func ImportContinuation(workspace, user primitive.ObjectID, revision int64, scope *models.ResourceAccessScope, id primitive.ObjectID, created time.Time) string {
	return encodeDomainCursor(3, workspace, importCursorHash(user, revision, scope), created, id)
}
func ParseImportContinuation(value string, workspace, user primitive.ObjectID, revision int64, scope *models.ResourceAccessScope) (primitive.ObjectID, error) {
	if len(value) > 128 {
		return primitive.NilObjectID, ErrInvalidCursor
	}
	_, id, err := decodeDomainCursor(value, 3, workspace, importCursorHash(user, revision, scope))
	if err != nil || id.IsZero() {
		return primitive.NilObjectID, ErrInvalidCursor
	}
	return id, nil
}
