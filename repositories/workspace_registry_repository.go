package repositories

import (
	"context"
	"errors"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type WorkspaceRegistryRepository struct{ coll *mongo.Collection }

func NewWorkspaceRegistryRepository() *WorkspaceRegistryRepository {
	return NewWorkspaceRegistryRepositoryWithCollection(database.GetDB().Collection("registries"))
}
func NewWorkspaceRegistryRepositoryWithCollection(coll *mongo.Collection) *WorkspaceRegistryRepository {
	return &WorkspaceRegistryRepository{coll: coll}
}
func registryScopeFilter(scope models.RegistryScope) bson.M {
	filter := bson.M{"revoked_at": nil}
	if scope.WorkspaceID.IsZero() {
		filter["created_by"] = scope.UserID
		filter["workspace_id"] = bson.M{"$in": bson.A{nil, primitive.NilObjectID}}
	} else {
		filter["workspace_id"] = scope.WorkspaceID
	}
	return filter
}
func registryRevisionFilter(revision int64) any {
	if revision == 0 {
		return bson.M{"$in": bson.A{nil, int64(0)}}
	}
	return revision
}
func registryUseExpired() bson.M {
	return bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$use_until", time.Unix(0, 0)}}, "$$NOW"}}
}
func (r *WorkspaceRegistryRepository) Insert(ctx context.Context, row models.WorkspaceRegistry) error {
	_, err := r.coll.InsertOne(ctx, row)
	if mongo.IsDuplicateKeyError(err) {
		return models.ErrRegistryConflict
	}
	return err
}
func (r *WorkspaceRegistryRepository) Find(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID) (models.WorkspaceRegistry, error) {
	filter := registryScopeFilter(scope)
	filter["_id"] = id
	var row models.WorkspaceRegistry
	err := r.coll.FindOne(ctx, filter).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		err = models.ErrRegistryNotFound
	}
	return row, err
}
func (r *WorkspaceRegistryRepository) List(ctx context.Context, scope models.RegistryScope) ([]models.WorkspaceRegistry, error) {
	cursor, err := r.coll.Find(ctx, registryScopeFilter(scope), options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}}).SetLimit(201))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	rows := []models.WorkspaceRegistry{}
	err = cursor.All(ctx, &rows)
	if len(rows) > 200 {
		return nil, errors.New("registry list limit exceeded")
	}
	return rows, err
}
func (r *WorkspaceRegistryRepository) Swap(ctx context.Context, scope models.RegistryScope, revision int64, row models.WorkspaceRegistry) error {
	filter := registryScopeFilter(scope)
	filter["_id"] = row.ID
	filter["revision"] = registryRevisionFilter(revision)
	filter["$expr"] = registryUseExpired()
	set := bson.M{"workspace_id": row.WorkspaceID, "name": row.Name, "registry_type": row.RegistryType, "registry_url": row.RegistryURL, "revision": row.Revision, "status": row.Status, "encrypted_config": row.EncryptedConfig, "create_receipt": row.CreateReceipt, "updated_at": row.UpdatedAt, "is_default": row.IsDefault}
	if row.RevokedAt != nil {
		set["revoked_at"] = row.RevokedAt
	}
	result, err := r.coll.UpdateOne(ctx, filter, bson.M{"$set": set, "$unset": bson.M{"credentials": "", "use_token": "", "use_until": ""}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return models.ErrRegistryConflict
	}
	return nil
}

// Claim uses Mongo's server clock and serializes all Core instances. A test
// consumes a revision; a build leases the captured revision without rotating it.
func (r *WorkspaceRegistryRepository) Claim(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID, revision int64, token, receipt string, build bool) (models.WorkspaceRegistry, error) {
	filter := registryScopeFilter(scope)
	filter["_id"] = id
	filter["revision"] = registryRevisionFilter(revision)
	filter["$expr"] = registryUseExpired()
	filter["encrypted_config"] = bson.M{"$type": "string", "$ne": ""}
	filter["credentials"] = bson.M{"$exists": false}
	seconds := int64(30)
	set := bson.M{"use_token": token, "use_until": bson.M{"$dateAdd": bson.M{"startDate": "$$NOW", "unit": "second", "amount": seconds}}}
	if build {
		seconds = 660
		set["use_until"] = bson.M{"$dateAdd": bson.M{"startDate": "$$NOW", "unit": "second", "amount": seconds}}
	} else {
		filter["use_receipts"] = bson.M{"$ne": receipt}
		set["revision"] = bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$revision", int64(0)}}, int64(1)}}
		set["use_receipts"] = bson.M{"$slice": bson.A{bson.M{"$concatArrays": bson.A{bson.M{"$ifNull": bson.A{"$use_receipts", bson.A{}}}, bson.A{receipt}}}, int64(-128)}}
	}
	var row models.WorkspaceRegistry
	err := r.coll.FindOneAndUpdate(ctx, filter, bson.A{bson.M{"$set": set}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		err = models.ErrRegistryConflict
	}
	return row, err
}
func (r *WorkspaceRegistryRepository) Release(ctx context.Context, id primitive.ObjectID, token string, status models.RegistryStatus, tested bool) error {
	update := bson.M{"$unset": bson.M{"use_token": "", "use_until": ""}}
	if tested {
		update["$set"] = bson.M{"status": status, "last_check": time.Now().UTC().Truncate(time.Millisecond)}
	}
	_, err := r.coll.UpdateOne(ctx, bson.M{"_id": id, "use_token": token}, update)
	return err
}
