package services

import (
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/client-go/rest"
)

type ResourceWatcher struct{}
type ResourceWatcherConfig struct {
	WorkflowID   primitive.ObjectID
	NodeID       string
	ResourceName string
	Namespace    string
	ResourceType string
	RestConfig   *rest.Config
	ResourceID   *primitive.ObjectID
}

func NewResourceWatcher(ResourceWatcherConfig) (*ResourceWatcher, error) {
	return nil, models.ErrLegacyDirectUnavailable
}
func (rw *ResourceWatcher) Start() error            { return models.ErrLegacyDirectUnavailable }
func (rw *ResourceWatcher) Stop()                   {}
func (rw *ResourceWatcher) IsRunning() bool         { return false }
func (rw *ResourceWatcher) GetResourceType() string { return "" }
