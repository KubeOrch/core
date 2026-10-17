package services

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"reflect"
	"time"
)

type WorkspaceUsageService struct {
	Store   *repositories.WorkspaceAdmissionRepository
	Members *repositories.WorkspaceRepository
}

func NewWorkspaceUsageService(db *mongo.Database) *WorkspaceUsageService {
	if db == nil {
		return &WorkspaceUsageService{}
	}
	return &WorkspaceUsageService{Store: repositories.WorkspaceAdmissionStore(db), Members: repositories.NewAgentEvidenceWorkspaceRepository(db)}
}
func (s *WorkspaceUsageService) ReadHeld(ctx context.Context, a AgentEvidenceAccess) (out models.WorkspaceUsageResponse, lease *AgentEvidenceReadLease, err error) {
	defer func() {
		if err != nil && !errors.Is(err, ErrCredentialAuthorization) {
			err = models.ErrWorkspaceQuotaUnavailable
		}
	}()
	if s == nil || s.Store == nil || s.Members == nil || a == nil {
		return out, nil, models.ErrWorkspaceQuotaUnavailable
	}
	op, cancel := context.WithTimeout(ctx, 12*time.Second)
	claim := primitive.NewObjectID()
	workspaceHeld, quotaHeld := false, false
	finish := func(outcome error) {
		defer cancel()
		if op.Err() != nil {
			return
		}
		clean, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		if quotaHeld {
			_ = s.Store.ReleaseUsage(clean, a.WorkspaceID(), claim)
		}
		if workspaceHeld {
			_ = s.Members.ReleaseBuildPublicationPolicy(clean, a.WorkspaceID(), claim)
		}
	}
	defer func() {
		if err != nil {
			finish(err)
		}
	}()
	membership, found, lookupErr := s.Members.FindMembership(op, a.WorkspaceID(), a.UserID())
	if lookupErr != nil {
		return out, nil, models.ErrWorkspaceQuotaUnavailable
	}
	if !found || membership.ID != a.MembershipID() || membership.WorkspaceID != a.WorkspaceID() || membership.UserID != a.UserID() || membership.Status != models.MembershipStatusActive || membership.Role != a.Role() || !membership.Role.CanManageMembers() || membership.AccessScope != nil || a.Restricted() || membership.AccessScopeRevision != a.AccessScopeRevision() {
		return out, nil, ErrCredentialAuthorization
	}
	if _, err = s.Members.AcquireInboxPolicy(op, membership, claim); err != nil {
		return out, nil, models.ErrWorkspaceQuotaUnavailable
	}
	workspaceHeld = true
	out, err = s.Store.AcquireUsage(op, a.WorkspaceID(), claim)
	if err != nil {
		return out, nil, err
	}
	quotaHeld = true
	validate := func() error {
		if op.Err() != nil {
			return op.Err()
		}
		current, found, err := s.Members.FindMembership(op, a.WorkspaceID(), a.UserID())
		if err != nil {
			return models.ErrWorkspaceQuotaUnavailable
		}
		if !found || !reflect.DeepEqual(current, membership) {
			return ErrCredentialAuthorization
		}
		if err = s.Members.CheckUsagePolicy(op, a.WorkspaceID(), a.UserID(), claim); err != nil {
			return err
		}
		return s.Store.CheckUsage(op, a.WorkspaceID(), claim, out.Revision)
	}
	if err = validate(); err != nil {
		return out, nil, err
	}
	return out, &AgentEvidenceReadLease{finish: finish, validate: validate}, nil
}
