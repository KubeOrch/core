package services

import (
	"context"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RegistryBuildCredential exists only inside a bounded server-side executor
// callback. Every field is excluded from JSON to prevent accidental disclosure.
type RegistryBuildCredential struct {
	RegistryID primitive.ObjectID  `json:"-"`
	Revision   int64               `json:"-"`
	Provider   models.RegistryType `json:"-"`
	Origin     string              `json:"-"`
	Username   string              `json:"-"`
	Password   string              `json:"-"`
}

type BuildRegistryCredentialResolver interface {
	WithBuildRegistry(context.Context, primitive.ObjectID, primitive.ObjectID, models.BuildCredentialReference, func(context.Context, RegistryBuildCredential) error) error
}
