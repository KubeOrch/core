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

func TestMongoApplicationAuthorizationFenceRejectsRacedUpdateAndArchive(t *testing.T) {
	uri := os.Getenv("SCOPE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set SCOPE_TEST_MONGO_URI to a disposable Mongo server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer func() { _ = client.Disconnect(context.Background()) }()
	db := client.Database("kubeorch_app_scope_" + primitive.NewObjectID().Hex())
	defer func() { _ = db.Drop(context.Background()) }()
	repo := &EnvironmentApplicationRepository{applications: db.Collection("applications")}
	workspace, environment, id := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	initial := models.Application{ID: id, WorkspaceID: workspace, EnvironmentID: environment, Name: "allowed", DesiredState: map[string]any{"namespace": "apps"}, UpdatedAt: time.Now().UTC().Truncate(time.Millisecond)}
	_, err = repo.applications.InsertOne(ctx, initial)
	require.NoError(t, err)
	authorizedCtx := models.WithApplicationAuthorization(ctx, initial)
	// An unrestricted owner moves the content after middleware authorized revision0.
	_, err = repo.UpdateApplication(ctx, workspace, id, bson.M{"desired_state": map[string]any{"namespace": "private"}})
	require.NoError(t, err)
	_, err = repo.applications.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"updated_at": initial.UpdatedAt}})
	require.NoError(t, err)
	_, err = repo.UpdateApplication(authorizedCtx, workspace, id, bson.M{"name": "unauthorized mutation"})
	require.ErrorIs(t, err, ErrApplicationNotFound)
	_, err = repo.ArchiveApplication(authorizedCtx, workspace, id, time.Now())
	require.ErrorIs(t, err, ErrApplicationNotFound)
	_, err = repo.GetApplication(authorizedCtx, workspace, id)
	require.ErrorIs(t, err, ErrApplicationNotFound)
	current, err := repo.GetApplication(ctx, workspace, id)
	require.NoError(t, err)
	require.Equal(t, "allowed", current.Name)
	require.Nil(t, current.ArchivedAt)
	require.EqualValues(t, 1, current.AuthorizationRevision)
	freshCtx := models.WithApplicationAuthorization(ctx, *current)
	updated, err := repo.UpdateApplication(freshCtx, workspace, id, bson.M{"description": "valid fresh mutation"})
	require.NoError(t, err)
	require.EqualValues(t, 2, updated.AuthorizationRevision)
	_, err = repo.ArchiveApplication(freshCtx, workspace, id, time.Now())
	require.ErrorIs(t, err, ErrApplicationNotFound)
	archived, err := repo.ArchiveApplication(models.WithApplicationAuthorization(ctx, *updated), workspace, id, time.Now())
	require.NoError(t, err)
	require.NotNil(t, archived.ArchivedAt)
	require.EqualValues(t, 3, archived.AuthorizationRevision)
}
