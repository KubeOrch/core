package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// A supported 100-snapshot definition can stay below the BSON budget while its
// 50-item JSON history page exceeds the former audit buffer through ordinary
// authored ConfigMap values. Exercise actual persisted authority, rendering and
// durable audit rather than testing a constant against itself.
func TestWorkspaceWorkflowAuditedEscapedHistoryMongoCapacity(t *testing.T) {
	uri := os.Getenv("WORKFLOW_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set WORKFLOW_TEST_MONGO_URI for disposable actual Mongo")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(ctx, nil))
	defer func() { require.NoError(t, client.Disconnect(context.Background())) }()
	db := client.Database("workflow_escaped_capacity_" + primitive.NewObjectID().Hex())
	defer func() { require.NoError(t, db.Drop(context.Background())) }()
	oldW, oldV, oldR, oldWS, oldE, oldAudit := database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.WorkspaceColl, database.EnvironmentColl, database.AuditEventColl
	database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.WorkspaceColl, database.EnvironmentColl, database.AuditEventColl = db.Collection("workflows"), db.Collection("versions"), db.Collection("runs"), db.Collection("workspaces"), db.Collection("environments"), db.Collection("audit")
	defer func() {
		database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.WorkspaceColl, database.EnvironmentColl, database.AuditEventColl = oldW, oldV, oldR, oldWS, oldE, oldAudit
	}()
	w, e, owner, id := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	_, err = database.WorkspaceColl.InsertOne(ctx, models.Workspace{ID: w, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: owner, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}}})
	require.NoError(t, err)
	_, err = database.EnvironmentColl.InsertOne(ctx, models.Environment{ID: e, WorkspaceID: w})
	require.NoError(t, err)
	value := strings.Repeat("\x01<>&", 2048)
	configuration := map[string]any{}
	for i := 0; i < 14; i++ {
		configuration[fmt.Sprintf("key-%02d", i)] = value
	}
	nodes := []models.WorkflowNode{{ID: "config", Type: "configmap", Data: map[string]any{"namespace": "allowed", "name": "authored-configuration", "data": configuration}}}
	graph, err := json.Marshal(models.UpdateWorkspaceWorkflowRequest{Nodes: &nodes})
	require.NoError(t, err)
	require.Less(t, len(graph), 1<<20, "each graph remains authorable inside the existing request limit")
	now := time.Now().UTC().Truncate(time.Millisecond)
	row := models.WorkspaceWorkflowDocument{ID: id, WorkspaceID: w, EnvironmentID: e, Namespace: "allowed", SchemaVersion: 2, OwnerID: owner, Revision: 100, Name: "escaped history fixture", Status: models.WorkflowStatusDraft, Nodes: nodes, Edges: []models.WorkflowEdge{}, CurrentVersion: 100, CreatedAt: now, UpdatedAt: now}
	for version := 1; version <= 100; version++ {
		operation := "snapshot"
		if version == 1 {
			operation = "migrate"
		}
		row.Versions = append(row.Versions, models.WorkspaceWorkflowSnapshot{ID: primitive.NewObjectID(), WorkspaceID: w, WorkflowID: id, EnvironmentID: e, Namespace: "allowed", Version: version, Nodes: nodes, Edges: []models.WorkflowEdge{}, CreatedAt: now, CreatedBy: owner})
		row.Receipts = append(row.Receipts, models.WorkspaceWorkflowReceipt{Key: fmt.Sprintf("%064x", version), Digest: strings.Repeat("a", 64), ActorID: owner, Operation: operation, Revision: int64(version), Version: version})
	}
	stored, err := bson.Marshal(row)
	require.NoError(t, err)
	require.Greater(t, len(stored), 11<<20)
	require.Less(t, len(stored), (12<<20)-1024)
	_, err = database.WorkflowColl.InsertOne(ctx, row)
	require.NoError(t, err)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", owner.Hex()); c.Next() })
	group := router.Group("/v1/api/workspaces/:workspaceId/workflow-definitions", middleware.WorkspaceAuthorizationMiddleware(repositories.NewWorkspaceRepository()), middleware.WorkspaceRoleMiddleware(), middleware.ResourceScopeMiddleware(nil), middleware.SessionIdentityOnly())
	handler := &WorkspaceWorkflowHandler{Service: services.NewWorkspaceWorkflowService()}
	group.GET("/:id/versions", AuditedWorkflowMutation(services.NewAuditEventService(repositories.NewAuditEventRepository()), "workflow.history_read", handler.Versions))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/api/workspaces/"+w.Hex()+"/workflow-definitions/"+id.Hex()+"/versions?limit=50", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("valid near-capacity history returned %d: %.512s", response.Code, response.Body.String())
	}
	require.Greater(t, response.Body.Len(), 32<<20, "regression must exercise the former response rejection")
	require.Less(t, response.Body.Len(), maxWorkflowAuditResponseBytes)
	var page struct {
		Versions []models.WorkspaceWorkflowSnapshot `json:"versions"`
		Total    int                                `json:"total"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &page))
	require.Equal(t, 100, page.Total)
	require.Len(t, page.Versions, 50)
	require.Equal(t, 100, page.Versions[0].Version)
	require.Equal(t, 51, page.Versions[49].Version)
	require.Equal(t, value, page.Versions[0].Nodes[0].Data["data"].(map[string]any)["key-00"])
	require.False(t, bytes.Contains(response.Body.Bytes(), []byte("workflow_receipts")))
	require.False(t, bytes.Contains(response.Body.Bytes(), []byte("storage_revision")))
	for _, outcome := range []string{"attempted", "succeeded"} {
		count, err := database.AuditEventColl.CountDocuments(ctx, bson.M{"workspace_id": w, "resource_id": id, "action": "workflow.history_read", "outcome": outcome})
		require.NoError(t, err)
		require.EqualValues(t, 1, count)
	}
}
