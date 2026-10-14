package models

import (
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

var (
	ErrExtensionNotFound    = errors.New("extension not found")
	ErrExtensionConflict    = errors.New("extension changed or operation key already used")
	ErrExtensionUnavailable = errors.New("extension preferences unavailable")
)

// WorkspaceExtension uses the existing user_plugins row. An explicit migration
// assigns workspace_id exactly once; user_id remains the immutable original owner.
type WorkspaceExtension struct {
	ID               primitive.ObjectID `bson:"_id"`
	WorkspaceID      primitive.ObjectID `bson:"workspace_id,omitempty"`
	UserID           primitive.ObjectID `bson:"user_id"`
	PluginID         string             `bson:"plugin_id"`
	Status           PluginStatus       `bson:"status"`
	Revision         int64              `bson:"revision"`
	EnabledAt        time.Time          `bson:"enabled_at,omitempty"`
	UpdatedAt        time.Time          `bson:"updated_at"`
	Receipts         []ExtensionReceipt `bson:"extension_receipts,omitempty"`
	MigrationReceipt *ExtensionReceipt  `bson:"extension_migration,omitempty"`
}

type ExtensionReceipt struct {
	Key       string             `bson:"key"`
	Digest    string             `bson:"digest"`
	ActorID   primitive.ObjectID `bson:"actor_id"`
	Revision  int64              `bson:"revision"`
	Enabled   bool               `bson:"enabled"`
	EnabledAt time.Time          `bson:"enabled_at,omitempty"`
	UpdatedAt time.Time          `bson:"updated_at"`
}
