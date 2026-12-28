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

var ErrAPITokenNotFound = errors.New("API token not found")

type APITokenRepository struct{ collection *mongo.Collection }

func NewAPITokenRepository() *APITokenRepository { return &APITokenRepository{database.APITokenColl} }
func (r *APITokenRepository) Insert(ctx context.Context, t models.APIToken) error {
	quotaFinish, quotaErr := AdmitMetadata(ctx, r.collection, t.WorkspaceID, "api_tokens", &t, nil)
	if quotaErr != nil {
		return quotaErr
	}
	_, err := r.collection.InsertOne(ctx, t)
	quotaFinish(err)
	err = AdmissionWriteError(err)
	return err
}
func (r *APITokenRepository) FindHash(ctx context.Context, hash string) (models.APIToken, error) {
	var t models.APIToken
	err := r.collection.FindOne(ctx, bson.M{"hash": hash}).Decode(&t)
	return t, tokenError(err)
}
func (r *APITokenRepository) Find(ctx context.Context, w, id primitive.ObjectID) (models.APIToken, error) {
	var t models.APIToken
	err := r.collection.FindOne(ctx, bson.M{"_id": id, "workspace_id": w}).Decode(&t)
	return t, tokenError(err)
}
func (r *APITokenRepository) List(ctx context.Context, w, user primitive.ObjectID, all bool, limit int, cursor primitive.ObjectID) ([]models.APIToken, error) {
	filter := bson.M{"workspace_id": w}
	if !all {
		filter["user_id"] = user
	}
	if cursor != primitive.NilObjectID {
		filter["_id"] = bson.M{"$gt": cursor}
	}
	cur, err := r.collection.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = cur.Close(ctx) }()
	items := []models.APIToken{}
	err = cur.All(ctx, &items)
	return items, err
}

// CAS prevents two rotations or a rotation racing revocation from reviving credentials.
func (r *APITokenRepository) Rotate(ctx context.Context, t models.APIToken, hash string, now time.Time) error {
	result, err := r.collection.UpdateOne(ctx, bson.M{"_id": t.ID, "workspace_id": t.WorkspaceID, "hash": t.Hash, "revoked_at": nil, "expires_at": bson.M{"$gt": now}, "$expr": evidenceTokenAvailable()}, bson.M{"$set": bson.M{"hash": hash, "updated_at": now}, "$inc": bson.M{"rotation_count": 1}, "$unset": bson.M{"last_used_at": ""}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		blocked, lookupErr := r.collection.CountDocuments(ctx, bson.M{"_id": t.ID, "workspace_id": t.WorkspaceID, "hash": t.Hash, "revoked_at": nil, "$expr": bson.M{"$gt": bson.A{bson.M{"$ifNull": bson.A{"$agent_evidence.expires_at", time.Unix(0, 0)}}, "$$NOW"}}}, options.Count().SetLimit(1))
		if lookupErr != nil {
			return lookupErr
		}
		if blocked > 0 {
			return models.ErrAgentEvidenceBusy
		}
		return ErrAPITokenNotFound
	}
	return nil
}
func (r *APITokenRepository) Revoke(ctx context.Context, t models.APIToken, now time.Time) error {
	result, err := r.collection.UpdateOne(ctx, bson.M{"_id": t.ID, "workspace_id": t.WorkspaceID, "revoked_at": nil, "$expr": evidenceTokenAvailable()}, bson.M{"$set": bson.M{"revoked_at": now, "revoked_by": t.RevokedBy, "updated_at": now}})
	if err == nil && result.MatchedCount == 0 {
		current, lookupErr := r.Find(ctx, t.WorkspaceID, t.ID)
		if lookupErr != nil {
			return lookupErr
		}
		if current.RevokedAt == nil {
			return models.ErrAgentEvidenceBusy
		}
	}
	return err
}
func (r *APITokenRepository) Touch(ctx context.Context, t models.APIToken, now time.Time) error {
	filter := bson.M{"_id": t.ID, "hash": t.Hash, "revoked_at": nil, "expires_at": bson.M{"$gt": now}, "$or": []bson.M{{"last_used_at": nil}, {"last_used_at": bson.M{"$lte": now.Add(-5 * time.Minute)}}}}
	result, err := r.collection.UpdateOne(ctx, filter, bson.M{"$max": bson.M{"last_used_at": now}})
	if err != nil {
		return err
	}
	if result.MatchedCount == 1 {
		return nil
	}
	// Another request may have updated the timestamp; distinguish it from invalidation.
	current, err := r.FindHash(ctx, t.Hash)
	if err != nil {
		return err
	}
	if current.ID != t.ID || current.RevokedAt != nil || !current.ExpiresAt.After(now) {
		return ErrAPITokenNotFound
	}
	return nil
}
func tokenError(err error) error {
	if errors.Is(err, mongo.ErrNoDocuments) {
		return ErrAPITokenNotFound
	}
	return err
}
