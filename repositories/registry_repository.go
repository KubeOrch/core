package repositories

import (
	"context"
	"errors"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

var ErrLegacyRegistryRetired = errors.New("personal registry credentials are retired")

// RegistryRepository is a retired personal compatibility entry point. The
// workspace repository owns current credential metadata, encryption and claims.
// Supplying an old owner context cannot reopen these methods.
type RegistryRepository struct {
	collection *mongo.Collection
}

// Do not access the global database, change indexes or start background work.
func NewRegistryRepository() *RegistryRepository { return &RegistryRepository{} }

func (*RegistryRepository) Create(context.Context, *models.Registry) error {
	return ErrLegacyRegistryRetired
}
func (*RegistryRepository) GetByID(context.Context, primitive.ObjectID) (*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryRepository) GetByName(context.Context, string) (*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryRepository) GetByType(context.Context, models.RegistryType) ([]*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryRepository) GetDefaultByType(context.Context, models.RegistryType) (*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryRepository) List(context.Context) ([]*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryRepository) Update(context.Context, primitive.ObjectID, bson.M) error {
	return ErrLegacyRegistryRetired
}
func (*RegistryRepository) UpdateStatus(context.Context, primitive.ObjectID, models.RegistryStatus) error {
	return ErrLegacyRegistryRetired
}
func (*RegistryRepository) SetDefault(context.Context, primitive.ObjectID, models.RegistryType) error {
	return ErrLegacyRegistryRetired
}
func (*RegistryRepository) Delete(context.Context, primitive.ObjectID) error {
	return ErrLegacyRegistryRetired
}
