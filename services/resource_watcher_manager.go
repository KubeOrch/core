package services

import (
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/client-go/rest"
)

type ResourceWatcherManager struct{}

func GetResourceWatcherManager() *ResourceWatcherManager { return &ResourceWatcherManager{} }
func (m *ResourceWatcherManager) StartWatcher(primitive.ObjectID, string, string, string, string, *rest.Config) error {
	return models.ErrLegacyDirectUnavailable
}
func (m *ResourceWatcherManager) StopWatcher(primitive.ObjectID, string)     {}
func (m *ResourceWatcherManager) StopWorkflowWatchers(primitive.ObjectID)    {}
func (m *ResourceWatcherManager) HasWatcher(primitive.ObjectID, string) bool { return false }
func (m *ResourceWatcherManager) GetActiveCount() int                        { return 0 }
func (m *ResourceWatcherManager) Shutdown()                                  {}
func (m *ResourceWatcherManager) GetWatcherInfo() map[string]interface{} {
	return map[string]interface{}{}
}
