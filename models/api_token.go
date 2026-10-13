package models

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

type APIToken struct {
	Namespaces     []string           `bson:"namespaces,omitempty" json:"-"`
	ID             primitive.ObjectID `bson:"_id" json:"-"`
	WorkspaceID    primitive.ObjectID `bson:"workspace_id" json:"-"`
	UserID         primitive.ObjectID `bson:"user_id" json:"-"`
	HashVersion    int                `bson:"hash_version" json:"-"`
	EnvironmentIDs []string           `bson:"environment_ids" json:"-"`
	RotationCount  int                `bson:"rotation_count" json:"-"`
	RevokedBy      primitive.ObjectID `bson:"revoked_by,omitempty" json:"-"`
	Hash           string             `bson:"hash" json:"-"`
	Name           string             `bson:"name" json:"-"`
	Scopes         []string           `bson:"scopes" json:"-"`
	ExpiresAt      time.Time          `bson:"expires_at" json:"-"`
	CreatedAt      time.Time          `bson:"created_at" json:"-"`
	UpdatedAt      time.Time          `bson:"updated_at" json:"-"`
	LastUsedAt     *time.Time         `bson:"last_used_at,omitempty" json:"-"`
	RevokedAt      *time.Time         `bson:"revoked_at,omitempty" json:"-"`
}

type APITokenResponse struct {
	Namespaces     []string   `json:"namespaces"`
	ID             string     `json:"id"`
	WorkspaceID    string     `json:"workspaceId"`
	UserID         string     `json:"userId"`
	EnvironmentIDs []string   `json:"environmentIds"`
	RotationCount  int        `json:"rotationCount"`
	Name           string     `json:"name"`
	Scopes         []string   `json:"scopes"`
	ExpiresAt      time.Time  `json:"expiresAt"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	LastUsedAt     *time.Time `json:"lastUsedAt"`
	RevokedAt      *time.Time `json:"revokedAt"`
}

func (t APIToken) Response() APITokenResponse {
	return APITokenResponse{ID: t.ID.Hex(), WorkspaceID: t.WorkspaceID.Hex(), UserID: t.UserID.Hex(), Name: t.Name, Scopes: t.Scopes, Namespaces: t.Namespaces, EnvironmentIDs: t.EnvironmentIDs, RotationCount: t.RotationCount, ExpiresAt: t.ExpiresAt, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, LastUsedAt: t.LastUsedAt, RevokedAt: t.RevokedAt}
}

type CreateAPITokenRequest struct {
	Namespaces     []string  `json:"namespaces,omitempty"`
	EnvironmentIDs []string  `json:"environmentIds,omitempty"`
	Name           string    `json:"name"`
	Scopes         []string  `json:"scopes"`
	ExpiresAt      time.Time `json:"expiresAt"`
}
type APITokenSecretResponse struct {
	Token  APITokenResponse `json:"token"`
	Secret string           `json:"secret"`
}
type APITokenListResponse struct {
	Items    []APITokenResponse `json:"items"`
	PageInfo PageInfo           `json:"pageInfo"`
}

func (r *CreateAPITokenRequest) UnmarshalJSON(raw []byte) error {
	type plain CreateAPITokenRequest
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for key := range fields {
		switch key {
		case "name", "scopes", "expiresAt", "environmentIds", "namespaces":
		default:
			return fmt.Errorf("unknown field %s", key)
		}
	}
	if value, present := fields["namespaces"]; present && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return fmt.Errorf("namespaces cannot be null")
	}
	var decoded plain
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	*r = CreateAPITokenRequest(decoded)
	return nil
}
