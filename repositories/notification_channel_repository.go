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

type NotificationChannelRepository struct{ coll *mongo.Collection }

func NewNotificationChannelRepository() *NotificationChannelRepository {
	return &NotificationChannelRepository{coll: database.GetDB().Collection("notification_channels")}
}
func NewNotificationChannelRepositoryWithCollection(coll *mongo.Collection) *NotificationChannelRepository {
	return &NotificationChannelRepository{coll: coll}
}
func notificationChannelFilter(scope models.NotificationChannelScope) bson.M {
	filter := bson.M{"revoked_at": nil}
	if scope.WorkspaceID.IsZero() {
		filter["user_id"] = scope.UserID
		filter["workspace_id"] = bson.M{"$in": bson.A{nil, primitive.NilObjectID}}
	} else {
		filter["workspace_id"] = scope.WorkspaceID
	}
	return filter
}
func channelRevisionFilter(revision int64) interface{} {
	if revision == 0 {
		return bson.M{"$in": bson.A{nil, int64(0)}}
	}
	return revision
}
func (r *NotificationChannelRepository) Insert(ctx context.Context, ch models.NotificationChannel) error {
	_, err := r.coll.InsertOne(ctx, ch)
	if mongo.IsDuplicateKeyError(err) {
		return models.ErrNotificationChannelConflict
	}
	return err
}
func (r *NotificationChannelRepository) Find(ctx context.Context, scope models.NotificationChannelScope, id primitive.ObjectID) (models.NotificationChannel, error) {
	filter := notificationChannelFilter(scope)
	filter["_id"] = id
	var ch models.NotificationChannel
	err := r.coll.FindOne(ctx, filter).Decode(&ch)
	if errors.Is(err, mongo.ErrNoDocuments) {
		err = models.ErrNotificationChannelNotFound
	}
	return ch, err
}
func (r *NotificationChannelRepository) List(ctx context.Context, scope models.NotificationChannelScope) ([]models.NotificationChannel, error) {
	cursor, err := r.coll.Find(ctx, notificationChannelFilter(scope), options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}}).SetLimit(201))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	result := []models.NotificationChannel{}
	err = cursor.All(ctx, &result)
	if len(result) > 200 {
		return nil, errors.New("notification channel list limit exceeded")
	}
	return result, err
}
func (r *NotificationChannelRepository) Swap(ctx context.Context, scope models.NotificationChannelScope, revision int64, ch models.NotificationChannel) error {
	filter := notificationChannelFilter(scope)
	filter["_id"] = ch.ID
	filter["revision"] = channelRevisionFilter(revision)
	filter["$expr"] = notificationClaimExpired()
	// Field updates preserve delivery receipts; no replacement can discard a
	// concurrently consumed delivery key. Every successful mutation bumps revision.
	set := bson.M{"workspace_id": ch.WorkspaceID, "name": ch.Name, "type": ch.Type, "encrypted_config": ch.EncryptedConfig, "create_receipt": ch.CreateReceipt, "enabled": ch.Enabled, "revision": ch.Revision, "updated_at": ch.UpdatedAt}
	if ch.RevokedAt != nil {
		set["revoked_at"] = ch.RevokedAt
	}
	result, err := r.coll.UpdateOne(ctx, filter, bson.M{"$set": set, "$unset": bson.M{"config": "", "delivery_token": "", "delivery_until": ""}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return models.ErrNotificationChannelConflict
	}
	return nil
}
func (r *NotificationChannelRepository) Claim(ctx context.Context, scope models.NotificationChannelScope, id primitive.ObjectID, revision int64, token, receipt string, until time.Time) (models.NotificationChannel, error) {
	filter := notificationChannelFilter(scope)
	filter["_id"] = id
	filter["revision"] = channelRevisionFilter(revision)
	filter["enabled"] = true
	filter["encrypted_config"] = bson.M{"$type": "string", "$ne": ""}
	filter["config"] = bson.M{"$exists": false}
	filter["delivery_receipts"] = bson.M{"$ne": receipt}
	filter["$expr"] = notificationClaimExpired()
	// Each attempt consumes a revision even on provider failure. Old requests can
	// never be replayed after bounded receipt history is compacted.
	var ch models.NotificationChannel
	// One Mongo server clock owns both issue and expiry. Core instance clock
	// skew cannot cause another instance to reclaim a still-live send.
	update := bson.A{bson.M{"$set": bson.M{
		"delivery_token":    token,
		"delivery_until":    bson.M{"$dateAdd": bson.M{"startDate": "$$NOW", "unit": "second", "amount": 30}},
		"revision":          bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$revision", int64(0)}}, int64(1)}},
		"delivery_receipts": bson.M{"$slice": bson.A{bson.M{"$concatArrays": bson.A{bson.M{"$ifNull": bson.A{"$delivery_receipts", bson.A{}}}, bson.A{receipt}}}, int64(-128)}},
	}}}
	err := r.coll.FindOneAndUpdate(ctx, filter, update, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&ch)
	if errors.Is(err, mongo.ErrNoDocuments) {
		err = models.ErrNotificationChannelConflict
	}
	return ch, err
}
func notificationClaimExpired() bson.M {
	return bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$delivery_until", time.Unix(0, 0)}}, "$$NOW"}}
}

// ClaimAutomaticDelivery preserves the configured revision. Its caller owns a
// permanent event/channel/revision attempt receipt before entering this method;
// the bounded receipt list used by manual Test is not automatic-send dedup.
// Both claim paths share the same transient fence, so configuration mutation,
// migration and any other sender cannot pass an active automatic delivery.
func (r *NotificationChannelRepository) ClaimAutomaticDelivery(ctx context.Context, scope models.NotificationChannelScope, id primitive.ObjectID, revision int64, token string) (models.NotificationChannel, error) {
	if r == nil || r.coll == nil || scope.WorkspaceID.IsZero() || scope.UserID.IsZero() || id.IsZero() || revision < 1 || token == "" {
		return models.NotificationChannel{}, models.ErrNotificationChannelConflict
	}
	filter := notificationChannelFilter(scope)
	filter["_id"] = id
	filter["revision"] = revision
	filter["enabled"] = true
	filter["encrypted_config"] = bson.M{"$type": "string", "$ne": ""}
	filter["config"] = bson.M{"$exists": false}
	filter["$expr"] = notificationClaimExpired()
	update := mongo.Pipeline{{{Key: "$set", Value: bson.M{
		"delivery_token": token,
		"delivery_until": bson.M{"$dateAdd": bson.M{"startDate": "$$NOW", "unit": "second", "amount": 30}},
	}}}}
	var ch models.NotificationChannel
	err := r.coll.FindOneAndUpdate(ctx, filter, update, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&ch)
	if errors.Is(err, mongo.ErrNoDocuments) {
		err = models.ErrNotificationChannelConflict
	}
	return ch, err
}

func (r *NotificationChannelRepository) Release(ctx context.Context, id primitive.ObjectID, token string) error {
	_, err := r.coll.UpdateOne(ctx, bson.M{"_id": id, "delivery_token": token}, bson.M{"$unset": bson.M{"delivery_token": "", "delivery_until": ""}})
	return err
}
