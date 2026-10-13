package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"strings"
	"testing"
)

type unusedBuildRegistry struct{}

func (unusedBuildRegistry) WithBuildRegistry(context.Context, primitive.ObjectID, primitive.ObjectID, models.BuildCredentialReference, func(context.Context, RegistryBuildCredential) error) error {
	panic("registry must not be reached before revision validation")
}

type unusedBuildExecutor struct{}

func (unusedBuildExecutor) Execute(context.Context, *models.WorkspaceBuildJob, RegistryBuildCredential, func(string) error) (string, string, error) {
	panic("executor must not be reached before revision validation")
}
func TestStaleBuildApplicationRevisionConflictsBeforeCredentialOrJobAccess(t *testing.T) {
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "community")
	w, u, a, e := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	member := &buildMembershipStub{m: models.Membership{WorkspaceID: w, UserID: u, Role: models.MembershipRoleAdmin, Status: models.MembershipStatusActive}}
	store := &buildApplicationStub{app: models.Application{ID: a, WorkspaceID: w, EnvironmentID: e, AuthorizationRevision: 2, DesiredState: map[string]any{}}, env: models.Environment{ID: e, WorkspaceID: w}}
	s := &WorkspaceBuildService{Enabled: true, Applications: store, Memberships: member, Registry: unusedBuildRegistry{}, Executor: unusedBuildExecutor{}}
	access := buildAccessStub{w: w, u: u, role: models.MembershipRoleAdmin, allowed: true}
	req := models.StartWorkspaceBuildRequest{ComponentID: "app", SourceCommit: strings.Repeat("a", 40), ImageRepository: "team/app", ExpectedApplicationRevision: 1}
	_, _, err := s.Start(context.Background(), access, a, req, "request-one")
	require.ErrorIs(t, err, ErrBuildStateChanged)
	req.ExpectedApplicationRevision = -1
	_, _, err = s.Start(context.Background(), access, a, req, "request-two")
	require.ErrorIs(t, err, ErrInvalidBuildRequest)
}

type buildMembershipStub struct{ m models.Membership }

func (s *buildMembershipStub) FindMembership(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
	return s.m, true, nil
}

type buildApplicationStub struct {
	app models.Application
	env models.Environment
}

func (s *buildApplicationStub) GetApplication(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Application, error) {
	return &s.app, nil
}
func (s *buildApplicationStub) GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error) {
	return &s.env, nil
}

type buildAccessStub struct {
	w, u     primitive.ObjectID
	revision int64
	role     models.MembershipRole
	allowed  bool
}

func (a buildAccessStub) WorkspaceID() primitive.ObjectID { return a.w }
func (a buildAccessStub) UserID() primitive.ObjectID      { return a.u }
func (a buildAccessStub) Role() models.MembershipRole     { return a.role }
func (a buildAccessStub) Restricted() bool                { return false }
func (a buildAccessStub) AccessScopeRevision() int64      { return a.revision }
func (a buildAccessStub) AllowsApplicationState(primitive.ObjectID, primitive.ObjectID, map[string]any) bool {
	return a.allowed
}
func TestWorkspaceBuildRechecksCanonicalApplicationAndCurrentMembership(t *testing.T) {
	w, u, a, e := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	member := &buildMembershipStub{m: models.Membership{WorkspaceID: w, UserID: u, Role: models.MembershipRoleAdmin, Status: models.MembershipStatusActive, AccessScopeRevision: 3}}
	store := &buildApplicationStub{app: models.Application{ID: a, WorkspaceID: w, EnvironmentID: e, DesiredState: map[string]any{}}, env: models.Environment{ID: e, WorkspaceID: w}}
	s := &WorkspaceBuildService{Applications: store, Memberships: member}
	access := buildAccessStub{w: w, u: u, revision: 3, role: models.MembershipRoleAdmin, allowed: true}
	_, err := s.authorizedApplication(context.Background(), access, a)
	require.NoError(t, err)
	member.m.AccessScopeRevision = 4
	_, err = s.authorizedApplication(context.Background(), access, a)
	require.ErrorIs(t, err, ErrBuildAuthorization)
	member.m.AccessScopeRevision = 3
	member.m.Status = models.MembershipStatusDisabled
	_, err = s.authorizedApplication(context.Background(), access, a)
	require.ErrorIs(t, err, ErrBuildAuthorization)
	member.m.Status = models.MembershipStatusActive
	store.app.WorkspaceID = primitive.NewObjectID()
	_, err = s.authorizedApplication(context.Background(), access, a)
	require.ErrorIs(t, err, ErrBuildAuthorization)
	store.app.WorkspaceID = w
	store.env.WorkspaceID = primitive.NewObjectID()
	_, err = s.authorizedApplication(context.Background(), access, a)
	require.ErrorIs(t, err, ErrBuildAuthorization)
	store.env.WorkspaceID = w
	store.app.DesiredState["applicationId"] = primitive.NewObjectID().Hex()
	_, err = s.authorizedApplication(context.Background(), access, a)
	require.ErrorIs(t, err, ErrBuildAuthorization)
}
func TestConfinedServiceHostedAndDisabledDriverFailBeforeStoreAccess(t *testing.T) {
	s := &WorkspaceBuildService{Enabled: true}
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "hosted")
	_, _, directErr := NewConfinedBuildExecutor().Execute(context.Background(), nil, RegistryBuildCredential{}, nil)
	require.ErrorIs(t, directErr, ErrBuildUnavailable)
	_, _, err := s.Start(context.Background(), nil, primitive.NewObjectID(), models.StartWorkspaceBuildRequest{}, "request-one")
	require.ErrorIs(t, err, ErrBuildUnavailable)
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "community")
	s.Enabled = false
	_, _, err = s.Start(context.Background(), nil, primitive.NewObjectID(), models.StartWorkspaceBuildRequest{}, "request-one")
	require.ErrorIs(t, err, ErrBuildUnavailable)
	_, err = GetBuildService().StartBuild(context.Background(), models.StartBuildRequest{}, primitive.NewObjectID())
	require.ErrorIs(t, err, ErrLegacyBuildRetired)
	GetBuildService().ExecuteBuild(primitive.NewObjectID())
}
