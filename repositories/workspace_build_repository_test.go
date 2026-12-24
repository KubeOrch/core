package repositories

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestMongoWorkspaceBuildClaimsCancelExpiryAndPublicationAreFenced(t *testing.T) {
	uri := os.Getenv("BUILD_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set BUILD_TEST_MONGO_URI to disposable MongoDB")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer func() { _ = client.Disconnect(context.Background()) }()
	db := client.Database("build_claims_" + primitive.NewObjectID().Hex())
	defer func() { _ = db.Drop(context.Background()) }()
	repo := NewWorkspaceBuildRepository(db)
	require.NoError(t, repo.EnsureIndexes(ctx))
	w, a, u := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	job := &models.WorkspaceBuildJob{ID: primitive.NewObjectID(), WorkspaceID: w, ApplicationID: a, ActorID: u, Status: "queued", Active: true, Revision: 1, CreationKey: "request-one", Events: []models.WorkspaceBuildEvent{}}
	require.NoError(t, repo.Create(ctx, job))
	other := *job
	other.ID = primitive.NewObjectID()
	other.CreationKey = "request-two"
	require.ErrorIs(t, repo.Create(ctx, &other), ErrBuildConflict)
	claimed, err := repo.Claim(ctx, "worker-one")
	require.NoError(t, err)
	require.Equal(t, job.ID, claimed.ID)
	_, err = repo.Claim(ctx, "worker-two")
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	require.ErrorIs(t, repo.Heartbeat(ctx, job.ID, "wrong", "running"), ErrBuildConflict)
	require.NoError(t, repo.Heartbeat(ctx, job.ID, "worker-one", "running"))
	require.ErrorIs(t, repo.Cancel(ctx, w, a, job.ID, claimed.Revision+1), ErrBuildConflict)
	require.NoError(t, repo.Cancel(ctx, w, a, job.ID, claimed.Revision))
	require.ErrorIs(t, repo.Stage(ctx, job.ID, "worker-one", "push"), ErrBuildConflict)
	require.ErrorIs(t, repo.ImageReady(ctx, job.ID, "worker-one", "registry/image@sha256:abc", "sha256:abc"), ErrBuildConflict)
	require.NoError(t, repo.Finish(ctx, job.ID, "worker-one", "cancelled", nil, "cancelled"))
	require.NoError(t, repo.Create(ctx, &other))
	next, err := repo.Claim(ctx, "worker-two")
	require.NoError(t, err)
	_, err = repo.Collection.UpdateOne(ctx, bson.M{"_id": next.ID}, bson.M{"$set": bson.M{"lease_until": time.Now().Add(-time.Minute)}})
	require.NoError(t, err)
	require.ErrorIs(t, repo.ImageReady(ctx, next.ID, "worker-two", "anything", "anything"), ErrBuildConflict)
	require.NoError(t, repo.RecoverExpired(ctx))
	_, err = repo.Claim(ctx, "worker-three")
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	expired, err := repo.Get(ctx, w, a, next.ID)
	require.NoError(t, err)
	require.Equal(t, "failed", expired.Status)
	require.Equal(t, "worker_lease_expired", expired.FailureCode)
	_, err = repo.Get(ctx, primitive.NewObjectID(), a, next.ID)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	_, err = repo.Get(ctx, w, primitive.NewObjectID(), next.ID)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	third := *job
	third.ID = primitive.NewObjectID()
	third.CreationKey = "request-three"
	require.NoError(t, repo.Create(ctx, &third))
	thirdClaim, err := repo.Claim(ctx, "worker-four")
	require.NoError(t, err)
	require.NoError(t, repo.ImageReady(ctx, third.ID, "worker-four", "registry/image@sha256:abc", "sha256:abc"))
	_, err = repo.ClaimPublication(ctx, w, a, thirdClaim.ID, "worker-four", false, 0)
	require.NoError(t, err)
	require.ErrorIs(t, repo.Cancel(ctx, w, a, third.ID, thirdClaim.Revision+2), ErrBuildConflict)
	require.NoError(t, repo.Finish(ctx, third.ID, "worker-four", "completed", &models.BuildPublicationResult{Status: "ready-for-review"}, "ready_for_review"))
	completed, err := repo.Get(ctx, w, a, third.ID)
	require.NoError(t, err)
	require.Empty(t, completed.FailureCode)
	require.Equal(t, "ready_for_review", completed.Events[len(completed.Events)-1].Code)
	require.ErrorIs(t, repo.Finish(ctx, third.ID, "worker-four", "completed", nil, ""), ErrBuildConflict)
	_, err = repo.ClaimPublication(ctx, w, a, third.ID, "worker-five", true, 1)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	fourth := *job
	fourth.ID = primitive.NewObjectID()
	fourth.CreationKey = "request-four"
	require.NoError(t, repo.Create(ctx, &fourth))
	fourthClaim, err := repo.Claim(ctx, "worker-six")
	require.NoError(t, err)
	require.NoError(t, repo.Cancel(ctx, w, a, fourth.ID, fourthClaim.Revision))
	_, err = repo.Collection.UpdateOne(ctx, bson.M{"_id": fourth.ID}, bson.M{"$set": bson.M{"lease_until": time.Now().Add(-time.Minute)}})
	require.NoError(t, err)
	require.NoError(t, repo.RecoverExpired(ctx))
	recovered, err := repo.Get(ctx, w, a, fourth.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", recovered.Status)
	require.Equal(t, "cancelled", recovered.FailureCode)
}
