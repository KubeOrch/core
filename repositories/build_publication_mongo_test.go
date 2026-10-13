package repositories

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func publicationMongoFixture(t *testing.T) (context.Context, *BuildPublicationRepository, models.BuildPublication, primitive.ObjectID) {
	t.Helper()
	uri := os.Getenv("BUILD_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set BUILD_TEST_MONGO_URI to a disposable standalone Mongo server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	db := client.Database("kubeorch_build_publication_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() { _ = db.Drop(context.Background()) })
	repo := &BuildPublicationRepository{receipts: db.Collection("receipts"), revisions: db.Collection("revisions"), artifacts: db.Collection("artifacts"), releases: db.Collection("releases"), plans: db.Collection("plans"), applications: db.Collection("applications"), environments: db.Collection("environments"), workspaces: &WorkspaceRepository{collection: db.Collection("workspaces")}}
	p := models.BuildPublication{BuildID: primitive.NewObjectID(), WorkspaceID: primitive.NewObjectID(), ApplicationID: primitive.NewObjectID(), EnvironmentID: primitive.NewObjectID(), ApplicationRevision: 0, InitiatedByUserID: primitive.NewObjectID()}
	member := primitive.NewObjectID()
	other := primitive.NewObjectID()
	_, err = repo.workspaces.collection.InsertOne(ctx, models.Workspace{ID: p.WorkspaceID, OwnerCount: 2, Memberships: []models.Membership{{ID: member, UserID: p.InitiatedByUserID, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}, {ID: primitive.NewObjectID(), UserID: other, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}}})
	require.NoError(t, err)
	_, err = repo.applications.InsertOne(ctx, models.Application{ID: p.ApplicationID, WorkspaceID: p.WorkspaceID, EnvironmentID: p.EnvironmentID, DesiredState: map[string]any{}})
	require.NoError(t, err)
	_, err = repo.environments.InsertOne(ctx, models.Environment{ID: p.EnvironmentID, WorkspaceID: p.WorkspaceID})
	require.NoError(t, err)
	return ctx, repo, p, member
}

func TestMongoBuildPublicationFencesEveryApplicationAndMembershipMutation(t *testing.T) {
	ctx, repo, p, member := publicationMongoFixture(t)
	claim := primitive.NewObjectID()
	application, err := repo.AcquireFence(ctx, p, claim)
	require.NoError(t, err)
	require.EqualValues(t, 0, application.AuthorizationRevision)
	_, err = repo.AcquireFence(ctx, p, primitive.NewObjectID())
	require.ErrorIs(t, err, ErrBuildPublicationConflict)
	require.NoError(t, repo.CheckFence(ctx, p, claim))
	apps := &EnvironmentApplicationRepository{applications: repo.applications}
	_, err = apps.UpdateApplication(ctx, p.WorkspaceID, p.ApplicationID, bson.M{"name": "raced"})
	require.ErrorIs(t, err, ErrBuildPublicationConflict)
	_, err = apps.ArchiveApplication(ctx, p.WorkspaceID, p.ApplicationID, time.Now())
	require.ErrorIs(t, err, ErrBuildPublicationConflict)
	_, err = repo.workspaces.UpdateMembershipRole(ctx, p.WorkspaceID, p.InitiatedByUserID, member, models.MembershipRoleOwner, models.MembershipRoleViewer, true)
	require.ErrorIs(t, err, ErrConcurrentUpdate)
	err = repo.workspaces.RemoveMembership(ctx, p.WorkspaceID, p.InitiatedByUserID, member, models.MembershipRoleOwner, true)
	require.ErrorIs(t, err, ErrConcurrentUpdate)
	_, err = repo.workspaces.SetMembershipAccessScope(ctx, p.WorkspaceID, p.InitiatedByUserID, member, nil, 0)
	require.ErrorIs(t, err, ErrConcurrentUpdate)
	require.NoError(t, repo.ReleaseFence(ctx, p, primitive.NewObjectID()))
	require.NoError(t, repo.CheckFence(ctx, p, claim))
	require.NoError(t, repo.ReleaseFence(ctx, p, claim))
	updated, err := apps.UpdateApplication(ctx, p.WorkspaceID, p.ApplicationID, bson.M{"name": "current"})
	require.NoError(t, err)
	require.EqualValues(t, 1, updated.AuthorizationRevision)
	_, err = repo.AcquireFence(ctx, p, primitive.NewObjectID())
	require.ErrorIs(t, err, ErrBuildPublicationConflict)
	p.ApplicationRevision = 1
	claim = primitive.NewObjectID()
	_, err = repo.AcquireFence(ctx, p, claim)
	require.NoError(t, err)
	require.NoError(t, repo.ReleaseFence(ctx, p, claim))
	_, err = repo.workspaces.UpdateMembershipRole(ctx, p.WorkspaceID, p.InitiatedByUserID, member, models.MembershipRoleOwner, models.MembershipRoleViewer, true)
	require.NoError(t, err)
	_, err = repo.AcquireFence(ctx, p, primitive.NewObjectID())
	require.ErrorIs(t, err, ErrBuildPublicationConflict)
}

func TestMongoBuildPublicationLeaseExpiryAndImmutableReplay(t *testing.T) {
	ctx, repo, p, _ := publicationMongoFixture(t)
	claim := primitive.NewObjectID()
	_, err := repo.AcquireFence(ctx, p, claim)
	require.NoError(t, err)
	for _, coll := range []*mongo.Collection{repo.applications, repo.workspaces.collection} {
		_, err = coll.UpdateOne(ctx, bson.M{"build_publication.claim_id": claim}, mongo.Pipeline{{{Key: "$set", Value: bson.M{"build_publication.expires_at": bson.M{"$subtract": bson.A{"$$NOW", 1}}}}}})
		require.NoError(t, err)
	}
	require.ErrorIs(t, repo.CheckFence(ctx, p, claim), ErrBuildPublicationConflict)
	next := primitive.NewObjectID()
	_, err = repo.AcquireFence(ctx, p, next)
	require.NoError(t, err)
	require.NoError(t, repo.ReleaseFence(ctx, p, claim))
	require.NoError(t, repo.CheckFence(ctx, p, next))
	require.NoError(t, repo.ReleaseFence(ctx, p, next))
	now := time.Now().UTC().Truncate(time.Millisecond)
	r := &models.BuildPublicationReceipt{ID: p.BuildID, Publication: p, InputHash: "bound", ArtifactID: primitive.NewObjectID(), ReleaseID: primitive.NewObjectID(), PlanID: primitive.NewObjectID(), Stage: "prepared", CreatedAt: now, UpdatedAt: now, DesiredState: map[string]any{"nodes": []any{map[string]any{"id": "web", "data": map[string]any{"Image": "pinned"}}}}, DesiredRevision: "r-build-test"}
	saved, err := repo.GetOrCreateReceipt(ctx, r)
	require.NoError(t, err)
	require.Equal(t, r.ArtifactID, saved.ArtifactID)
	conflict := *r
	conflict.InputHash = "changed"
	_, err = repo.GetOrCreateReceipt(ctx, &conflict)
	require.ErrorIs(t, err, ErrBuildPublicationConflict)
	revision := &models.BuildDesiredRevision{ID: primitive.NewObjectID(), BuildID: p.BuildID, WorkspaceID: p.WorkspaceID, ApplicationID: p.ApplicationID, DesiredState: r.DesiredState, Revision: r.DesiredRevision, CreatedAt: now}
	require.NoError(t, repo.PutDesiredRevision(ctx, revision))
	require.NoError(t, repo.PutDesiredRevision(ctx, revision))
	revision.Revision = "changed"
	require.ErrorIs(t, repo.PutDesiredRevision(ctx, revision), ErrBuildPublicationConflict)
	plan := &models.Plan{ID: r.PlanID, WorkspaceID: p.WorkspaceID, ApplicationID: p.ApplicationID, DesiredRevision: r.DesiredRevision, CreatedBy: p.InitiatedByUserID, CreationHash: strings.Repeat("a", 64), Status: models.PlanStatusProposed}
	require.NoError(t, repo.PutPlan(ctx, plan))
	_, err = repo.plans.UpdateOne(ctx, bson.M{"_id": plan.ID}, bson.M{"$set": bson.M{"status": models.PlanStatusApproved}})
	require.NoError(t, err)
	require.NoError(t, repo.PutPlan(ctx, plan))
	var current models.Plan
	require.NoError(t, repo.plans.FindOne(ctx, bson.M{"_id": plan.ID}).Decode(&current))
	require.Equal(t, models.PlanStatusApproved, current.Status)
}
