package handlers

import (
	"bytes"
	"context"
	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type workflowMembership struct {
	role    models.MembershipRole
	user    primitive.ObjectID
	allowed bool
}

func (m *workflowMembership) FindMembership(_ context.Context, workspace, user primitive.ObjectID) (models.Membership, bool, error) {
	return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: workspace, UserID: user, Role: m.role, Status: models.MembershipStatusActive}, m.allowed, nil
}

func TestWorkspaceWorkflowHTTPMongoAuthorization(t *testing.T) {
	uri := os.Getenv("WORKFLOW_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set WORKFLOW_TEST_MONGO_URI for disposable Mongo acceptance")
	}
	ctx := context.Background()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(ctx, nil))
	db := client.Database("workflow_http_" + primitive.NewObjectID().Hex())
	defer client.Disconnect(ctx)
	defer db.Drop(ctx)
	s := &services.WorkspaceWorkflowService{Workflows: db.Collection("workflows"), Versions: db.Collection("workflow_versions"), Runs: db.Collection("workflow_runs")}
	oldW, oldV, oldR := database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl
	database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl = s.Workflows, s.Versions, s.Runs
	defer func() {
		database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl = oldW, oldV, oldR
	}()
	a, b, user := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	w := &models.Workflow{Name: "private"}
	require.NoError(t, s.Create(ctx, a, user, w))
	resolver := &workflowMembership{role: models.MembershipRoleViewer, user: user, allowed: true}
	token := false
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("userID", user.Hex())
		if token {
			c.Set("apiTokenId", "token")
		}
		c.Next()
	})
	g := r.Group("/v1/api/workspaces/:workspaceId/workflows", middleware.WorkspaceAuthorizationMiddleware(resolver), middleware.WorkspaceRoleMiddleware(), middleware.SessionIdentityOnly())
	h := &WorkspaceWorkflowHandler{Service: s}
	r.GET("/v1/api/workflows/:id", GetWorkflowHandler)
	r.POST("/v1/api/workflows/:id/save", SaveWorkflowHandler)
	r.POST("/v1/api/workflows/:id/run", RunWorkflowHandler)
	r.GET("/v1/api/workflows/:id/status/stream", StreamWorkflowStatusHandler)
	r.GET("/v1/api/workflows/:id/nodes/:nodeId/diagnostics", GetNodeDiagnosticsHandler)
	oldAudit := database.AuditEventColl
	database.AuditEventColl = db.Collection("audit_events")
	defer func() { database.AuditEventColl = oldAudit }()
	audit := services.NewAuditEventService(repositories.NewAuditEventRepository())
	g.GET("", h.List)
	g.GET("/legacy", h.Legacy)
	g.POST("/migrate", h.Migrate)
	g.POST("", h.Create)
	g.GET("/:id", h.Get)
	g.PUT("/:id", h.Update)
	g.DELETE("/:id", h.Delete)
	g.POST("/:id/clone", h.Clone)
	g.POST("/:id/save", h.Update)
	g.PUT("/:id/status", h.Update)
	g.GET("/:id/runs", h.Runs)
	g.POST("/:id/run", h.Runtime)
	g.GET("/:id/status/stream", h.Runtime)
	g.GET("/:id/versions", h.Versions)
	g.GET("/:id/versions/:version", h.Version)
	g.POST("/:id/versions", h.CreateVersion)
	g.PUT("/:id/versions/:version", h.UpdateVersion)
	g.POST("/:id/versions/:version/restore", AuditedWorkflowMutation(audit, "workflow.version_restored", h.Restore))
	g.GET("/:id/versions/compare", h.Compare)
	request := func(method, path, body string, want int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code, rec.Body.String())
		return rec
	}
	base := "/v1/api/workspaces/" + a.Hex() + "/workflows/" + w.ID.Hex()
	request("GET", base, "", 200)
	legacyPath := "/v1/api/workflows/" + w.ID.Hex()
	request("GET", legacyPath, "", 404)
	request("POST", legacyPath+"/save", `{"nodes":[],"edges":[]}`, 404)
	request("POST", legacyPath+"/run", `{}`, 410)
	request("GET", legacyPath+"/status/stream", "", 404)
	// Direct diagnostics are retired uniformly before any workflow/cluster lookup.
	request("GET", legacyPath+"/nodes/any/diagnostics", "", 410)
	request("POST", base+"/save", `{"nodes":[],"edges":[]}`, 403)
	request("POST", base+"/versions", `{}`, 403)
	request("POST", base+"/run", `{}`, 403)
	request("GET", "/v1/api/workspaces/"+a.Hex()+"/workflows/legacy", "", 403)
	request("POST", "/v1/api/workspaces/"+a.Hex()+"/workflows/migrate", `{"workflow_id":"`+w.ID.Hex()+`"}`, 403)
	resolver.role = models.MembershipRoleOperator
	foreign := "/v1/api/workspaces/" + b.Hex() + "/workflows/" + w.ID.Hex()
	for _, suffix := range []string{"", "/versions", "/versions/1", "/runs", "/status/stream"} {
		request("GET", foreign+suffix, "", 404)
	}
	for _, suffix := range []string{"/save", "/clone", "/versions", "/run", "/versions/1/restore"} {
		request("POST", foreign+suffix, `{}`, 404)
	}
	request("PUT", foreign, `{"name":"foreign"}`, 404)
	request("DELETE", foreign, "", 404)
	request("POST", base+"/save", `{"nodes":[],"edges":[]}`, 200)
	request("POST", base+"/versions", `{"name":"checkpoint"}`, 201)
	request("PUT", base+"/versions/2", `{"tag":"v2"}`, 200)
	request("GET", base+"/versions/compare?v1=1&v2=2", "", 200)
	request("POST", base+"/versions/1/restore", "", 200)
	request("POST", base+"/run", `{}`, 409)
	request("GET", base+"/status/stream", "", 409)
	request("PUT", base, `{"workspace_id":"`+b.Hex()+`"}`, 400)
	request("PUT", base, `{"owner_id":"`+primitive.NewObjectID().Hex()+`"}`, 400)

	large := &models.Workflow{Name: "audited restore", Nodes: []models.WorkflowNode{{ID: "large", Data: map[string]interface{}{"payload": strings.Repeat("x", 700<<10)}}}}
	require.NoError(t, s.Create(ctx, a, user, large))
	bigResponse := request("POST", "/v1/api/workspaces/"+a.Hex()+"/workflows/"+large.ID.Hex()+"/versions/1/restore", "", 200)
	require.Greater(t, bigResponse.Body.Len(), 1<<20)
	auditCount, err := db.Collection("audit_events").CountDocuments(ctx, bson.M{"action": "workflow.version_restored", "outcome": "succeeded"})
	require.NoError(t, err)
	require.EqualValues(t, 2, auditCount)
	token = true
	request("GET", base, "", 403)
	token = false
	resolver.allowed = false
	request(http.MethodGet, base, "", 404)
}
