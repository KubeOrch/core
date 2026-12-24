package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestMongoProductionRouterRegistryOwnershipEncryptionAndAudit(t *testing.T) {
	uri := os.Getenv("REGISTRY_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set REGISTRY_TEST_MONGO_URI to disposable MongoDB")
	}
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "hosted")
	previousJWT, previousKey := viper.Get("JWT_SECRET"), viper.Get("ENCRYPTION_KEY")
	viper.Set("JWT_SECRET", "registry-runtime-fixture-signing-secret")
	viper.Set("ENCRYPTION_KEY", "registry-runtime-fixture-encryption-key")
	t.Cleanup(func() { viper.Set("JWT_SECRET", previousJWT); viper.Set("ENCRYPTION_KEY", previousKey) })
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("registry_router_" + primitive.NewObjectID().Hex())
	previousDB, previousWorkspace, previousAudit := database.Database, database.WorkspaceColl, database.AuditEventColl
	database.Database = db
	database.WorkspaceColl = db.Collection("workspaces")
	database.AuditEventColl = db.Collection("audit_events")
	t.Cleanup(func() {
		database.Database = previousDB
		database.WorkspaceColl = previousWorkspace
		database.AuditEventColl = previousAudit
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	workspace, other, owner, viewer := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	_, err = database.WorkspaceColl.InsertOne(t.Context(), models.Workspace{ID: workspace, OwnerCount: 1, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: workspace, UserID: owner, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}, {ID: primitive.NewObjectID(), WorkspaceID: workspace, UserID: viewer, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive}}})
	require.NoError(t, err)
	_, err = database.WorkspaceColl.InsertOne(t.Context(), models.Workspace{ID: other, OwnerCount: 1, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: other, UserID: owner, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}}})
	require.NoError(t, err)
	ownerToken, err := services.GenerateJWTToken(owner, "registry-owner@example.test", models.RoleAdmin)
	require.NoError(t, err)
	viewerToken, err := services.GenerateJWTToken(viewer, "registry-viewer@example.test", models.RoleUser)
	require.NoError(t, err)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(401)
			return
		}
		if user == "fixture-private-user" && password == "fixture-private-password" {
			w.WriteHeader(200)
		} else {
			w.WriteHeader(401)
		}
	}))
	defer registry.Close()
	t.Setenv("REGISTRY_ALLOWED_ORIGINS", registry.URL)
	gin.SetMode(gin.TestMode)
	router := SetupRouter()
	count := 0
	invoke := func(method, path, body, revision, token string) *httptest.ResponseRecorder {
		count++
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
		if revision != "" {
			req.Header.Set("If-Match", revision)
		}
		req.RemoteAddr = "192.0.2.223:" + strconv.Itoa(12000+count)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		return response
	}
	root := "/v1/api/workspaces/" + workspace.Hex() + "/registry-credentials"
	body := `{"name":"Registry fixture","registryType":"custom","registryUrl":"` + registry.URL + `","credentials":{"username":"fixture-private-user","password":"fixture-private-password"}}`
	created := invoke("POST", root, body, "0", ownerToken)
	require.Equal(t, 201, created.Code, created.Body.String())
	require.NotContains(t, created.Body.String(), "fixture-private")
	require.Equal(t, "no-store", created.Header().Get("Cache-Control"))
	var response struct {
		Registry services.WorkspaceRegistryResponse `json:"registry"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &response))
	id, _ := primitive.ObjectIDFromHex(response.Registry.ID)
	var stored bson.M
	require.NoError(t, db.Collection("registries").FindOne(t.Context(), bson.M{"_id": id}).Decode(&stored))
	raw, err := bson.MarshalExtJSON(stored, false, false)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "fixture-private")
	require.NotContains(t, stored, "credentials")
	foreign := invoke("GET", "/v1/api/workspaces/"+other.Hex()+"/registry-credentials/"+id.Hex(), "", "", ownerToken)
	require.Equal(t, 404, foreign.Code, foreign.Body.String())
	for _, method := range []string{"GET", "POST"} {
		denied := invoke(method, root, body, "", viewerToken)
		require.Equal(t, 403, denied.Code, denied.Body.String())
	}
	tested := invoke("POST", root+"/"+id.Hex()+"/test", "", "1", ownerToken)
	require.Equal(t, 200, tested.Code, tested.Body.String())
	query := invoke("GET", "/v1/api/workspaces/"+workspace.Hex()+"/audit-events?action=registry.created&resourceType=registry&resourceId="+id.Hex(), "", "", ownerToken)
	require.Equal(t, 200, query.Code, query.Body.String())
	var audit models.AuditEventListResponse
	require.NoError(t, json.Unmarshal(query.Body.Bytes(), &audit))
	require.Len(t, audit.Items, 1) // Attempt has no record ID; completion identifies the created record.
	require.Equal(t, "succeeded", audit.Items[0].Outcome)
	require.Equal(t, owner, audit.Items[0].ActorID)
	require.Equal(t, id, audit.Items[0].ResourceID)
	allEvents, err := database.AuditEventColl.Find(t.Context(), bson.M{"workspace_id": workspace, "action": bson.M{"$in": bson.A{"registry.created", "registry.tested"}}})
	require.NoError(t, err)
	defer func() { _ = allEvents.Close(t.Context()) }()
	var events []models.AuditEvent
	require.NoError(t, allEvents.All(t.Context(), &events))
	require.Len(t, events, 4)
	eventsJSON, err := json.Marshal(events)
	require.NoError(t, err)
	require.NotContains(t, string(eventsJSON), "fixture-private")
	// A stale JWT still resolves current membership. Restricted administrators
	// cannot rotate/delete and cannot authorize the service directly.
	_, err = database.WorkspaceColl.UpdateOne(t.Context(), bson.M{"_id": workspace}, bson.M{"$set": bson.M{"memberships.0.access_scope": models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{}}}})
	require.NoError(t, err)
	denied := invoke("PUT", root+"/"+id.Hex(), body, "2", ownerToken)
	require.Equal(t, 403, denied.Code, denied.Body.String())
	// The old public service is retired as well; canonical authority is proved
	// independently inside the explicit management service.
	_, err = services.GetWorkspaceRegistryService().Update(t.Context(), models.RegistryScope{WorkspaceID: workspace, UserID: owner}, id, 2, services.WorkspaceRegistryRequest{})
	require.Error(t, err)
}
