package routes

import (
	"context"
	"encoding/json"
	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// Exercise the actual production router, JWT middleware, live membership store,
// closed audit catalog, durable audit service, mutation and audit-query route.
func TestMongoProductionRouterMembershipScopeMutationAndAudit(t *testing.T) {
	uri := os.Getenv("SCOPE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set SCOPE_TEST_MONGO_URI to disposable MongoDB")
	}
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "hosted")
	previousJWT := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "membership-scope-runtime-fixture-signing-secret")
	t.Cleanup(func() { viper.Set("JWT_SECRET", previousJWT) })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("kubeorch_scope_router_" + primitive.NewObjectID().Hex())
	previousDB, previousWorkspace, previousEnvironment, previousAudit := database.Database, database.WorkspaceColl, database.EnvironmentColl, database.AuditEventColl
	database.Database = db
	database.WorkspaceColl = db.Collection("workspaces")
	database.EnvironmentColl = db.Collection("environments")
	database.AuditEventColl = db.Collection("audit_events")
	t.Cleanup(func() {
		database.Database = previousDB
		database.WorkspaceColl = previousWorkspace
		database.EnvironmentColl = previousEnvironment
		database.AuditEventColl = previousAudit
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(cleanup)
		_ = client.Disconnect(cleanup)
	})
	workspace, owner, user, member, environment := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	_, err = database.WorkspaceColl.InsertOne(ctx, models.Workspace{ID: workspace, OwnerCount: 1, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: workspace, UserID: owner, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}, {ID: member, WorkspaceID: workspace, UserID: user, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive}}})
	require.NoError(t, err)
	_, err = database.EnvironmentColl.InsertOne(ctx, models.Environment{ID: environment, WorkspaceID: workspace, Name: "Fixture"})
	require.NoError(t, err)
	token, err := services.GenerateJWTToken(owner, "scope-owner@example.test", models.RoleAdmin)
	require.NoError(t, err)
	gin.SetMode(gin.TestMode)
	router := SetupRouter()
	invoke := func(method, path, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		request.RemoteAddr = "192.0.2.221:12345"
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	mutationPath := "/v1/api/workspaces/" + workspace.Hex() + "/members/" + member.Hex() + "/access-scope"
	body := `{"accessScope":{"environments":[{"environmentId":"` + environment.Hex() + `","namespaces":["apps"]}]},"expectedRevision":0}`
	response := invoke(http.MethodPatch, mutationPath, body)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	var updated models.MembershipResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &updated))
	require.Equal(t, member.Hex(), updated.ID)
	require.EqualValues(t, 1, updated.AccessScopeRevision)
	require.True(t, updated.AccessScope.AllowsNamespace(environment, "apps"))
	var persisted models.Workspace
	require.NoError(t, database.WorkspaceColl.FindOne(ctx, bson.M{"_id": workspace}).Decode(&persisted))
	require.EqualValues(t, 1, persisted.Memberships[1].AccessScopeRevision)
	require.False(t, persisted.Memberships[1].AccessScope.AllowsNamespace(environment, "private"))
	auditPath := "/v1/api/workspaces/" + workspace.Hex() + "/audit-events?action=membership.access_scope_updated&resourceType=membership&resourceId=" + member.Hex()
	queried := invoke(http.MethodGet, auditPath, "")
	require.Equal(t, http.StatusOK, queried.Code, queried.Body.String())
	var events models.AuditEventListResponse
	require.NoError(t, json.Unmarshal(queried.Body.Bytes(), &events))
	require.Len(t, events.Items, 2)
	outcomes := map[string]bool{}
	operation := events.Items[0].OperationID
	for _, event := range events.Items {
		require.Equal(t, "membership.access_scope_updated", event.Action)
		require.Equal(t, "membership", event.ResourceType)
		require.Equal(t, member, event.ResourceID)
		require.Equal(t, owner, event.ActorID)
		require.Equal(t, workspace, event.WorkspaceID)
		require.Equal(t, operation, event.OperationID)
		outcomes[event.Outcome] = true
	}
	require.True(t, outcomes["attempted"])
	require.True(t, outcomes["succeeded"])
	// Missing accessScope must never be treated as an explicit clearing request.
	invalid := invoke(http.MethodPatch, mutationPath, `{"expectedRevision":1}`)
	require.Equal(t, http.StatusBadRequest, invalid.Code)
}
