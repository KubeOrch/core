package repositories

import (
	"context"
	"errors"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/google/uuid"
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
		filter["$and"] = bson.A{bson.M{"$expr": bson.M{"$eq": bson.A{bson.M{"$type": "$workspace_id"}, "objectId"}}}}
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
	// Expiry does not establish whether a credentialed operation completed.
	// Normal completion removes both fields; every leftover claim quarantines.
	return bson.M{"$and": bson.A{bson.M{"$eq": bson.A{bson.M{"$type": "$use_token"}, "missing"}}, bson.M{"$eq": bson.A{bson.M{"$type": "$use_until"}, "missing"}}}}
}
func (r *WorkspaceRegistryRepository) Insert(ctx context.Context, row models.WorkspaceRegistry) error {
	return ErrWorkspaceCredentialManagementRetired
}
func (r *WorkspaceRegistryRepository) Find(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID) (models.WorkspaceRegistry, error) {
	if r == nil || r.coll == nil || scope.WorkspaceID.IsZero() || scope.UserID.IsZero() || id.IsZero() {
		return models.WorkspaceRegistry{}, models.ErrRegistryNotFound
	}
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
	return nil, ErrWorkspaceCredentialManagementRetired
}
func (r *WorkspaceRegistryRepository) Swap(ctx context.Context, scope models.RegistryScope, revision int64, row models.WorkspaceRegistry) error {
	return ErrWorkspaceCredentialManagementRetired
}

// Claim uses Mongo's server clock and serializes all Core instances. A test
// consumes a revision; a build leases the captured revision without rotating it.
func (r *WorkspaceRegistryRepository) Claim(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID, revision int64, token, receipt string, build bool) (models.WorkspaceRegistry, error) {
	if !build {
		return models.WorkspaceRegistry{}, ErrWorkspaceCredentialManagementRetired
	}
	if r == nil || r.coll == nil || scope.WorkspaceID.IsZero() || scope.UserID.IsZero() || id.IsZero() || revision < 1 || token == "" {
		return models.WorkspaceRegistry{}, models.ErrRegistryConflict
	}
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
	if tested || status != "" {
		return ErrWorkspaceCredentialManagementRetired
	}
	if r == nil || r.coll == nil || id.IsZero() || token == "" {
		return models.ErrRegistryConflict
	}
	parsed, parseErr := uuid.Parse(token)
	if parseErr != nil || parsed == uuid.Nil || parsed.String() != token {
		return models.ErrRegistryConflict
	}
	update := bson.M{"$unset": bson.M{"use_token": "", "use_until": ""}}
	if tested {
		update["$set"] = bson.M{"status": status, "last_check": time.Now().UTC().Truncate(time.Millisecond)}
	}
	_, err := r.coll.UpdateOne(ctx, bson.M{"_id": id, "use_token": token, "workspace_id": bson.M{"$ne": primitive.NilObjectID}, "$expr": bson.M{"$eq": bson.A{bson.M{"$type": "$workspace_id"}, "objectId"}}}, update)
	return err
}
