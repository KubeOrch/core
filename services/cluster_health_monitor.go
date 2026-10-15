package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

// Legacy saved credentials are never monitored or decrypted in the background.
type ClusterHealthMonitor struct{}

func NewClusterHealthMonitor(time.Duration) *ClusterHealthMonitor { return &ClusterHealthMonitor{} }
func (m *ClusterHealthMonitor) Start()                            {}
func (m *ClusterHealthMonitor) Stop()                             {}
func (m *ClusterHealthMonitor) CheckSingleCluster(context.Context, primitive.ObjectID) error {
	return models.ErrLegacyDirectUnavailable
}
func (m *ClusterHealthMonitor) GetHealthStatus(context.Context, primitive.ObjectID) (models.ClusterStatus, error) {
	return models.ClusterStatusUnknown, models.ErrLegacyDirectUnavailable
}
func GetClusterHealthMonitor() *ClusterHealthMonitor { return &ClusterHealthMonitor{} }
