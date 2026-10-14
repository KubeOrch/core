package services

import (
	"context"
	"sync"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/sirupsen/logrus"
)

type PluginService struct {
	repo   *repositories.PluginRepository
	logger *logrus.Logger
}

func NewPluginService() *PluginService {
	return &PluginService{
		repo:   repositories.NewPluginRepository(),
		logger: logrus.New(),
	}
}

// ListAllPlugins returns all available plugins (without user status)
func (s *PluginService) ListAllPlugins(ctx context.Context) ([]models.Plugin, error) {
	return s.repo.ListAll(ctx)
}

// GetPlugin retrieves a plugin by its ID
func (s *PluginService) GetPlugin(ctx context.Context, id string) (*models.Plugin, error) {
	return s.repo.GetByID(ctx, id)
}

// PluginNodeTypeWithSource includes the plugin ID with the node type
type PluginNodeTypeWithSource struct {
	models.PluginNodeType
	PluginID   string `json:"pluginId"`
	PluginName string `json:"pluginName"`
}

// GetPluginCategories returns all unique plugin categories
func (s *PluginService) GetPluginCategories(ctx context.Context) ([]models.PluginCategory, error) {
	plugins, err := s.repo.ListAll(ctx)
	if err != nil {
		return nil, err
	}

	categorySet := make(map[models.PluginCategory]bool)
	for _, plugin := range plugins {
		categorySet[plugin.Category] = true
	}

	var categories []models.PluginCategory
	for category := range categorySet {
		categories = append(categories, category)
	}

	return categories, nil
}

// Singleton instance
var (
	pluginServiceInstance *PluginService
	pluginServiceOnce     sync.Once
)

func GetPluginService() *PluginService {
	pluginServiceOnce.Do(func() {
		pluginServiceInstance = NewPluginService()
	})
	return pluginServiceInstance
}
