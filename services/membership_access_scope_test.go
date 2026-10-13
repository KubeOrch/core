package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
)

type scopeServiceStore struct {
	*memoryWorkspaceStore
	writes int
}

func (s *scopeServiceStore) SetMembershipAccessScope(_ context.Context, w, actor, member primitive.ObjectID, scope *models.ResourceAccessScope, revision int64) (*models.Workspace, error) {
	s.writes++
	workspace := s.workspaces[w]
	for i := range workspace.Memberships {
		if workspace.Memberships[i].ID == member {
			workspace.Memberships[i].AccessScope = scope
			workspace.Memberships[i].AccessScopeRevision++
		}
	}
	return cloneWorkspace(workspace), nil
}
func TestMembershipGrantsRejectEscalationForeignEnvironmentAndStaleRevision(t *testing.T) {
	w, owner, user, member, e := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	grants := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"apps"}}}}
	for _, test := range []struct {
		name            string
		manager, target models.MembershipRole
		revision        int64
		foreign         bool
		scope           *models.ResourceAccessScope
		wantError       error
	}{
		{name: "valid owner grant", manager: models.MembershipRoleOwner, target: models.MembershipRoleViewer, scope: grants},
		{name: "operator cannot manage", manager: models.MembershipRoleOperator, target: models.MembershipRoleViewer, scope: grants, wantError: ErrWorkspaceForbidden},
		{name: "owner cannot be restricted", manager: models.MembershipRoleOwner, target: models.MembershipRoleOwner, scope: grants, wantError: ErrWorkspaceForbidden},
		{name: "admin cannot be restricted", manager: models.MembershipRoleOwner, target: models.MembershipRoleAdmin, scope: grants, wantError: ErrWorkspaceForbidden},
		{name: "foreign environment", manager: models.MembershipRoleOwner, target: models.MembershipRoleViewer, scope: grants, foreign: true, wantError: ErrWorkspaceNotFound},
		{name: "stale revision", manager: models.MembershipRoleOwner, target: models.MembershipRoleViewer, scope: grants, revision: 3, wantError: ErrWorkspaceConflict},
		{name: "explicit deny all", manager: models.MembershipRoleAdmin, target: models.MembershipRoleOperator, scope: &models.ResourceAccessScope{}},
		{name: "explicit clear", manager: models.MembershipRoleAdmin, target: models.MembershipRoleOperator, scope: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &scopeServiceStore{memoryWorkspaceStore: newMemoryWorkspaceStore()}
			store.workspaces[w] = &models.Workspace{ID: w, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: owner, Role: test.manager, Status: models.MembershipStatusActive}, {ID: member, WorkspaceID: w, UserID: user, Role: test.target, Status: models.MembershipStatusActive}}}
			envWorkspace := w
			if test.foreign {
				envWorkspace = primitive.NewObjectID()
			}
			service := NewWorkspaceService(store, nil).WithScopeEnvironments(tokenEnvironmentResolver{environment: &models.Environment{ID: e, WorkspaceID: envWorkspace}})
			result, err := service.SetMembershipAccessScope(context.Background(), owner, w, member, test.scope, test.revision)
			if test.wantError != nil {
				require.ErrorIs(t, err, test.wantError)
				require.Zero(t, store.writes)
			} else {
				require.NoError(t, err)
				require.EqualValues(t, 1, result.AccessScopeRevision)
				require.Equal(t, test.scope, result.AccessScope)
			}
		})
	}
}
