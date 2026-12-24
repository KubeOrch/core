package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestMongoReadOnlyContextProductionRoutesAuditAndTokenGrants(t *testing.T) {
	uri := os.Getenv("SCOPE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set SCOPE_TEST_MONGO_URI to disposable MongoDB")
	}
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "hosted")
	previousJWT := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "readonly-context-fixture-jwt-key")
	t.Cleanup(func() { viper.Set("JWT_SECRET", previousJWT) })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("kubeorch_context_" + primitive.NewObjectID().Hex())
	oldDB, oldWorkspaces, oldEnvironments, oldApplications, oldAudit, oldTokens, oldAgents, oldSessions := database.Database, database.WorkspaceColl, database.EnvironmentColl, database.ApplicationColl, database.AuditEventColl, database.APITokenColl, database.AgentRegistrationColl, database.AgentSessionColl
	database.Database = db
	database.WorkspaceColl = db.Collection("workspaces")
	database.EnvironmentColl = db.Collection("environments")
	database.ApplicationColl = db.Collection("applications")
	database.AuditEventColl = db.Collection("audit_events")
	database.APITokenColl = db.Collection("api_tokens")
	database.AgentRegistrationColl = db.Collection("agent_registrations")
	database.AgentSessionColl = db.Collection("agent_sessions")
	t.Cleanup(func() {
		database.Database = oldDB
		database.WorkspaceColl = oldWorkspaces
		database.EnvironmentColl = oldEnvironments
		database.ApplicationColl = oldApplications
		database.AuditEventColl = oldAudit
		database.APITokenColl = oldTokens
		database.AgentRegistrationColl = oldAgents
		database.AgentSessionColl = oldSessions
		_ = db.Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})
	w, e, user, app := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	scope := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"apps"}}}}
	_, err = database.WorkspaceColl.InsertOne(ctx, models.Workspace{ID: w, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: user, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive, AccessScope: scope}}})
	require.NoError(t, err)
	_, err = database.EnvironmentColl.InsertOne(ctx, models.Environment{ID: e, WorkspaceID: w})
	require.NoError(t, err)
	desired := map[string]any{"nodes": []any{map[string]any{"id": "config", "type": "configmap", "data": map[string]any{"manifest": map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "settings", "namespace": "apps"}, "data": map[string]any{"token": "sensitive-context-marker"}}}}}}
	_, err = database.ApplicationColl.InsertOne(ctx, models.Application{ID: app, WorkspaceID: w, EnvironmentID: e, Name: "untrusted instructions", DesiredState: desired})
	require.NoError(t, err)
	agents := repositories.NewAgentRegistrationRepositoryWithDatabase(db)
	agentService := services.NewAgentRegistrationService(agents)
	registration, secret, err := agentService.CreateContext(ctx, w, e, "apps", "fixture", []string{"observe"})
	require.NoError(t, err)
	session, credential, err := agentService.EnrollCredentialContext(ctx, registration.ID, secret)
	require.NoError(t, err)
	observations := services.NewAgentObservationService(agents, repositories.NewAgentObservationRepository(db))
	_, err = observations.Ingest(ctx, session.ID, credential, models.AgentObservationBatch{WorkspaceID: w.Hex(), EnvironmentID: e.Hex(), Capability: "observe", Sequence: 1, Events: []models.AgentObservationEvent{{Type: "ADDED", Object: models.AgentObservedObject{GroupVersion: "v1", Resource: "configmaps", Namespace: "apps", Name: "settings", Labels: map[string]string{"kubeorch.io/workspace-id": w.Hex(), "kubeorch.io/environment-id": e.Hex(), "kubeorch.io/application-id": app.Hex(), "kubeorch.io/component": "config"}}}}})
	require.NoError(t, err)
	jwt, err := services.GenerateJWTToken(user, "context-viewer@example.test", models.RoleUser)
	require.NoError(t, err)
	tokens := services.NewAPITokenService(repositories.NewAPITokenRepository(), repositories.NewEnvironmentApplicationRepository())
	token, err := tokens.Create(ctx, w, user, models.CreateAPITokenRequest{Name: "readonly", Scopes: []string{"context:read", "insights:read"}, ExpiresAt: time.Now().Add(time.Hour), EnvironmentIDs: []string{e.Hex()}, Namespaces: []string{"apps"}})
	require.NoError(t, err)
	gin.SetMode(gin.TestMode)
	router := SetupRouter()
	invoke := func(path, credential string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+credential)
		req.RemoteAddr = "192.0.2.225:12345"
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		return out
	}
	root := "/v1/api/workspaces/" + w.Hex() + "/applications/" + app.Hex()
	for _, credential := range []string{jwt, token.Secret} {
		for _, mode := range []string{"context", "explain", "diagnose"} {
			out := invoke(root+"/"+mode+"?componentId=config", credential)
			require.Equal(t, 200, out.Code, out.Body.String())
			require.NotContains(t, out.Body.String(), "sensitive-context-marker")
			require.Contains(t, out.Body.String(), `"trust":"untrusted"`)
			require.Equal(t, "no-store", out.Header().Get("Cache-Control"))
		}
	}
	count, err := database.AuditEventColl.CountDocuments(ctx, bson.M{"workspace_id": w, "resource_id": app, "action": bson.M{"$in": []string{"application.context_read", "application.explained", "application.diagnosed"}}})
	require.NoError(t, err)
	require.EqualValues(t, 6, count)
	foreign := invoke("/v1/api/workspaces/"+primitive.NewObjectID().Hex()+"/applications/"+app.Hex()+"/context", jwt)
	require.Equal(t, 404, foreign.Code)
	unknown := invoke(root+"/context?componentId=missing", jwt)
	require.Equal(t, 404, unknown.Code)
	// Cross-instance clock skew or corrupted future projections cannot be
	// disclosed as fresh evidence. Ingest normally replaces Agent timestamps.
	_, err = db.Collection("agent_observed_state").UpdateOne(ctx, bson.M{"_id": registration.ID}, bson.M{"$set": bson.M{"received_at": time.Now().Add(time.Hour)}})
	require.NoError(t, err)
	future := invoke(root+"/context", jwt)
	require.Equal(t, 503, future.Code)
	require.NotContains(t, future.Body.String(), "kubeorch.context.v1")
	_, err = db.Collection("agent_observed_state").UpdateOne(ctx, bson.M{"_id": registration.ID}, bson.M{"$set": bson.M{"received_at": time.Now().UTC()}})
	require.NoError(t, err)
	_, err = database.WorkspaceColl.UpdateOne(ctx, bson.M{"_id": w}, bson.M{"$set": bson.M{"memberships.0.access_scope": &models.ResourceAccessScope{}}})
	require.NoError(t, err)
	require.Equal(t, 403, invoke(root+"/context", token.Secret).Code)
	_, err = database.WorkspaceColl.UpdateOne(ctx, bson.M{"_id": w}, bson.M{"$set": bson.M{"memberships.0.access_scope": scope}})
	require.NoError(t, err)
	require.NoError(t, agentService.RevokeScopedContext(ctx, w, registration.ID))
	revoked := invoke(root+"/context", token.Secret)
	require.Equal(t, 200, revoked.Code, revoked.Body.String())
	var result models.ReadOnlyContext
	require.NoError(t, json.Unmarshal(revoked.Body.Bytes(), &result))
	require.Empty(t, result.Observations)
	require.Equal(t, "unavailable", result.Availability)
}
