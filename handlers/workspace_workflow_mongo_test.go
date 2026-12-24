package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestWorkspaceWorkflowHTTPMongoAuthority(t *testing.T) {
	uri := os.Getenv("WORKFLOW_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set WORKFLOW_TEST_MONGO_URI for disposable actual Mongo")
	}
	ctx := context.Background()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(ctx, nil))
	defer func() { _ = client.Disconnect(ctx) }()
	db := client.Database("workflow_http_v2_" + primitive.NewObjectID().Hex())
	defer func() { _ = db.Drop(ctx) }()
	oldW, oldV, oldR, oldWS, oldE, oldAudit := database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.WorkspaceColl, database.EnvironmentColl, database.AuditEventColl
	database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.WorkspaceColl, database.EnvironmentColl, database.AuditEventColl = db.Collection("workflows"), db.Collection("versions"), db.Collection("runs"), db.Collection("workspaces"), db.Collection("environments"), db.Collection("audit")
	defer func() {
		database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.WorkspaceColl, database.EnvironmentColl, database.AuditEventColl = oldW, oldV, oldR, oldWS, oldE, oldAudit
	}()
	w, other, e, user, viewer := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	restricted := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"allowed"}}}}
	_, err = database.WorkspaceColl.InsertOne(ctx, models.Workspace{ID: w, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: user, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}, {ID: primitive.NewObjectID(), WorkspaceID: w, UserID: viewer, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive, AccessScope: restricted}}})
	require.NoError(t, err)
	_, err = database.EnvironmentColl.InsertOne(ctx, models.Environment{ID: e, WorkspaceID: w})
	require.NoError(t, err)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	actor := user
	token := false
	r.Use(func(c *gin.Context) {
		c.Set("userID", actor.Hex())
		if token {
			c.Set("apiTokenId", primitive.NewObjectID().Hex())
		}
		c.Next()
	})
	repo := repositories.NewWorkspaceRepository()
	g := r.Group("/v1/api/workspaces/:workspaceId/workflow-definitions", middleware.WorkspaceAuthorizationMiddleware(repo), middleware.WorkspaceRoleMiddleware(), middleware.ResourceScopeMiddleware(nil), middleware.SessionIdentityOnly())
	h := &WorkspaceWorkflowHandler{Service: services.NewWorkspaceWorkflowService()}
	audit := services.NewAuditEventService(repositories.NewAuditEventRepository())
	g.POST("", AuditedWorkflowMutation(audit, "workflow.created", h.Create))
	g.GET("", h.List)
	g.GET("/legacy", h.Legacy)
	g.GET("/:id", h.Get)
	g.PUT("/:id", AuditedWorkflowMutation(audit, "workflow.updated", h.Update))
	g.GET("/:id/versions", h.Versions)
	g.POST("/:id/versions", h.CreateVersion)
	g.GET("/:id/runs", h.Runs)
	g.POST("/:id/run", h.Runtime)
	request := func(method, path, body, key, revision string, want int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		if revision != "" {
			req.Header.Set("If-Match", revision)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code, rec.Body.String())
		return rec
	}
	base := "/v1/api/workspaces/" + w.Hex() + "/workflow-definitions"
	create := `{"name":"fixture","description":"saved only","environmentId":"` + e.Hex() + `","namespace":"allowed"}`
	request(http.MethodPost, base, create, uuid.NewString(), "", 428)
	key := uuid.NewString()
	rec := request(http.MethodPost, base, create, key, "0", 201)
	var result struct {
		Workflow models.WorkspaceWorkflowResponse `json:"workflow"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	id := result.Workflow.ID.Hex()
	rec = request(http.MethodPost, base, create, key, "0", 201)
	require.Equal(t, "true", rec.Header().Get("Idempotency-Replayed"))
	request(http.MethodPut, base+"/"+id, `{"name":"stale"}`, uuid.NewString(), "0", 409)
	request(http.MethodPost, base, `{"name":"a","name":"b"}`, uuid.NewString(), "0", 400)
	request(http.MethodPut, base+"/"+id, `{"nodes":[{"id":"a","type":"deployment","position":{"x":0,"y":0},"data":{"namespace":"allowed","namespace":"other"}}]}`, uuid.NewString(), "1", 400)
	request(http.MethodPost, base+"/"+id+"/versions", `{"name":"version"}`, uuid.NewString(), "1", 201)
	request(http.MethodGet, base+"/"+id+"/runs", "", "", "", 409)
	request(http.MethodPost, base+"/"+id+"/run", `{}`, "", "", 409)
	request(http.MethodGet, "/v1/api/workspaces/"+other.Hex()+"/workflow-definitions/"+id, "", "", "", 404)
	actor = viewer
	request(http.MethodGet, base+"/"+id, "", "", "", 200)
	request(http.MethodGet, base+"/"+id+"/versions", "", "", "", 200)
	request(http.MethodPut, base+"/"+id, `{"name":"denied"}`, uuid.NewString(), "2", 403)
	request(http.MethodGet, base+"/legacy", "", "", "", 403)
	token = true
	request(http.MethodGet, base+"/"+id, "", "", "", 403)
	token = false
}

func TestWorkspaceWorkflowStrictBodies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, body := range []string{
		`{"name":null,"description":"changed"}`,
		`{"nodes":null}`,
		`{"edges":null}`,
		`{"nodes":[{"id":"a","type":"configmap","data":{}}]}`,
		`{"nodes":[{"id":"a","type":"configmap","position":null,"data":{}}]}`,
		`{"nodes":[{"id":"a","type":"configmap","position":{},"data":{}}]}`,
		`{"nodes":[{"id":"a","type":"configmap","position":{"x":0},"data":{}}]}`,
		`{"nodes":[{"id":"a","type":"configmap","position":{"x":0,"y":null},"data":{}}]}`,
		`{"edges":[{"id":"edge","source":"a"}]}`,
	} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
		var req models.UpdateWorkspaceWorkflowRequest
		require.False(t, workflowBody(c, &req), body)
	}
	for _, body := range []string{`{}  {"trailing":true}`, `{}xxxxxxxxxxxxxxxxxxxx`, `[]`, `null`, `{"name":"a","name":"b"}`, `{"name":"a","Name":"b"}`, `{"nodes":[{"ID":"a"}]}`, `{"nodes":[{"id":"a","position":{"X":1}}]}`, `{"edges":[{"Source":"a"}]}`, `{"nodes":[{"data":{"x":1,"x":2}}]}`, strings.Repeat("[", 34) + strings.Repeat("]", 34)} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("POST", "/", bytes.NewBufferString(body))
		if strings.HasPrefix(body, "{}") {
			require.False(t, workflowNoBody(c), body)
		} else {
			var v models.UpdateWorkspaceWorkflowRequest
			require.False(t, workflowBody(c, &v), body)
		}
	}
	// Configuration keys are authored, case-sensitive data; strict structural
	// keys must not accidentally collapse them or strip their values.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"nodes":[{"id":"config","type":"configmap","position":{"x":0,"y":0},"data":{"namespace":"allowed","data":{"key":"lower","Key":"upper"}}}],"edges":[]}`))
	var req models.UpdateWorkspaceWorkflowRequest
	require.True(t, workflowBody(c, &req))
	clean, _, err := services.NormalizeWorkspaceWorkflowGraph(*req.Nodes, *req.Edges, "allowed")
	require.NoError(t, err)
	require.Equal(t, map[string]any{"key": "lower", "Key": "upper"}, clean[0].Data["data"])
}
