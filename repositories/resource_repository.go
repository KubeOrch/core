package repositories

import (
	"context"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/options"
	"time"
)

// Compatibility signatures remain inert; no legacy database or network access.

type ResourceRepository struct{}

func NewResourceRepository() *ResourceRepository {
	return &ResourceRepository{}
}

func (r *ResourceRepository) CreateOrUpdate(ctx context.Context, resource *models.Resource) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) LinkWorkflowToResource(ctx context.Context, userID primitive.ObjectID, clusterName, namespace, name string, resourceType models.ResourceType, workflowID primitive.ObjectID, workflowName string) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) GetByID(ctx context.Context, id primitive.ObjectID, userID primitive.ObjectID) (*models.Resource, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) List(ctx context.Context, userID primitive.ObjectID, filter bson.M, opts ...*options.FindOptions) ([]*models.Resource, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) Count(ctx context.Context, userID primitive.ObjectID, filter bson.M) (int64, error) {
	return 0, models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) MarkDeleted(ctx context.Context, userID, clusterID primitive.ObjectID, syncTime time.Time) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) UpdateUserFields(ctx context.Context, id, userID primitive.ObjectID, updates bson.M) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) GetFavorites(ctx context.Context, userID primitive.ObjectID) ([]*models.Resource, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) GetByCluster(ctx context.Context, userID, clusterID primitive.ObjectID) ([]*models.Resource, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) GetHistory(ctx context.Context, resourceID primitive.ObjectID, limit int64) ([]*models.ResourceHistory, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) SearchResources(ctx context.Context, userID primitive.ObjectID, query string) ([]*models.Resource, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) GetResourceStats(ctx context.Context, userID primitive.ObjectID) (map[string]interface{}, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ResourceRepository) RecordAccess(ctx context.Context, resourceID, userID primitive.ObjectID, action string, details map[string]string) {

}

func (r *ResourceRepository) CreateIndexes(ctx context.Context) error {
	return models.ErrLegacyDirectUnavailable
}
