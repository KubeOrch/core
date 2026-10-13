package handlers

import (
	"context"
	"encoding/json"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"testing"
)

type handlerInventorySources struct {
	agents        *services.MemoryAgentStore
	registrations []models.AgentRegistration
}

func (s handlerInventorySources) FindObservationSource(ctx context.Context, w, id primitive.ObjectID) (models.AgentRegistration, bool, error) {
	r, ok, err := s.agents.LookupRegistrationContext(ctx, id)
	return r, ok && r.WorkspaceID == w, err
}
func (s handlerInventorySources) ListObservationSources(ctx context.Context, w, e, before primitive.ObjectID, limit int) ([]models.AgentRegistration, error) {
	rows := []models.AgentRegistration{}
	for _, r := range s.registrations {
		if r.WorkspaceID == w && (e.IsZero() || e == r.EnvironmentID) {
			rows = append(rows, r)
		}
	}
	return rows, nil
}

type handlerInventoryEnvironments struct {
	workspace, environment primitive.ObjectID
	application            *models.Application
}

func (e handlerInventoryEnvironments) GetEnvironment(_ context.Context, w, id primitive.ObjectID) (*models.Environment, error) {
	if w != e.workspace || id != e.environment {
		return nil, services.ErrInventoryNotFound
	}
	return &models.Environment{ID: id, WorkspaceID: w}, nil
}
func (e handlerInventoryEnvironments) GetApplication(_ context.Context, workspace, application primitive.ObjectID) (*models.Application, error) {
	if e.application != nil && e.application.ID == application && e.application.WorkspaceID == workspace {
		return e.application, nil
	}
	return nil, services.ErrInventoryNotFound
}

type inventoryTokenAuthenticator struct{}

func (inventoryTokenAuthenticator) Authenticate(context.Context, string) (models.APIToken, error) {
	return models.APIToken{}, nil
}
func (inventoryTokenAuthenticator) MarkUsed(context.Context, models.APIToken) error { return nil }

func TestInventoryHTTPNamespaceTokenScopesAndDurableDisconnect(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	w, e, user, member := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	agents := services.NewMemoryAgentStore()
	service := services.NewAgentRegistrationService(agents)
	a, secret, err := service.Create(w, e, "apps", "allowed", []string{"observe"})
	require.NoError(t, err)
	session, credential, err := service.EnrollCredential(a.ID, secret)
	require.NoError(t, err)
	denied, _, err := service.Create(w, e, "private", "hidden-source", []string{"observe"})
	require.NoError(t, err)
	observations := services.NewAgentObservationService(agents, repositories.NewMemoryAgentObservationStore())
	_, err = observations.Ingest(ctx, session.ID, credential, models.AgentObservationBatch{WorkspaceID: w.Hex(), EnvironmentID: e.Hex(), Capability: "observe", Sequence: 1, Events: []models.AgentObservationEvent{{Type: "ADDED", Object: models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: "apps", Name: "web", Fields: map[string]any{"phase": "Running", "data": "private-secret"}}}}})
	require.NoError(t, err)
	deniedApplication := &models.Application{ID: primitive.NewObjectID(), WorkspaceID: w, EnvironmentID: e, DesiredState: map[string]any{"nodes": []any{map[string]any{"type": "configmap", "data": map[string]any{"manifest": map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"namespace": "private"}}}}}}}
	h := ClusterInventoryHandler{Service: services.NewClusterInventoryService(handlerInventorySources{agents, []models.AgentRegistration{a, denied}}, handlerInventoryEnvironments{workspace: w, environment: e, application: deniedApplication}, observations), Agents: service}
	role := models.MembershipRoleViewer
	scope := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"apps"}}}}
	var token *models.APIToken
	audit := &auditRecorderStub{}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("userID", user.Hex())
		if token != nil {
			c.Set("apiTokenId", token.ID.Hex())
			c.Set("apiTokenIdentity", *token)
			c.Set("apiTokenAuthenticator", inventoryTokenAuthenticator{})
		}
	})
	g := r.Group("/v1/api/workspaces/:workspaceId")
	g.Use(middleware.WorkspaceAuthorizationMiddleware(stubWorkspaceMembershipResolver{find: func(_ context.Context, workspace, actor primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: member, WorkspaceID: w, UserID: user, Role: role, Status: models.MembershipStatusActive, AccessScope: scope}, workspace == w && actor == user, nil
	}}), middleware.WorkspaceRoleMiddleware(), middleware.ResourceScopeMiddleware(nil), middleware.APITokenAuthorizationMiddleware())
	g.GET("/clusters", h.List)
	g.GET("/clusters/:clusterId", h.Get)
	g.GET("/clusters/:clusterId/resources", h.Resources)
	g.GET("/clusters/:clusterId/resources/:resourceId", h.Resource)
	g.POST("/clusters/:clusterId/disconnect", middleware.SessionIdentityOnly(), AuditedMutation(audit, "agent_registration.revoked", h.Disconnect))
	root := "/v1/api/workspaces/" + w.Hex() + "/clusters"
	request := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		out := httptest.NewRecorder()
		r.ServeHTTP(out, req)
		return out
	}
	list := request("GET", root)
	require.Equal(t, 200, list.Code, list.Body.String())
	require.NotContains(t, list.Body.String(), "hidden-source")
	require.Contains(t, list.Body.String(), "allowed")
	deniedRead := request("GET", root+"/"+denied.ID.Hex()+"/resources")
	require.Equal(t, 404, deniedRead.Code)
	resources := request("GET", root+"/"+a.ID.Hex()+"/resources")
	require.Equal(t, 200, resources.Code, resources.Body.String())
	require.NotContains(t, resources.Body.String(), "private-secret")
	require.Equal(t, "no-store", resources.Header().Get("Cache-Control"))
	var inventory models.ObservedInventory
	require.NoError(t, json.Unmarshal(resources.Body.Bytes(), &inventory))
	require.Len(t, inventory.Items, 1)
	for _, id := range []primitive.ObjectID{deniedApplication.ID, primitive.NewObjectID()} {
		require.Equal(t, 404, request("GET", root+"/"+a.ID.Hex()+"/resources?applicationId="+id.Hex()).Code)
	}
	for _, id := range []primitive.ObjectID{primitive.NewObjectID(), primitive.NewObjectID()} {
		require.Equal(t, 404, request("GET", root+"?environmentId="+id.Hex()).Code)
	}
	detail := request("GET", root+"/"+a.ID.Hex()+"/resources/"+inventory.Items[0].ID)
	require.Equal(t, 200, detail.Code)
	require.Contains(t, detail.Body.String(), "web")
	for _, path := range []string{root + "/" + primitive.NewObjectID().Hex() + "/resources", "/v1/api/workspaces/" + primitive.NewObjectID().Hex() + "/clusters/" + a.ID.Hex() + "/resources"} {
		require.Equal(t, 404, request("GET", path).Code)
	}
	require.Equal(t, 403, request("POST", root+"/"+a.ID.Hex()+"/disconnect").Code)
	token = &models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: user, Scopes: []string{"clusters:read", "resources:read"}, EnvironmentIDs: []string{e.Hex()}, Namespaces: []string{"apps"}}
	require.Equal(t, 200, request("GET", root+"/"+a.ID.Hex()+"/resources").Code)
	token.Namespaces = []string{"private"}
	require.Equal(t, 404, request("GET", root+"/"+a.ID.Hex()+"/resources").Code)
	token.Namespaces = []string{"apps"}
	token.EnvironmentIDs = []string{primitive.NewObjectID().Hex()}
	require.Equal(t, 404, request("GET", root+"/"+a.ID.Hex()+"/resources").Code)
	token.EnvironmentIDs = []string{e.Hex()}
	token.Scopes = []string{"clusters:read"}
	require.Equal(t, 403, request("GET", root+"/"+a.ID.Hex()+"/resources").Code)
	token = nil
	scope = nil
	role = models.MembershipRoleOwner
	disconnected := request("POST", root+"/"+a.ID.Hex()+"/disconnect")
	require.Equal(t, 204, disconnected.Code, disconnected.Body.String())
	revoked := request("GET", root+"/"+a.ID.Hex()+"/resources")
	require.Equal(t, 200, revoked.Code)
	require.Contains(t, revoked.Body.String(), `"status":"revoked"`)
	require.NotContains(t, revoked.Body.String(), `"name":"web"`)
	require.True(t, len(audit.events) >= 2)
	for _, event := range audit.events {
		require.Equal(t, a.ID, event.ResourceID)
		require.Equal(t, w, event.WorkspaceID)
	}
	scope = &models.ResourceAccessScope{}
	require.Equal(t, 404, request("GET", root+"/"+a.ID.Hex()+"/resources").Code)
}
