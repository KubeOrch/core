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

type LegacyInboxDocument struct {
	models.LegacyWorkspaceInbox `bson:",inline"`
	ArchivedUpdatedAt           time.Time                           `bson:"legacy_updated_at"`
	Receipt                     *models.LegacyWorkspaceInboxReceipt `bson:"legacy_archive_receipt"`
}

func legacyInboxFilter(u primitive.ObjectID) bson.M {
	return bson.M{"user_id": u, "workspace_id": bson.M{"$in": bson.A{nil, primitive.NilObjectID}}, "schema_version": bson.M{"$ne": 1}}
}
func legacyInboxProjection() bson.M {
	return bson.M{"_id": 1, "user_id": 1, "revision": 1, "read": 1, "created_at": 1, "updated_at": 1, "legacy_updated_at": 1, "legacy_archived_at": 1, "legacy_archive_receipt": 1}
}
func (r *WorkspaceInboxRepository) Legacy(ctx context.Context, u, after primitive.ObjectID, limit int) ([]models.LegacyWorkspaceInbox, error) {
	if !r.Ready() || u.IsZero() || limit < 1 || limit > 100 {
		return nil, models.ErrWorkspaceInboxUnavailable
	}
	f := legacyInboxFilter(u)
	f["legacy_archived_at"] = nil
	if !after.IsZero() {
		f["_id"] = bson.M{"$lt": after}
	}
	o := options.Find().SetSort(bson.D{{Key: "_id", Value: -1}}).SetLimit(int64(limit + 1)).SetProjection(legacyInboxProjection())
	c, err := r.legacy.Find(ctx, f, o)
	if err != nil {
		return nil, err
	}
	defer closeMongoCursor(ctx, c, "legacy_inbox_metadata")
	rows := []models.LegacyWorkspaceInbox{}
	err = c.All(ctx, &rows)
	return rows, err
}
func (r *WorkspaceInboxRepository) OriginalLegacy(ctx context.Context, u, id primitive.ObjectID) (LegacyInboxDocument, error) {
	var row LegacyInboxDocument
	if !r.Ready() {
		return row, models.ErrWorkspaceInboxUnavailable
	}
	f := legacyInboxFilter(u)
	f["_id"] = id
	err := r.legacy.FindOne(ctx, f, options.FindOne().SetProjection(legacyInboxProjection())).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return row, models.ErrWorkspaceInboxNotFound
	}
	if !row.ArchivedUpdatedAt.IsZero() {
		row.UpdatedAt = row.ArchivedUpdatedAt
	}
	return row, err
}
func (r *WorkspaceInboxRepository) ArchiveLegacy(ctx context.Context, row models.LegacyWorkspaceInbox, receipt models.LegacyWorkspaceInboxReceipt, now time.Time) (models.LegacyWorkspaceInbox, error) {
	if !r.Ready() || row.Revision != 0 || row.ID.IsZero() || row.UserID.IsZero() {
		return models.LegacyWorkspaceInbox{}, models.ErrWorkspaceInboxConflict
	}
	f := legacyInboxFilter(row.UserID)
	f["_id"] = row.ID
	f["revision"] = bson.M{"$in": bson.A{nil, 0}}
	f["legacy_archived_at"] = nil
	f["legacy_archive_receipt"] = bson.M{"$exists": false}
	// Omit updated_at from the archived marker: the existing read-notification
	// TTL index must not discard its permanent single-operation receipt. Keep
	// the safe timestamp under the archive-specific field instead.
	replacement := bson.M{"_id": row.ID, "user_id": row.UserID, "workspace_id": primitive.NilObjectID, "revision": int64(1), "read": row.Read, "created_at": row.CreatedAt, "legacy_updated_at": now, "legacy_archived_at": now, "legacy_archive_receipt": receipt}
	result, err := r.legacy.ReplaceOne(ctx, f, replacement)
	if err != nil {
		return models.LegacyWorkspaceInbox{}, inboxError(err)
	}
	if result.MatchedCount != 1 {
		return models.LegacyWorkspaceInbox{}, models.ErrWorkspaceInboxConflict
	}
	row.Revision = 1
	row.UpdatedAt = now
	row.ArchivedAt = &now
	return row, nil
}
