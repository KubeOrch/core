package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	k8sauth "github.com/KubeOrch/core/pkg/kubernetes"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/client-go/kubernetes"
)

// Compatibility signatures remain inert; no legacy database or network access.

type KubernetesClusterService struct{}

func NewKubernetesClusterService() *KubernetesClusterService {
	return &KubernetesClusterService{}
}

func (s *KubernetesClusterService) CreateClusterConnection(cluster *models.Cluster) (*kubernetes.Clientset, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) CreateStreamingClusterConnection(cluster *models.Cluster) (*kubernetes.Clientset, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) AddCluster(ctx context.Context, userID primitive.ObjectID, cluster *models.Cluster) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) GetClusterClient(ctx context.Context, userID primitive.ObjectID, clusterName string) (*kubernetes.Clientset, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) GetClusterByID(ctx context.Context, clusterID primitive.ObjectID) (*models.Cluster, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) GetClusterByName(ctx context.Context, userID primitive.ObjectID, name string) (*models.Cluster, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) ListUserClusters(ctx context.Context, userID primitive.ObjectID) ([]*models.Cluster, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) RemoveCluster(ctx context.Context, userID primitive.ObjectID, clusterName string) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) TestClusterConnection(ctx context.Context, userID primitive.ObjectID, clusterName string) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) SetDefaultCluster(ctx context.Context, userID primitive.ObjectID, clusterName string) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) GetDefaultCluster(ctx context.Context, userID primitive.ObjectID) (*models.Cluster, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) UpdateCluster(ctx context.Context, userID primitive.ObjectID, clusterName string, updatedCluster *models.Cluster) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) UpdateClusterCredentials(ctx context.Context, userID primitive.ObjectID, clusterName string, credentials models.ClusterCredentials) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) ShareCluster(ctx context.Context, ownerID, clusterID, targetUserID primitive.ObjectID, role string, namespaces []string) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) RevokeClusterAccess(ctx context.Context, ownerID, clusterID, targetUserID primitive.ObjectID) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) GetClusterLogs(ctx context.Context, userID primitive.ObjectID, clusterName string, limit int64) ([]*models.ClusterConnectionLog, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) RefreshClusterMetadata(ctx context.Context, userID primitive.ObjectID, clusterName string) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) ClusterToAuthConfig(cluster *models.Cluster) *k8sauth.AuthConfig {
	return k8sauth.NewAuthConfig(models.ClusterAuthType("retired"))
}

func (s *KubernetesClusterService) ToggleSingleNodeMode(ctx context.Context, userID primitive.ObjectID, clusterName string, enable bool) error {
	return models.ErrLegacyDirectUnavailable
}

func (s *KubernetesClusterService) GetClusterMetrics(ctx context.Context, userID primitive.ObjectID, clusterName string) (*models.ClusterMetrics, error) {
	return nil, models.ErrLegacyDirectUnavailable
}

func GetKubernetesClusterService() *KubernetesClusterService {
	return &KubernetesClusterService{}
}
