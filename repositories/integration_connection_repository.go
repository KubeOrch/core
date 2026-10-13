package repositories

import (
	"context"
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
	for _, existing := range s.items {
		if i.IdempotencyKey != "" && existing.WorkspaceID == i.WorkspaceID && existing.CreatedBy == i.CreatedBy && existing.IdempotencyKey == i.IdempotencyKey {
			return models.ErrDuplicateIntegrationCreationKey
		}
	}
	s.items[i.ID] = i
	return nil
}

func (s *IntegrationConnectionMemoryStore) FindIdempotent(_ context.Context, workspaceID, actorID primitive.ObjectID, key string) (models.IntegrationConnection, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, item := range s.items {
		if item.WorkspaceID == workspaceID && item.CreatedBy == actorID && item.IdempotencyKey == key {
			return item, nil
		}
	}
	return models.IntegrationConnection{}, models.ErrIntegrationNotFound
}
func (s *IntegrationConnectionMemoryStore) Find(_ context.Context, w, id primitive.ObjectID) (models.IntegrationConnection, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	i, ok := s.items[id]
	if !ok || i.WorkspaceID != w {
		return models.IntegrationConnection{}, models.ErrIntegrationNotFound
	}
	return i, nil
}
func (s *IntegrationConnectionMemoryStore) List(_ context.Context, w primitive.ObjectID) ([]models.IntegrationConnection, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r := []models.IntegrationConnection{}
	for _, i := range s.items {
		if i.WorkspaceID == w && i.RevokedAt == nil {
			r = append(r, i)
		}
	}
	return r, nil
}
func (s *IntegrationConnectionMemoryStore) Update(_ context.Context, i models.IntegrationConnection) error {
	return s.CompareAndSwap(context.Background(), i.Revision-1, i)
}
func (s *IntegrationConnectionMemoryStore) CompareAndSwap(_ context.Context, revision int64, i models.IntegrationConnection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prior, ok := s.items[i.ID]
	if !ok || prior.WorkspaceID != i.WorkspaceID || prior.Revision != revision || prior.RevokedAt != nil {
		return models.ErrIntegrationConflict
	}
	s.items[i.ID] = i
	return nil
}
