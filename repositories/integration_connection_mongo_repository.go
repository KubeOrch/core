package repositories

import (
	"context"
	"errors"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

type IntegrationConnectionRepository struct{ collection *mongo.Collection }

func NewIntegrationConnectionRepository(collections ...*mongo.Collection) *IntegrationConnectionRepository {
	collection := database.IntegrationConnectionColl
	if len(collections) == 1 {
		collection = collections[0]
	}
	return &IntegrationConnectionRepository{collection}
}
func (r *IntegrationConnectionRepository) FindIdempotent(c context.Context, w, actor primitive.ObjectID, key string) (models.IntegrationConnection, error) {
	var i models.IntegrationConnection
	e := r.collection.FindOne(c, bson.M{"workspace_id": w, "created_by": actor, "idempotency_key": key}).Decode(&i)
	if errors.Is(e, mongo.ErrNoDocuments) {
		return i, models.ErrIntegrationNotFound
	}
	return i, e
}
func (r *IntegrationConnectionRepository) Insert(c context.Context, i models.IntegrationConnection) error {
	quotaFinish, quotaErr := AdmitMetadata(c, r.collection, i.WorkspaceID, "integrations", &i, nil)
	if quotaErr != nil {
		return quotaErr
	}
	_, e := r.collection.InsertOne(c, i)
	quotaFinish(e)
	e = AdmissionWriteError(e)
	if mongo.IsDuplicateKeyError(e) {
		return models.ErrDuplicateIntegrationCreationKey
	}
	return e
}
func (r *IntegrationConnectionRepository) Find(c context.Context, w, id primitive.ObjectID) (models.IntegrationConnection, error) {
	var i models.IntegrationConnection
	e := r.collection.FindOne(c, bson.M{"_id": id, "workspace_id": w}).Decode(&i)
	if errors.Is(e, mongo.ErrNoDocuments) {
		return i, models.ErrIntegrationNotFound
	}
	return i, e
}
func (r *IntegrationConnectionRepository) List(c context.Context, w primitive.ObjectID) ([]models.IntegrationConnection, error) {
	cur, e := r.collection.Find(c, bson.M{"workspace_id": w, "revoked_at": nil})
	if e != nil {
		return nil, e
	}
	defer func() { _ = cur.Close(c) }()
	var out []models.IntegrationConnection
	e = cur.All(c, &out)
	return out, e
}
func (r *IntegrationConnectionRepository) Update(c context.Context, i models.IntegrationConnection) error {
	return r.CompareAndSwap(c, i.Revision-1, i)
}

func (r *IntegrationConnectionRepository) CompareAndSwap(c context.Context, revision int64, i models.IntegrationConnection) error {
	filter := bson.M{"_id": i.ID, "workspace_id": i.WorkspaceID, "revoked_at": nil}
	if revision == 0 {
		filter["$or"] = bson.A{bson.M{"revision": 0}, bson.M{"revision": bson.M{"$exists": false}}}
	} else {
		filter["revision"] = revision
	}
	res, e := r.collection.ReplaceOne(c, filter, i)
	if e != nil {
		return e
	}
	if res.MatchedCount == 0 {
		return models.ErrIntegrationConflict
	}
	return nil
}
