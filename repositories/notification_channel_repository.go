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
		filter["$and"] = bson.A{bson.M{"$expr": bson.M{"$eq": bson.A{bson.M{"$type": "$workspace_id"}, "objectId"}}}}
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
	return ErrWorkspaceCredentialManagementRetired
}
func (r *NotificationChannelRepository) Find(ctx context.Context, scope models.NotificationChannelScope, id primitive.ObjectID) (models.NotificationChannel, error) {
	if r == nil || r.coll == nil || scope.WorkspaceID.IsZero() || scope.UserID.IsZero() || id.IsZero() {
		return models.NotificationChannel{}, models.ErrNotificationChannelNotFound
	}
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
	return nil, ErrWorkspaceCredentialManagementRetired
}
func (r *NotificationChannelRepository) Swap(ctx context.Context, scope models.NotificationChannelScope, revision int64, ch models.NotificationChannel) error {
	return ErrWorkspaceCredentialManagementRetired
}
func (r *NotificationChannelRepository) Claim(ctx context.Context, scope models.NotificationChannelScope, id primitive.ObjectID, revision int64, token, receipt string, until time.Time) (models.NotificationChannel, error) {
	return models.NotificationChannel{}, ErrWorkspaceCredentialManagementRetired
}
func notificationClaimExpired() bson.M {
	return bson.M{"$and": bson.A{bson.M{"$eq": bson.A{bson.M{"$type": "$delivery_token"}, "missing"}}, bson.M{"$eq": bson.A{bson.M{"$type": "$delivery_until"}, "missing"}}}}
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
	if r == nil || r.coll == nil || id.IsZero() || token == "" {
		return models.ErrNotificationChannelConflict
	}
	parsed, parseErr := uuid.Parse(token)
	if parseErr != nil || parsed == uuid.Nil || parsed.String() != token {
		return models.ErrNotificationChannelConflict
	}
	_, err := r.coll.UpdateOne(ctx, bson.M{"_id": id, "delivery_token": token, "workspace_id": bson.M{"$ne": primitive.NilObjectID}, "$expr": bson.M{"$eq": bson.A{bson.M{"$type": "$workspace_id"}, "objectId"}}}, bson.M{"$unset": bson.M{"delivery_token": "", "delivery_until": ""}})
	return err
}
