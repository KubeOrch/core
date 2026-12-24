package repositories_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type mongoInventoryAccess struct{ workspace, environment primitive.ObjectID }

func (a mongoInventoryAccess) WorkspaceID() primitive.ObjectID             { return a.workspace }
func (a mongoInventoryAccess) AllowsEnvironment(e primitive.ObjectID) bool { return e == a.environment }
func (a mongoInventoryAccess) AllowsDesiredState(e primitive.ObjectID, state map[string]any) bool {
	return a.AllowsEnvironment(e)
}
func (a mongoInventoryAccess) AllowsNamespace(e primitive.ObjectID, ns string) bool {
	return e == a.environment && ns == "apps"
}

type mongoInventoryEnvironment struct{ workspace, environment primitive.ObjectID }

func (e mongoInventoryEnvironment) GetEnvironment(_ context.Context, w, id primitive.ObjectID) (*models.Environment, error) {
	if w != e.workspace || id != e.environment {
		return nil, services.ErrInventoryNotFound
	}
	return &models.Environment{ID: id, WorkspaceID: w}, nil
}
func (e mongoInventoryEnvironment) GetApplication(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Application, error) {
	return nil, services.ErrInventoryNotFound
}

func TestClusterInventoryMongoCrossInstanceNarrowingAndRevocation(t *testing.T) {
	uri := os.Getenv("AGENT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set AGENT_TEST_MONGO_URI for disposable Mongo inventory coverage")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer func() { _ = client.Disconnect(context.Background()) }()
	require.NoError(t, client.Ping(ctx, nil))
	db := client.Database("kubeorch_inventory_test_" + primitive.NewObjectID().Hex())
	defer func() { _ = db.Drop(context.Background()) }()
	repoA := repositories.NewAgentRegistrationRepositoryWithDatabase(db)
	repoB := repositories.NewAgentRegistrationRepositoryWithDatabase(db)
	agentsA := services.NewAgentRegistrationService(repoA)
	agentsB := services.NewAgentRegistrationService(repoB)
	w, e := primitive.NewObjectID(), primitive.NewObjectID()
	r, secret, err := agentsA.CreateContext(ctx, w, e, "apps", "private", []string{"observe"})
	require.NoError(t, err)
	session, credential, err := agentsA.EnrollCredentialContext(ctx, r.ID, secret)
	require.NoError(t, err)
	observationsA := services.NewAgentObservationService(repoA, repositories.NewAgentObservationRepository(db))
	observationsB := services.NewAgentObservationService(repoB, repositories.NewAgentObservationRepository(db))
	batch := models.AgentObservationBatch{WorkspaceID: w.Hex(), EnvironmentID: e.Hex(), Capability: "observe", Sequence: 1, Snapshot: true, Events: []models.AgentObservationEvent{
		{Type: "ADDED", Object: models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: "apps", Name: "web", Fields: map[string]any{"phase": "Running", "password": "redact"}}},
		{Type: "ADDED", Object: models.AgentObservedObject{GroupVersion: "v1", Resource: "configmaps", Namespace: "apps", Name: "settings"}},
	}}
	_, err = observationsA.Ingest(ctx, session.ID, credential, batch)
	require.NoError(t, err)
	access := mongoInventoryAccess{w, e}
	inventory := services.NewClusterInventoryService(repoB, mongoInventoryEnvironment{w, e}, observationsB)
	initial, err := inventory.Get(ctx, access, r.ID)
	require.NoError(t, err)
	require.Len(t, initial.Items, 2)
	_, err = inventory.Get(ctx, mongoInventoryAccess{primitive.NewObjectID(), e}, r.ID)
	require.ErrorIs(t, err, services.ErrInventoryNotFound)
	_, found, err := repoB.FindObservationSource(ctx, primitive.NewObjectID(), r.ID)
	require.NoError(t, err)
	require.False(t, found)
	_, err = db.Collection("agent_registrations").UpdateOne(ctx, bson.M{"_id": r.ID, "workspace_id": w}, bson.M{"$set": bson.M{"resources": []models.AgentResource{{Version: "v1", Resource: "configmaps"}}}})
	require.NoError(t, err)
	narrowed, err := inventory.Get(ctx, access, r.ID)
	require.NoError(t, err)
	require.Len(t, narrowed.Items, 1)
	require.Equal(t, "settings", narrowed.Items[0].Name)
	// A restarted reader still sees the current durable grants.
	restarted := services.NewClusterInventoryService(repositories.NewAgentRegistrationRepositoryWithDatabase(db), mongoInventoryEnvironment{w, e}, services.NewAgentObservationService(repoA, repositories.NewAgentObservationRepository(db)))
	narrowed, err = restarted.Get(ctx, access, r.ID)
	require.NoError(t, err)
	require.Len(t, narrowed.Items, 1)
	require.NoError(t, agentsB.RevokeScopedContext(ctx, w, r.ID))
	revoked, err := restarted.Get(ctx, access, r.ID)
	require.NoError(t, err)
	require.Empty(t, revoked.Items)
	require.Equal(t, "revoked", revoked.Cluster.Status)
	stored, err := repositories.NewAgentObservationRepository(db).Get(ctx, w, e, r.ID)
	require.NoError(t, err)
	require.Len(t, stored.Objects, 2)
	rows, err := repoA.ListObservationSources(ctx, primitive.NewObjectID(), primitive.NilObjectID, primitive.NilObjectID, 25)
	require.NoError(t, err)
	require.Empty(t, rows)
}
