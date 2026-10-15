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

type WorkspaceDirectClusterRepository struct {
	db       *mongo.Database
	clusters *mongo.Collection
}

func NewWorkspaceDirectClusterRepository(db *mongo.Database) *WorkspaceDirectClusterRepository {
	r := &WorkspaceDirectClusterRepository{db: db}
	if db != nil {
		r.clusters = db.Collection("clusters")
	}
	return r
}
func (r *WorkspaceDirectClusterRepository) Ready() bool {
	return r != nil && r.clusters != nil && r.db != nil
}
func directError(err error) error {
	if errors.Is(err, mongo.ErrNoDocuments) {
		return models.ErrDirectClusterNotFound
	}
	if mongo.IsDuplicateKeyError(err) {
		return models.ErrDirectClusterConflict
	}
	return err
}
func directFilter(w, id primitive.ObjectID) bson.M {
	f := bson.M{"workspace_id": w}
	if !id.IsZero() {
		f["_id"] = id
	}
	return f
}
func (r *WorkspaceDirectClusterRepository) Find(ctx context.Context, w, id primitive.ObjectID) (models.WorkspaceDirectCluster, error) {
	return r.FindScoped(ctx, w, id, nil)
}
func directScopeFilter(f bson.M, scope *models.ResourceAccessScope) {
	if scope == nil {
		return
	}
	allowed := bson.A{}
	for _, grant := range scope.Environments {
		id, err := primitive.ObjectIDFromHex(grant.EnvironmentID)
		if err == nil {
			allowed = append(allowed, bson.M{"environment_id": id, "namespace": bson.M{"$in": grant.Namespaces}})
		}
	}
	if len(allowed) == 0 {
		f["_id"] = primitive.NilObjectID
	} else {
		f["$or"] = allowed
	}
}
func directSize() bson.M {
	return bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, int64(256 * 1024)}}
}
func (r *WorkspaceDirectClusterRepository) FindScoped(ctx context.Context, w, id primitive.ObjectID, scope *models.ResourceAccessScope) (models.WorkspaceDirectCluster, error) {
	var row models.WorkspaceDirectCluster
	if !r.Ready() || w.IsZero() || id.IsZero() {
		return row, models.ErrDirectClusterUnavailable
	}
	f := directFilter(w, id)
	directScopeFilter(f, scope)
	f["$expr"] = directSize()
	err := r.clusters.FindOne(ctx, f).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		delete(f, "$expr")
		probe := r.clusters.FindOne(ctx, f, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
		if probe == nil {
			return row, models.ErrDirectClusterUnavailable
		}
		if !errors.Is(probe, mongo.ErrNoDocuments) {
			return row, probe
		}
	}
	return row, directError(err)
}
func (r *WorkspaceDirectClusterRepository) List(ctx context.Context, w primitive.ObjectID) ([]models.WorkspaceDirectCluster, error) {
	return r.ListScoped(ctx, w, nil)
}
func (r *WorkspaceDirectClusterRepository) ListScoped(ctx context.Context, w primitive.ObjectID, scope *models.ResourceAccessScope) ([]models.WorkspaceDirectCluster, error) {
	if !r.Ready() || w.IsZero() {
		return nil, models.ErrDirectClusterUnavailable
	}
	f := directFilter(w, primitive.NilObjectID)
	directScopeFilter(f, scope)
	count, err := r.clusters.CountDocuments(ctx, f, options.Count().SetLimit(models.DirectClusterLifetimeLimit+1))
	if err != nil {
		return nil, err
	}
	if count > models.DirectClusterLifetimeLimit {
		return nil, models.ErrDirectClusterLimit
	}
	f["$expr"] = directSize()
	c, err := r.clusters.Find(ctx, f, options.Find().SetSort(bson.D{{Key: "_id", Value: -1}}).SetLimit(models.DirectClusterLifetimeLimit+1))
	if err != nil {
		return nil, err
	}
	defer closeMongoCursor(ctx, c, "direct_connections")
	rows := []models.WorkspaceDirectCluster{}
	if err = c.All(ctx, &rows); err != nil {
		return nil, err
	}
	if int64(len(rows)) != count {
		return nil, models.ErrDirectClusterUnavailable
	}
	return rows, nil
}
func (r *WorkspaceDirectClusterRepository) Insert(ctx context.Context, row models.WorkspaceDirectCluster) error {
	if !r.Ready() {
		return models.ErrDirectClusterUnavailable
	}
	_, err := r.clusters.InsertOne(ctx, row)
	return directError(err)
}
func (r *WorkspaceDirectClusterRepository) Claim(ctx context.Context, w, id primitive.ObjectID, revision int64, token string) (models.WorkspaceDirectCluster, error) {
	var row models.WorkspaceDirectCluster
	f := directFilter(w, id)
	f["schema_version"] = 1
	f["revision"] = revision
	f["revoked_at"] = nil
	f["$expr"] = bson.M{"$and": bson.A{directSize(), bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$direct_use_until", time.Unix(0, 0)}}, "$$NOW"}}}}
	p := mongo.Pipeline{{{Key: "$set", Value: bson.M{"direct_use_token": token, "direct_use_until": bson.M{"$add": bson.A{"$$NOW", int64(30000)}}}}}}
	err := r.clusters.FindOneAndUpdate(ctx, f, p, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return row, models.ErrDirectClusterConflict
	}
	return row, err
}
func (r *WorkspaceDirectClusterRepository) Owns(ctx context.Context, row models.WorkspaceDirectCluster, token string) error {
	f := directFilter(row.WorkspaceID, row.ID)
	f["revision"] = row.Revision
	f["revoked_at"] = nil
	f["direct_use_token"] = token
	f["$expr"] = bson.M{"$gt": bson.A{"$direct_use_until", bson.M{"$add": bson.A{"$$NOW", int64(15000)}}}}
	err := r.clusters.FindOne(ctx, f, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return models.ErrDirectClusterConflict
	}
	return err
}
func (r *WorkspaceDirectClusterRepository) Release(ctx context.Context, w, id primitive.ObjectID, token string) error {
	f := directFilter(w, id)
	f["direct_use_token"] = token
	_, err := r.clusters.UpdateOne(ctx, f, bson.M{"$unset": bson.M{"direct_use_token": "", "direct_use_until": ""}})
	return err
}
func (r *WorkspaceDirectClusterRepository) Swap(ctx context.Context, old models.WorkspaceDirectCluster, row models.WorkspaceDirectCluster, token string) error {
	f := directFilter(old.WorkspaceID, old.ID)
	f["revision"] = old.Revision
	f["direct_use_token"] = token
	f["revoked_at"] = nil
	f["$expr"] = bson.M{"$gt": bson.A{"$direct_use_until", "$$NOW"}}
	row.UseToken = ""
	row.UseUntil = time.Time{}
	result, err := r.clusters.ReplaceOne(ctx, f, row)
	if err != nil {
		return directError(err)
	}
	if result.MatchedCount != 1 {
		return models.ErrDirectClusterConflict
	}
	return nil
}
func legacyDirectFilter(kind string, u primitive.ObjectID) bson.M {
	owner := "user_id"
	if kind == "resources" {
		owner = "userId"
	}
	return bson.M{owner: u, "workspace_id": bson.M{"$in": bson.A{nil, primitive.NilObjectID}}, "schema_version": bson.M{"$ne": 1}}
}
func legacyDirectProjection(kind string) bson.M {
	owner, created, updated := "$user_id", "$created_at", "$updated_at"
	if kind == "resources" {
		owner, created, updated = "$userId", "$createdAt", "$lastSyncedAt"
	}
	return bson.M{"_id": 1, "original_owner": owner, "created_at": created, "updated_at": updated, "direct_legacy_revision": bson.M{"$ifNull": bson.A{"$direct_legacy_revision", int64(0)}}, "direct_archived_at": 1, "direct_archive_receipt": 1}
}
func (r *WorkspaceDirectClusterRepository) Legacy(ctx context.Context, kind string, u, after primitive.ObjectID, limit int) ([]models.LegacyDirectMetadata, error) {
	if !r.Ready() || (kind != "clusters" && kind != "resources") || u.IsZero() || limit < 1 || limit > 100 {
		return nil, models.ErrDirectClusterUnavailable
	}
	f := legacyDirectFilter(kind, u)
	f["direct_archived_at"] = nil
	if !after.IsZero() {
		f["_id"] = bson.M{"$lt": after}
	}
	p := mongo.Pipeline{{{Key: "$match", Value: f}}, {{Key: "$sort", Value: bson.M{"_id": -1}}}, {{Key: "$limit", Value: limit + 1}}, {{Key: "$project", Value: legacyDirectProjection(kind)}}}
	c, err := r.db.Collection(kind).Aggregate(ctx, p)
	if err != nil {
		return nil, err
	}
	defer closeMongoCursor(ctx, c, "legacy_direct_metadata")
	rows := []models.LegacyDirectMetadata{}
	err = c.All(ctx, &rows)
	return rows, err
}
func (r *WorkspaceDirectClusterRepository) OriginalLegacy(ctx context.Context, kind string, u, id primitive.ObjectID) (models.LegacyDirectMetadata, error) {
	var row models.LegacyDirectMetadata
	if !r.Ready() || (kind != "clusters" && kind != "resources") {
		return row, models.ErrDirectClusterUnavailable
	}
	f := legacyDirectFilter(kind, u)
	f["_id"] = id
	p := mongo.Pipeline{{{Key: "$match", Value: f}}, {{Key: "$limit", Value: 1}}, {{Key: "$project", Value: legacyDirectProjection(kind)}}}
	c, err := r.db.Collection(kind).Aggregate(ctx, p)
	if err != nil {
		return row, err
	}
	defer closeMongoCursor(ctx, c, "legacy_direct_metadata")
	if !c.Next(ctx) {
		if c.Err() != nil {
			return row, c.Err()
		}
		return row, models.ErrDirectClusterNotFound
	}
	err = c.Decode(&row)
	return row, err
}
func (r *WorkspaceDirectClusterRepository) Migrate(ctx context.Context, old models.LegacyDirectMetadata, row models.WorkspaceDirectCluster) error {
	f := legacyDirectFilter("clusters", old.UserID)
	f["_id"] = old.ID
	f["direct_archived_at"] = nil
	f["direct_legacy_revision"] = bson.M{"$in": bson.A{nil, int64(0)}}
	f["direct_archive_receipt"] = nil
	result, err := r.clusters.ReplaceOne(ctx, f, row)
	if err != nil {
		return directError(err)
	}
	if result.MatchedCount != 1 {
		return models.ErrDirectClusterConflict
	}
	return nil
}
func (r *WorkspaceDirectClusterRepository) ArchiveLegacy(ctx context.Context, kind string, old models.LegacyDirectMetadata, receipt models.LegacyDirectReceipt, now time.Time) (models.LegacyDirectMetadata, error) {
	f := legacyDirectFilter(kind, old.UserID)
	f["_id"] = old.ID
	f["direct_archived_at"] = nil
	f["direct_legacy_revision"] = bson.M{"$in": bson.A{nil, int64(0)}}
	f["direct_archive_receipt"] = nil
	owner, created, updated := "user_id", "created_at", "updated_at"
	if kind == "resources" {
		owner, created, updated = "userId", "createdAt", "lastSyncedAt"
	}
	// No deletedAt/TTL-bearing field: the archive receipt is permanent.
	replacement := bson.M{"_id": old.ID, owner: old.UserID, created: old.CreatedAt, updated: now, "direct_legacy_revision": int64(1), "direct_archived_at": now, "direct_archive_receipt": receipt}
	if kind == "resources" {
		// Upgraded databases retain the legacy unique compound resource index.
		// Erasing every indexed resource dimension would give all archives by
		// one owner the same null key. Keep an ID-derived internal discriminator,
		// never an original name, namespace, type or cluster reference.
		replacement["name"] = "kubeorch-archived-" + old.ID.Hex()
	}
	result, err := r.db.Collection(kind).ReplaceOne(ctx, f, replacement)
	if err != nil {
		return old, directError(err)
	}
	if result.MatchedCount != 1 {
		return old, models.ErrDirectClusterConflict
	}
	old.Revision = 1
	old.UpdatedAt = now
	old.ArchivedAt = &now
	old.Receipt = &receipt
	return old, nil
}
