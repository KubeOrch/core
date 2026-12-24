package repositories_test

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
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

// Opt-in integration coverage always uses its own uniquely named database.
func TestAgentMongoDurabilityCASAndRevocation(t *testing.T) {
	uri := os.Getenv("AGENT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set AGENT_TEST_MONGO_URI for disposable Mongo integration coverage")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer func() { _ = client.Disconnect(context.Background()) }()
	require.NoError(t, client.Ping(ctx, nil))
	db := client.Database("kubeorch_agent_test_" + primitive.NewObjectID().Hex())
	defer func() { _ = db.Drop(context.Background()) }()
	repoA := repositories.NewAgentRegistrationRepositoryWithDatabase(db)
	repoB := repositories.NewAgentRegistrationRepositoryWithDatabase(db)
	svcA := services.NewAgentRegistrationService(repoA)
	svcB := services.NewAgentRegistrationService(repoB)
	r, secret, err := svcA.CreateContext(ctx, primitive.NewObjectID(), primitive.NewObjectID(), "default", "agent", []string{"observe"})
	require.NoError(t, err)
	stored, found, err := repoB.LookupRegistrationContext(ctx, r.ID)
	require.NoError(t, err)
	require.True(t, found)
	require.NotEqual(t, secret, stored.SecretHash)
	session, credential, err := svcB.EnrollCredentialContext(ctx, r.ID, secret)
	require.NoError(t, err)
	_, _, err = svcA.EnrollCredentialContext(ctx, r.ID, secret)
	require.Error(t, err, "enrollment replay accepted")
	storedSession, found, err := repoA.LookupSessionContext(ctx, session.ID)
	require.NoError(t, err)
	require.True(t, found)
	require.NotEqual(t, credential, storedSession.CredentialHash)
	require.Equal(t, r.EnvironmentID, storedSession.EnvironmentID)
	require.Equal(t, r.Namespace, storedSession.Namespace)
	// A process/replica restart uses the same verified registration certificate,
	// but rotates the bearer atomically and invalidates the prior session.
	var rotations atomic.Int32
	var rotateWG sync.WaitGroup
	rotateStart := make(chan struct{})
	for i := 0; i < 12; i++ {
		rotateWG.Add(1)
		go func() {
			defer rotateWG.Done()
			<-rotateStart
			if _, _, err := svcA.ResumeCredentialContext(ctx, r.ID, session.ID); err == nil {
				rotations.Add(1)
			}
		}()
	}
	close(rotateStart)
	rotateWG.Wait()
	require.Equal(t, int32(1), rotations.Load())
	_, _, err = svcB.AuthorizeSessionContext(ctx, session.ID, r.ID, credential)
	require.ErrorIs(t, err, services.ErrAgentRevoked)
	registration, err := svcB.ResumeInfoContext(ctx, r.ID)
	require.NoError(t, err)
	session, credential, err = svcB.ResumeCredentialContext(ctx, r.ID, registration.CurrentSessionID)
	require.NoError(t, err)
	var wins atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			svc := svcA
			if i%2 == 0 {
				svc = svcB
			}
			if _, err := svc.HeartbeatMTLSContext(ctx, session.ID, r.ID, credential, 1); err == nil {
				wins.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	require.Equal(t, int32(1), wins.Load(), "concurrent duplicate sequence accepted")
	require.ErrorIs(t, svcA.RevokeScopedContext(ctx, primitive.NewObjectID(), r.ID), services.ErrAgentNotFound)
	_, err = svcB.HeartbeatMTLSContext(ctx, session.ID, r.ID, credential, 2)
	require.NoError(t, err)
	require.NoError(t, svcA.RevokeScopedContext(ctx, r.WorkspaceID, r.ID))
	_, err = svcB.HeartbeatMTLSContext(ctx, session.ID, r.ID, credential, 3)
	require.ErrorIs(t, err, services.ErrAgentRevoked)
	storedSession, found, err = repoB.LookupSessionContext(ctx, session.ID)
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, storedSession.RevokedAt)
	_, advanced, err := repoB.AdvanceSessionContext(ctx, session.ID, 100, time.Now(), time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.False(t, advanced, "revoked session revived")
	var raw bson.M
	require.NoError(t, db.Collection("agent_sessions").FindOne(ctx, bson.M{"_id": session.ID}).Decode(&raw))
	require.NotContains(t, raw, "credential")

	// Canceled writes must be observable to the caller and return no credential.
	dead, cancelDead := context.WithCancel(context.Background())
	cancelDead()
	_, badSecret, err := svcA.CreateContext(dead, primitive.NewObjectID(), primitive.NilObjectID, "ns", "never-created", []string{"observe"})
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	require.Empty(t, badSecret)
	count, err := db.Collection("agent_registrations").CountDocuments(ctx, bson.M{"name": "never-created"})
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestMongoLiveResourceNarrowingAndExplicitEmptyGrant(t *testing.T) {
	uri := os.Getenv("AGENT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set AGENT_TEST_MONGO_URI for disposable Mongo integration coverage")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer func() { _ = client.Disconnect(context.Background()) }()
	db := client.Database("kubeorch_agent_grants_" + primitive.NewObjectID().Hex())
	defer func() { _ = db.Drop(context.Background()) }()
	repo := repositories.NewAgentRegistrationRepositoryWithDatabase(db)
	agents := services.NewAgentRegistrationService(repo)
	pods := models.AgentResource{Version: "v1", Resource: "pods"}
	svcs := models.AgentResource{Version: "v1", Resource: "services"}
	maps := models.AgentResource{Version: "v1", Resource: "configmaps"}
	original := []models.AgentResource{pods, svcs}
	r, secret, err := agents.CreateScopedContext(ctx, primitive.NewObjectID(), primitive.NewObjectID(), "observed", "agent", []string{"observe"}, original)
	require.NoError(t, err)
	session, bearer, err := agents.EnrollCredentialContext(ctx, r.ID, secret)
	require.NoError(t, err)
	observations := services.NewAgentObservationService(repo, repositories.NewAgentObservationRepository(db))
	batch := func(resource string) models.AgentObservationBatch {
		return models.AgentObservationBatch{WorkspaceID: r.WorkspaceID.Hex(), EnvironmentID: r.EnvironmentID.Hex(), Capability: "observe", Sequence: 2, Events: []models.AgentObservationEvent{{Type: "ADDED", Object: models.AgentObservedObject{Namespace: r.Namespace, GroupVersion: "v1", Resource: resource, Name: "fixture"}}}}
	}
	_, err = db.Collection("agent_registrations").UpdateOne(ctx, bson.M{"_id": r.ID}, bson.M{"$set": bson.M{"resources": []models.AgentResource{svcs}}})
	require.NoError(t, err)
	_, err = observations.IngestMTLS(ctx, session.ID, r.ID, bearer, batch("pods"))
	require.ErrorIs(t, err, services.ErrObservationScope)
	heartbeat, err := agents.HeartbeatMTLSContext(ctx, session.ID, r.ID, bearer, 1)
	require.NoError(t, err)
	require.Equal(t, []models.AgentResource{svcs}, heartbeat.Resources)
	_, err = db.Collection("agent_registrations").UpdateOne(ctx, bson.M{"_id": r.ID}, bson.M{"$set": bson.M{"resources": bson.A{}}})
	require.NoError(t, err)
	empty, found, err := repo.LookupRegistrationContext(ctx, r.ID)
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, empty.Resources)
	require.Empty(t, empty.Resources)
	heartbeat, err = agents.HeartbeatMTLSContext(ctx, session.ID, r.ID, bearer, 2)
	require.NoError(t, err)
	require.NotNil(t, heartbeat.Resources)
	require.Empty(t, heartbeat.Resources)
	_, err = observations.IngestMTLS(ctx, session.ID, r.ID, bearer, batch("services"))
	require.ErrorIs(t, err, services.ErrObservationScope)
	_, err = db.Collection("agent_registrations").UpdateOne(ctx, bson.M{"_id": r.ID}, bson.M{"$set": bson.M{"resources": []models.AgentResource{pods, svcs, maps}}})
	require.NoError(t, err)
	heartbeat, err = agents.HeartbeatMTLSContext(ctx, session.ID, r.ID, bearer, 3)
	require.NoError(t, err)
	require.Equal(t, original, heartbeat.Resources)
	_, err = observations.IngestMTLS(ctx, session.ID, r.ID, bearer, batch("configmaps"))
	require.ErrorIs(t, err, services.ErrObservationScope)
	persisted, found, err := repo.LookupSessionContext(ctx, session.ID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, original, persisted.Resources)
}
