package models

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

type RegistryScope struct{ WorkspaceID, UserID primitive.ObjectID }

// WorkspaceRegistry retains tombstones and encrypted receipts. Legacy credential
// fields are decoded only to recognize records requiring explicit replacement.
type WorkspaceRegistry struct {
	SchemaVersion      int                          `bson:"schema_version,omitempty" json:"-"`
	BaseRevision       int64                        `bson:"credential_base_revision,omitempty" json:"-"`
	CredentialRevision int64                        `bson:"credential_revision,omitempty" json:"-"`
	CredentialReceipts []WorkspaceCredentialReceipt `bson:"credential_receipts,omitempty" json:"-"`
	ID                 primitive.ObjectID           `bson:"_id" json:"-"`
	WorkspaceID        primitive.ObjectID           `bson:"workspace_id,omitempty" json:"-"`
	CreatedBy          primitive.ObjectID           `bson:"created_by" json:"-"`
	Name               string                       `bson:"name" json:"-"`
	RegistryType       RegistryType                 `bson:"registry_type" json:"-"`
	RegistryURL        string                       `bson:"registry_url" json:"-"`
	Revision           int64                        `bson:"revision" json:"-"`
	Status             RegistryStatus               `bson:"status" json:"-"`
	IsDefault          bool                         `bson:"is_default" json:"-"`
	EncryptedConfig    string                       `bson:"encrypted_config,omitempty" json:"-"`
	CreateReceipt      string                       `bson:"create_receipt,omitempty" json:"-"`
	Credentials        *RegistryCredentials         `bson:"credentials,omitempty" json:"-"`
	UseToken           string                       `bson:"use_token,omitempty" json:"-"`
	UseUntil           time.Time                    `bson:"use_until,omitempty" json:"-"`
	UseReceipts        []string                     `bson:"use_receipts,omitempty" json:"-"`
	RevokedAt          *time.Time                   `bson:"revoked_at,omitempty" json:"-"`
	LastCheck          time.Time                    `bson:"last_check,omitempty" json:"-"`
	CreatedAt          time.Time                    `bson:"created_at" json:"-"`
	UpdatedAt          time.Time                    `bson:"updated_at" json:"-"`
}

var ErrRegistryNotFound = errors.New("registry not found")
var ErrRegistryConflict = errors.New("registry changed or credential in use")

type legacyRegistryOwnerKey struct{}

func WithLegacyRegistryOwner(ctx context.Context, owner primitive.ObjectID) context.Context {
	return context.WithValue(ctx, legacyRegistryOwnerKey{}, owner)
}
func LegacyRegistryOwner(ctx context.Context) (primitive.ObjectID, bool) {
	owner, ok := ctx.Value(legacyRegistryOwnerKey{}).(primitive.ObjectID)
	return owner, ok && !owner.IsZero()
}
