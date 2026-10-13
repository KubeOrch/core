package services

import (
	"context"
	"fmt"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type membershipAccessScopeStore interface {
	SetMembershipAccessScope(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, *models.ResourceAccessScope, int64) (*models.Workspace, error)
}

func (s *WorkspaceService) WithScopeEnvironments(resolver APITokenEnvironmentResolver) *WorkspaceService {
	s.scopeEnvironments = resolver
	return s
}
func (s *WorkspaceService) SetMembershipAccessScope(ctx context.Context, actor, workspace, member primitive.ObjectID, scope *models.ResourceAccessScope, expectedRevision int64) (models.MembershipResponse, error) {
	current, manager, err := s.authorizedManager(ctx, actor, workspace)
	if err != nil {
		return models.MembershipResponse{}, err
	}
	if manager.AccessScope != nil {
		return models.MembershipResponse{}, ErrWorkspaceForbidden
	}
	target, found := findMembershipByID(current.Memberships, member)
	if !found {
		return models.MembershipResponse{}, ErrMembershipNotFound
	}
	if expectedRevision < 0 || target.AccessScopeRevision != expectedRevision {
		return models.MembershipResponse{}, ErrWorkspaceConflict
	}
	// Owners/admins remain unrestricted; clear grants before a separate promotion.
	if scope != nil && target.Role.CanManageMembers() {
		return models.MembershipResponse{}, ErrWorkspaceForbidden
	}
	if err := scope.Validate(); err != nil {
		return models.MembershipResponse{}, fmt.Errorf("%w: %s", ErrInvalidWorkspaceData, err)
	}
	if scope != nil {
		for _, grant := range scope.Environments {
			if s.scopeEnvironments == nil {
				return models.MembershipResponse{}, ErrWorkspaceForbidden
			}
			id, _ := primitive.ObjectIDFromHex(grant.EnvironmentID)
			environment, err := s.scopeEnvironments.GetEnvironment(ctx, workspace, id)
			if err != nil {
				return models.MembershipResponse{}, err
			}
			if environment == nil || environment.ID != id || environment.WorkspaceID != workspace {
				return models.MembershipResponse{}, ErrWorkspaceNotFound
			}
		}
	}
	store, ok := s.store.(membershipAccessScopeStore)
	if !ok {
		return models.MembershipResponse{}, ErrWorkspaceForbidden
	}
	updated, err := store.SetMembershipAccessScope(ctx, workspace, actor, member, scope, target.AccessScopeRevision)
	if err != nil {
		return models.MembershipResponse{}, mapRepositoryError(err)
	}
	result, found := findMembershipByID(updated.Memberships, member)
	if !found {
		return models.MembershipResponse{}, ErrWorkspaceConflict
	}
	return membershipResponse(result), nil
}
