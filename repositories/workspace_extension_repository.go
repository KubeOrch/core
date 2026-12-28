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

type WorkspaceExtensionRepository struct {
	coll  *mongo.Collection
	ready error
}

func NewWorkspaceExtensionRepository(ctx context.Context, coll *mongo.Collection) *WorkspaceExtensionRepository {
	r := &WorkspaceExtensionRepository{coll: coll}
	r.ready = r.initialize(ctx)
	return r
}

func (r *WorkspaceExtensionRepository) initialize(ctx context.Context) error {
	// Missing workspace ownership is normalized to an explicit unassigned sentinel;
	// this does not assign a workspace. Malformed null/string owners stay excluded.
	if _, err := r.coll.UpdateMany(ctx, bson.M{"workspace_id": bson.M{"$exists": false}}, bson.M{"$set": bson.M{"workspace_id": primitive.NilObjectID}}); err != nil {
		return err
	}
	// Create both replacement constraints before removing the old user-wide
	// constraint. Any duplicate or conflicting index disables the service.
	_, err := r.coll.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "plugin_id", Value: 1}}, Options: options.Index().SetName("unique_workspace_extension").SetUnique(true).SetPartialFilterExpression(bson.M{"workspace_id": bson.M{"$gt": primitive.NilObjectID}})},
		{Keys: bson.D{{Key: "user_id", Value: 1}, {Key: "plugin_id", Value: 1}}, Options: options.Index().SetName("unique_legacy_extension").SetUnique(true).SetPartialFilterExpression(bson.M{"workspace_id": primitive.NilObjectID})},
	})
	if err != nil {
		return err
	}
	indexes, err := r.coll.Indexes().ListSpecifications(ctx)
	if err != nil {
		return err
	}
	for _, index := range indexes {
		if index.Name != "unique_user_plugin" {
			continue
		}
		var keys bson.D
		if bson.Unmarshal(index.KeysDocument, &keys) != nil || len(keys) != 2 || keys[0].Key != "user_id" || keys[1].Key != "plugin_id" || index.Unique == nil || !*index.Unique {
			return models.ErrExtensionUnavailable
		}
		_, err = r.coll.Indexes().DropOne(ctx, "unique_user_plugin")
		var command mongo.CommandError
		if err != nil && (!errors.As(err, &command) || command.Code != 27) {
			return err
		}
	}
	return nil
}

func extensionRevision(revision int64) any {
	if revision == 0 {
		return bson.M{"$in": bson.A{nil, int64(0)}}
	}
	return revision
}
func (r *WorkspaceExtensionRepository) List(ctx context.Context, workspace primitive.ObjectID) ([]models.WorkspaceExtension, error) {
	return r.list(ctx, bson.M{"workspace_id": workspace})
}
func (r *WorkspaceExtensionRepository) Legacy(ctx context.Context, user primitive.ObjectID) ([]models.WorkspaceExtension, error) {
	return r.list(ctx, bson.M{"user_id": user, "workspace_id": primitive.NilObjectID})
}
func (r *WorkspaceExtensionRepository) list(ctx context.Context, filter bson.M) ([]models.WorkspaceExtension, error) {
	if r.ready != nil {
		return nil, models.ErrExtensionUnavailable
	}
	oversized := bson.M{"$and": bson.A{filter, bson.M{"$expr": bson.M{"$gt": bson.A{bson.M{"$bsonSize": "$$ROOT"}, 65536}}}}}
	count, err := r.coll.CountDocuments(ctx, oversized, options.Count().SetLimit(1))
	if err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, models.ErrExtensionUnavailable
	}
	projection := bson.M{"_id": 1, "workspace_id": 1, "user_id": 1, "plugin_id": 1, "status": 1, "revision": 1, "enabled_at": 1, "updated_at": 1, "extension_migration": 1}
	cursor, err := r.coll.Find(ctx, filter, options.Find().SetProjection(projection).SetLimit(513).SetSort(bson.D{{Key: "plugin_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	defer func() { _ = cursor.Close(ctx) }()
	rows := []models.WorkspaceExtension{}
	err = cursor.All(ctx, &rows)
	if len(rows) > 512 {
		return nil, models.ErrExtensionUnavailable
	}
	return rows, err
}
func (r *WorkspaceExtensionRepository) Find(ctx context.Context, workspace primitive.ObjectID, plugin string) (models.WorkspaceExtension, error) {
	return r.find(ctx, bson.M{"workspace_id": workspace, "plugin_id": plugin})
}
func (r *WorkspaceExtensionRepository) FindOriginal(ctx context.Context, user, id primitive.ObjectID, plugin string) (models.WorkspaceExtension, error) {
	return r.find(ctx, bson.M{"_id": id, "user_id": user, "plugin_id": plugin})
}
func (r *WorkspaceExtensionRepository) find(ctx context.Context, filter bson.M) (models.WorkspaceExtension, error) {
	var row models.WorkspaceExtension
	if r.ready != nil {
		return row, models.ErrExtensionUnavailable
	}
	filter["$expr"] = bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, 65536}}
	err := r.coll.FindOne(ctx, filter).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		err = models.ErrExtensionNotFound
	}
	return row, err
}
func (r *WorkspaceExtensionRepository) Insert(ctx context.Context, row models.WorkspaceExtension) error {
	if r.ready != nil {
		return models.ErrExtensionUnavailable
	}
	_, err := r.coll.InsertOne(ctx, row)
	if mongo.IsDuplicateKeyError(err) {
		return models.ErrExtensionConflict
	}
	return err
}
func (r *WorkspaceExtensionRepository) Update(ctx context.Context, row models.WorkspaceExtension, expected int64, receipt models.ExtensionReceipt) error {
	if r.ready != nil {
		return models.ErrExtensionUnavailable
	}
	filter := bson.M{"_id": row.ID, "workspace_id": row.WorkspaceID, "plugin_id": row.PluginID, "revision": extensionRevision(expected), "extension_receipts.key": bson.M{"$ne": receipt.Key}, "extension_receipts.127": bson.M{"$exists": false}}
	set := bson.M{"status": row.Status, "revision": row.Revision, "enabled_at": row.EnabledAt, "updated_at": row.UpdatedAt}
	result, err := r.coll.UpdateOne(ctx, filter, bson.M{"$set": set, "$push": bson.M{"extension_receipts": receipt}})
	return extensionMutationError(result, err)
}
func (r *WorkspaceExtensionRepository) Migrate(ctx context.Context, row models.WorkspaceExtension, expected int64, receipt models.ExtensionReceipt) error {
	if r.ready != nil {
		return models.ErrExtensionUnavailable
	}
	filter := bson.M{"_id": row.ID, "user_id": row.UserID, "plugin_id": row.PluginID, "workspace_id": primitive.NilObjectID, "revision": extensionRevision(expected), "extension_migration": bson.M{"$exists": false}}
	set := bson.M{"workspace_id": row.WorkspaceID, "status": row.Status, "revision": row.Revision, "enabled_at": row.EnabledAt, "updated_at": row.UpdatedAt, "extension_migration": receipt}
	result, err := r.coll.UpdateOne(ctx, filter, bson.M{"$set": set})
	return extensionMutationError(result, err)
}
func extensionMutationError(result *mongo.UpdateResult, err error) error {
	if mongo.IsDuplicateKeyError(err) {
		return models.ErrExtensionConflict
	}
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return models.ErrExtensionConflict
	}
	return nil
}

// The operation context expires well before the existing workspace policy fence.
const ExtensionOperationTimeout = 10 * time.Second
