package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Compatibility signatures remain inert; no legacy database or network access.

type ResourceService struct{}

func NewResourceService() *ResourceService {
	return &ResourceService{}
}

func GetResourceService() *ResourceService {
	return &ResourceService{}
}

func (s *ResourceService) SyncClusterResources(ctx context.Context, userID primitive.ObjectID, cluster *models.Cluster) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *ResourceService) GetResources(ctx context.Context, userID primitive.ObjectID, filter bson.M, opts ...*options.FindOptions) ([]*models.Resource, int64, error) {
	return nil, 0, models.ErrLegacyDirectUnavailable
}

func (s *ResourceService) GetResourceByID(ctx context.Context, id, userID primitive.ObjectID) (*models.Resource, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (s *ResourceService) UpdateResourceUserFields(ctx context.Context, id, userID primitive.ObjectID, updates bson.M) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *ResourceService) GetResourceHistory(ctx context.Context, resourceID primitive.ObjectID) ([]*models.ResourceHistory, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (s *ResourceService) LinkWorkflowToResource(ctx context.Context, userID primitive.ObjectID, clusterName, namespace, name string, resourceType models.ResourceType, workflowID primitive.ObjectID, workflowName string) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *ResourceService) RecordResourceAccess(ctx context.Context, resourceID, userID primitive.ObjectID, action string, details map[string]string) error {
	return models.ErrLegacyDirectUnavailable
}
