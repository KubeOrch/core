package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type publicationTestStore struct {
	application      models.Application
	receipt          *models.BuildPublicationReceipt
	artifacts        map[primitive.ObjectID]models.Artifact
	revisions        map[primitive.ObjectID]models.BuildDesiredRevision
	releases         map[primitive.ObjectID]models.Release
	plans            map[primitive.ObjectID]models.Plan
	denied           bool
	failStage        string
	checks, acquired int
}

func (s *publicationTestStore) AcquireFence(_ context.Context, p models.BuildPublication, _ primitive.ObjectID) (*models.Application, error) {
	s.acquired++
	if s.denied || s.application.AuthorizationRevision != p.ApplicationRevision {
		return nil, repositories.ErrBuildPublicationConflict
	}
	app := s.application
	return &app, nil
}
func (s *publicationTestStore) CheckFence(ctx context.Context, _ models.BuildPublication, _ primitive.ObjectID) error {
	s.checks++
	if s.denied {
		return repositories.ErrBuildPublicationConflict
	}
	return ctx.Err()
}
func (s *publicationTestStore) ReleaseFence(context.Context, models.BuildPublication, primitive.ObjectID) error {
	return nil
}
func clonePublicationReceipt(receipt *models.BuildPublicationReceipt) *models.BuildPublicationReceipt {
	encoded, _ := bson.Marshal(receipt)
	var result models.BuildPublicationReceipt
	_ = bson.Unmarshal(encoded, &result)
	return &result
}
func (s *publicationTestStore) GetOrCreateReceipt(_ context.Context, r *models.BuildPublicationReceipt) (*models.BuildPublicationReceipt, error) {
	if s.receipt == nil {
		s.receipt = clonePublicationReceipt(r)
	}
	if s.receipt.InputHash != r.InputHash {
		return nil, repositories.ErrBuildPublicationConflict
	}
	return clonePublicationReceipt(s.receipt), nil
}
func (s *publicationTestStore) SaveReceipt(_ context.Context, r *models.BuildPublicationReceipt, previous string) error {
	if s.failStage == r.Stage {
		s.failStage = ""
		return errors.New("injected write failure")
	}
	if s.receipt.Stage != previous {
		return repositories.ErrBuildPublicationConflict
	}
	s.receipt = clonePublicationReceipt(r)
	return nil
}
func (s *publicationTestStore) PutArtifact(_ context.Context, a *models.Artifact) (primitive.ObjectID, error) {
	s.artifacts[a.ID] = *a
	return a.ID, nil
}
func (s *publicationTestStore) PutDesiredRevision(_ context.Context, r *models.BuildDesiredRevision) error {
	s.revisions[r.ID] = *r
	return nil
}
func (s *publicationTestStore) PutRelease(_ context.Context, r *models.Release) error {
	s.releases[r.ID] = *r
	return nil
}
func (s *publicationTestStore) PutPlan(_ context.Context, p *models.Plan) error {
	if _, ok := s.plans[p.ID]; !ok {
		s.plans[p.ID] = *p
	}
	return nil
}

type publicationAudit struct {
	events []models.AuditEvent
	fail   bool
}

func (a *publicationAudit) Record(_ context.Context, event models.AuditEvent) error {
	if a.fail {
		return errors.New("audit unavailable")
	}
	if !models.ValidAuditAction(event.Action) {
		return errors.New("unknown action")
	}
	a.events = append(a.events, event)
	return nil
}

func publicationFixture() (*publicationTestStore, *BuildPublicationService, models.BuildPublication) {
	w, a, e, u := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	store := &publicationTestStore{application: models.Application{ID: a, WorkspaceID: w, EnvironmentID: e, AuthorizationRevision: 4, DesiredState: map[string]any{"nodes": []any{map[string]any{"id": "web", "type": "deployment", "data": map[string]any{"templateValues": map[string]any{"Name": "web", "Namespace": "apps", "Image": "example/web:old"}}}, map[string]any{"id": "worker", "type": "job", "data": map[string]any{"templateValues": map[string]any{"Image": "example/worker:keep"}}}}}}, artifacts: map[primitive.ObjectID]models.Artifact{}, revisions: map[primitive.ObjectID]models.BuildDesiredRevision{}, releases: map[primitive.ObjectID]models.Release{}, plans: map[primitive.ObjectID]models.Plan{}}
	service := NewBuildPublicationService(store, &publicationAudit{})
	p := models.BuildPublication{BuildID: primitive.NewObjectID(), WorkspaceID: w, ApplicationID: a, EnvironmentID: e, ComponentID: "web", ApplicationRevision: 4, RegistryID: primitive.NewObjectID(), RegistryRevision: 3, SourceURL: "https://example.com/team/repo.git", SourceCommit: strings.Repeat("a", 40), ContextPath: ".", DockerfilePath: "Dockerfile", ImageRepository: "registry.example.com/team/web", ImageDigest: "sha256:" + strings.Repeat("b", 64), InitiatedByUserID: u}
	return store, service, p
}

func TestBuildPublicationImmutableSnapshotAndReviewOnlyPlan(t *testing.T) {
	store, service, p := publicationFixture()
	result, err := service.PublishBuild(context.Background(), p)
	require.NoError(t, err)
	require.Equal(t, "ready-for-review", result.Status)
	require.Len(t, store.artifacts, 1)
	require.Len(t, store.releases, 1)
	require.Len(t, store.plans, 1)
	require.Len(t, store.revisions, 1)
	original := store.application.DesiredState["nodes"].([]any)[0].(map[string]any)["data"].(map[string]any)["templateValues"].(map[string]any)
	require.Equal(t, "example/web:old", original["Image"])
	for _, snapshot := range store.revisions {
		raw, _ := bson.Marshal(snapshot.DesiredState)
		require.Contains(t, string(raw), p.ImageRepository+"@"+p.ImageDigest)
		require.Contains(t, string(raw), "example/worker:keep")
		require.Equal(t, result.DesiredRevision, snapshot.Revision)
	}
	for _, plan := range store.plans {
		require.Equal(t, models.PlanStatusProposed, plan.Status)
		require.Nil(t, plan.ApprovalRequest)
		require.Nil(t, plan.Decision)
		require.Equal(t, models.PlanCheckStatusUnknown, plan.Validation.Status)
		require.Equal(t, models.PlanCostStatusUnavailable, plan.Cost.Status)
		require.True(t, plan.Policy.SelfApprovalForbidden)
	}
	replay, err := service.PublishBuild(context.Background(), p)
	require.NoError(t, err)
	require.Equal(t, result, replay)
	require.Len(t, store.plans, 1)
	require.GreaterOrEqual(t, store.checks, 5)
}

func TestBuildPublicationRecoversEveryPartialStageWithoutDuplicates(t *testing.T) {
	for _, stage := range []string{"artifact", "release", "ready-for-review"} {
		t.Run(stage, func(t *testing.T) {
			store, service, p := publicationFixture()
			store.failStage = stage
			failed, err := service.PublishBuild(context.Background(), p)
			require.Error(t, err)
			require.Empty(t, failed.PlanID)
			result, err := service.PublishBuild(context.Background(), p)
			require.NoError(t, err)
			require.Equal(t, "ready-for-review", result.Status)
			require.Len(t, store.artifacts, 1)
			require.Len(t, store.releases, 1)
			require.Len(t, store.plans, 1)
			require.Len(t, store.revisions, 1)
		})
	}
}

func TestBuildPublicationRecoveryRechecksCurrentActorAndRevision(t *testing.T) {
	for _, change := range []string{"membership", "application"} {
		t.Run(change, func(t *testing.T) {
			store, service, p := publicationFixture()
			store.failStage = "artifact"
			_, err := service.PublishBuild(context.Background(), p)
			require.Error(t, err)
			if change == "membership" {
				store.denied = true
			} else {
				store.application.AuthorizationRevision++
			}
			result, err := service.PublishBuild(context.Background(), p)
			require.ErrorIs(t, err, ErrBuildPublicationStale)
			require.Empty(t, result.PlanID)
			require.Empty(t, store.plans)
			require.Empty(t, store.releases)
		})
	}
	store, service, p := publicationFixture()
	_, err := service.PublishBuild(context.Background(), p)
	require.NoError(t, err)
	store.denied = true
	result, err := service.PublishBuild(context.Background(), p)
	require.ErrorIs(t, err, ErrBuildPublicationStale)
	require.Empty(t, result.PlanID)
}

func TestBuildPublicationRejectsChangedInputAndMissingEvidence(t *testing.T) {
	store, service, p := publicationFixture()
	store.failStage = "artifact"
	_, err := service.PublishBuild(context.Background(), p)
	require.Error(t, err)
	p.ImageDigest = "sha256:" + strings.Repeat("c", 64)
	result, err := service.PublishBuild(context.Background(), p)
	require.ErrorIs(t, err, ErrBuildPublicationStale)
	require.Empty(t, result.PlanID)
	require.Empty(t, store.plans)
	for _, mutate := range []func(*models.BuildPublication){func(p *models.BuildPublication) { p.SourceURL = "http://example.com/repo" }, func(p *models.BuildPublication) { p.SourceCommit = "main" }, func(p *models.BuildPublication) { p.ImageDigest = "latest" }, func(p *models.BuildPublication) { p.RegistryRevision = 0 }} {
		store, service, p := publicationFixture()
		mutate(&p)
		_, err := service.PublishBuild(context.Background(), p)
		require.ErrorIs(t, err, ErrBuildPublicationUnavailable)
		require.Zero(t, store.acquired)
		require.Empty(t, store.artifacts)
	}
}

func TestBuildPublicationAuditFailureAndCancellationDoNotPublish(t *testing.T) {
	store, service, p := publicationFixture()
	service.audit = &publicationAudit{fail: true}
	_, err := service.PublishBuild(context.Background(), p)
	require.Error(t, err)
	require.Empty(t, store.artifacts)
	require.Empty(t, store.plans)
	store, service, p = publicationFixture()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = service.PublishBuild(ctx, p)
	require.Error(t, err)
	require.Empty(t, store.plans)
}

func TestBuildSnapshotRejectsAmbiguousUnsupportedAndSpoofedComponents(t *testing.T) {
	for _, change := range []func(*models.Application){
		func(a *models.Application) { a.DesiredState["workspaceId"] = primitive.NewObjectID().Hex() },
		func(a *models.Application) { a.DesiredState["nodes"].([]any)[0].(map[string]any)["type"] = "condition" },
		func(a *models.Application) {
			a.DesiredState["nodes"].([]any)[0].(map[string]any)["data"].(map[string]any)["manifest"] = map[string]any{"kind": "Deployment"}
		},
	} {
		store, service, p := publicationFixture()
		change(&store.application)
		_, err := service.PublishBuild(context.Background(), p)
		require.ErrorIs(t, err, ErrBuildPublicationUnavailable)
		require.Empty(t, store.artifacts)
	}
	store, _, _ := publicationFixture()
	_, _, err := buildDesiredSnapshot(&store.application, "absent", "registry.example.com/web@sha256:"+strings.Repeat("b", 64))
	require.ErrorIs(t, err, ErrBuildPublicationUnavailable)
	_, _, _, _, err = validateReleaseRequest(models.CreateReleaseRequest{ApplicationRevision: "r-test", ArtifactIDs: []string{primitive.NewObjectID().Hex()}, Source: models.ReleaseSource("managed-build")})
	require.ErrorIs(t, err, ErrInvalidReleaseData)
}
