package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

type MembershipRole string

const (
	MembershipRoleOwner    MembershipRole = "owner"
	MembershipRoleAdmin    MembershipRole = "admin"
	MembershipRoleMember   MembershipRole = "member" // Deprecated compatibility role; retains existing Beta permissions.
	MembershipRoleOperator MembershipRole = "operator"
	MembershipRoleViewer   MembershipRole = "viewer"
)

type MembershipStatus string

const (
	MembershipStatusActive   MembershipStatus = "active"
	MembershipStatusDisabled MembershipStatus = "disabled"
)

type Membership struct {
	AccessScopeRevision int64                `bson:"access_scope_revision,omitempty" json:"-"`
	AccessScope         *ResourceAccessScope `bson:"access_scope,omitempty" json:"-"`
	ID                  primitive.ObjectID   `bson:"_id" json:"-"`
	WorkspaceID         primitive.ObjectID   `bson:"workspace_id" json:"-"`
	UserID              primitive.ObjectID   `bson:"user_id" json:"-"`
	Role                MembershipRole       `bson:"role" json:"-"`
	Status              MembershipStatus     `bson:"status" json:"-"`
	CreatedAt           time.Time            `bson:"created_at" json:"-"`
	UpdatedAt           time.Time            `bson:"updated_at" json:"-"`
}

type Workspace struct {
	ID           primitive.ObjectID `bson:"_id" json:"-"`
	Name         string             `bson:"name" json:"-"`
	Description  string             `bson:"description,omitempty" json:"-"`
	Memberships  []Membership       `bson:"memberships" json:"-"`
	OwnerCount   int                `bson:"owner_count" json:"-"`
	CreatedBy    primitive.ObjectID `bson:"created_by" json:"-"`
	CreationKey  string             `bson:"creation_key" json:"-"`
	CreationHash string             `bson:"creation_hash" json:"-"`
	CreatedAt    time.Time          `bson:"created_at" json:"-"`
	UpdatedAt    time.Time          `bson:"updated_at" json:"-"`
}

type CreateWorkspaceRequest struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type UpdateWorkspaceRequest struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

type AddMembershipRequest struct {
	UserID string         `json:"userId"`
	Role   MembershipRole `json:"role"`
}

type UpdateMembershipRequest struct {
	Role MembershipRole `json:"role"`
}

type WorkspaceResponse struct {
	AccessScope *ResourceAccessScope `json:"accessScope,omitempty"`
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	Role        MembershipRole       `json:"role"`
	CreatedAt   time.Time            `json:"createdAt"`
	UpdatedAt   time.Time            `json:"updatedAt"`
}

type MembershipResponse struct {
	AccessScopeRevision int64                `json:"accessScopeRevision"`
	AccessScope         *ResourceAccessScope `json:"accessScope,omitempty"`
	ID                  string               `json:"id"`
	WorkspaceID         string               `json:"workspaceId"`
	UserID              string               `json:"userId"`
	Role                MembershipRole       `json:"role"`
	Status              MembershipStatus     `json:"status"`
	CreatedAt           time.Time            `json:"createdAt"`
	UpdatedAt           time.Time            `json:"updatedAt"`
}

type PageInfo struct {
	NextCursor *string `json:"nextCursor"`
	HasMore    bool    `json:"hasMore"`
}

type WorkspaceListResponse struct {
	Items    []WorkspaceResponse `json:"items"`
	PageInfo PageInfo            `json:"pageInfo"`
}

type MembershipListResponse struct {
	Items    []MembershipResponse `json:"items"`
	PageInfo PageInfo             `json:"pageInfo"`
}

func (r MembershipRole) IsValid() bool {
	switch r {
	case MembershipRoleOwner, MembershipRoleAdmin, MembershipRoleMember, MembershipRoleOperator, MembershipRoleViewer:
		return true
	default:
		return false
	}
}

func (r MembershipRole) CanManageMembers() bool {
	return r == MembershipRoleOwner || r == MembershipRoleAdmin
}

// AllowsScope is the canonical scoped-Beta operation policy. Unknown operations
// fail closed even for owners. Token grants must also use the closed token scope
// catalogue: tokens:manage-self is a route policy, not a delegatable token scope.
func (r MembershipRole) AllowsScope(scope string) bool {
	if !r.IsValid() {
		return false
	}
	switch scope {
	case "usage:read":
		return r.CanManageMembers()
	case "agents:rollouts:read":
		return true
	case "registries:legacy", "notifications:legacy", "workflows:legacy", "direct-clusters:legacy", "direct-clusters:read", "inbox:self", "alerts:read", "imports:read", "extensions:read", "builds:read":
		return true
	case "direct-clusters:manage", "alerts:manage", "imports:manage", "extensions:manage", "builds:write":
		return r.CanManageMembers()
	case "workspaces:read", "memberships:read", "environments:read", "applications:read", "artifacts:read", "releases:read", "plans:read", "integrations:read", "costs:read", "agents:read", "agents:events:read", "agents:logs:read", "clusters:read", "resources:read", "context:read", "insights:read", "tokens:manage-self", "workflows:read":
		return true
	case "workspaces:write", "memberships:write", "plans:approve", "audit:read", "agents:write", "clusters:write", "notifications:manage", "registries:manage":
		return r.CanManageMembers()
	case "environments:write":
		return r.CanManageMembers() || r == MembershipRoleMember
	case "applications:write", "artifacts:write", "releases:write", "plans:write", "integrations:write", "workflows:write":
		return r != MembershipRoleViewer
	default:
		return false
	}
}
