package repositories

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"sync"
)

type IntegrationConnectionMemoryStore struct {
	mu    sync.RWMutex
	items map[primitive.ObjectID]models.IntegrationConnection
}

func NewIntegrationConnectionMemoryStore() *IntegrationConnectionMemoryStore {
	return &IntegrationConnectionMemoryStore{items: map[primitive.ObjectID]models.IntegrationConnection{}}
}
func (s *IntegrationConnectionMemoryStore) Insert(_ context.Context, i models.IntegrationConnection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[i.ID] = i
	return nil
}
func (s *IntegrationConnectionMemoryStore) Find(_ context.Context, w, id primitive.ObjectID) (models.IntegrationConnection, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	i, ok := s.items[id]
	if !ok || i.WorkspaceID != w {
		return models.IntegrationConnection{}, errors.New("integration connection not found")
	}
	return i, nil
}
func (s *IntegrationConnectionMemoryStore) List(_ context.Context, w primitive.ObjectID) ([]models.IntegrationConnection, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r := []models.IntegrationConnection{}
	for _, i := range s.items {
		if i.WorkspaceID == w {
			r = append(r, i)
		}
	}
	return r, nil
}
func (s *IntegrationConnectionMemoryStore) Update(_ context.Context, i models.IntegrationConnection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[i.ID]; !ok {
		return errors.New("integration connection not found")
	}
	s.items[i.ID] = i
	return nil
}
