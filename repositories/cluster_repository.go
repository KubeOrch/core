package repositories

import (
	"context"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Compatibility signatures remain inert; no legacy database or network access.

type ClusterRepository struct{}

func NewClusterRepository() *ClusterRepository {
	return &ClusterRepository{}
}

func (r *ClusterRepository) Create(ctx context.Context, cluster *models.Cluster) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) GetByID(ctx context.Context, id primitive.ObjectID) (*models.Cluster, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) GetByName(ctx context.Context, name string, userID primitive.ObjectID) (*models.Cluster, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) ListByUser(ctx context.Context, userID primitive.ObjectID) ([]*models.Cluster, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) ListByOrganization(ctx context.Context, orgID primitive.ObjectID) ([]*models.Cluster, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) Update(ctx context.Context, id primitive.ObjectID, update bson.M) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) UpdateStatus(ctx context.Context, id primitive.ObjectID, status models.ClusterStatus) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) UpdateLastCheck(ctx context.Context, id primitive.ObjectID) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) GetAll(ctx context.Context) ([]*models.Cluster, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) UpdateMetadata(ctx context.Context, id primitive.ObjectID, metadata models.ClusterMetadata) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) Delete(ctx context.Context, id primitive.ObjectID) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) SetDefault(ctx context.Context, userID, clusterID primitive.ObjectID) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) GetDefault(ctx context.Context, userID primitive.ObjectID) (*models.Cluster, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) GrantAccess(ctx context.Context, access *models.ClusterAccess) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) RevokeAccess(ctx context.Context, clusterID, userID primitive.ObjectID) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) GetUserAccess(ctx context.Context, clusterID, userID primitive.ObjectID) (*models.ClusterAccess, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) LogConnection(ctx context.Context, log *models.ClusterConnectionLog) error {
	return models.ErrLegacyDirectUnavailable
}

func (r *ClusterRepository) GetConnectionLogs(ctx context.Context, clusterID primitive.ObjectID, limit int64) ([]*models.ClusterConnectionLog, error) {
	return nil, models.ErrLegacyDirectUnavailable
}
