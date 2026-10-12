package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type deliveryHandlerStub struct {
	calls int
	query services.OpenCostQuery
	err   error
}

func (s *deliveryHandlerStub) Manifests(_ context.Context, w, a primitive.ObjectID) (models.ApplicationManifestResponse, error) {
	s.calls++
	return models.ApplicationManifestResponse{WorkspaceID: w.Hex(), ApplicationID: a.Hex()}, s.err
}
func (s *deliveryHandlerStub) Costs(_ context.Context, w, a, i primitive.ObjectID, q services.OpenCostQuery) (models.ApplicationCostResponse, error) {
	s.calls++
	s.query = q
	return models.ApplicationCostResponse{WorkspaceID: w.Hex(), ApplicationID: a.Hex(), IntegrationID: i.Hex()}, s.err
}

type deliveryTokenStub struct {
	token models.APIToken
	used  int
}

func (s *deliveryTokenStub) Authenticate(context.Context, string) (models.APIToken, error) {
	return s.token, nil
}
func (s *deliveryTokenStub) MarkUsed(context.Context, models.APIToken) error { s.used++; return nil }

type deliveryResolver struct{ workspace, application, environment primitive.ObjectID }

func (r deliveryResolver) ResolveApplicationEnvironment(_ context.Context, w, a primitive.ObjectID) (primitive.ObjectID, bool, error) {
	return r.environment, w == r.workspace && a == r.application, nil
}
func (r deliveryResolver) ResolveArtifactEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error) {
	return primitive.NilObjectID, false, nil
}
func (r deliveryResolver) ResolveReleaseEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error) {
	return primitive.NilObjectID, false, nil
}
func (r deliveryResolver) ResolvePlanEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error) {
	return primitive.NilObjectID, false, nil
}
func deliveryHandlerRouter(stub *deliveryHandlerStub, token *deliveryTokenStub, resolver deliveryResolver, audit *auditRecorderStub) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.RequestIDMiddleware(), middleware.BetaAuthMiddleware(token))
	members := stubWorkspaceMembershipResolver{find: func(_ context.Context, w, u primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive}, w == resolver.workspace, nil
	}}
	scoped := router.Group("/v1/api/workspaces/:workspaceId")
	scoped.Use(middleware.WorkspaceAuthorizationMiddleware(members), middleware.WorkspaceRoleMiddleware(), middleware.APITokenAuthorizationMiddlewareWithResolver(resolver, audit))
	h := NewApplicationDeliveryHandler(stub)
	h.now = func() time.Time { return time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC) }
	scoped.GET("/applications/:applicationId/manifests", h.Manifests)
	scoped.GET("/applications/:applicationId/costs", h.Costs)
	return router
}
func TestApplicationDeliveryRoutesAuthorizeRestrictedViewerTokenAndAudit(t *testing.T) {
	w, a, e := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	resolver := deliveryResolver{w, a, e}
	for _, endpoint := range []string{"manifests", "costs"} {
		t.Run(endpoint, func(t *testing.T) {
			scope := "applications:read"
			suffix := ""
			if endpoint == "costs" {
				scope = "costs:read"
				suffix = "?integrationId=" + primitive.NewObjectID().Hex()
			}
			for _, test := range []struct {
				name      string
				scope     string
				env       primitive.ObjectID
				workspace primitive.ObjectID
				status    int
			}{
				{"allowed", scope, e, w, 200}, {"missing-scope", "plans:read", e, w, 403}, {"wrong-env", scope, primitive.NewObjectID(), w, 403}, {"foreign-workspace", scope, e, primitive.NewObjectID(), 404},
			} {
				t.Run(test.name, func(t *testing.T) {
					token := &deliveryTokenStub{token: models.APIToken{ID: primitive.NewObjectID(), UserID: primitive.NewObjectID(), WorkspaceID: w, Scopes: []string{test.scope}, EnvironmentIDs: []string{test.env.Hex()}}}
					stub := &deliveryHandlerStub{}
					audit := &auditRecorderStub{}
					router := deliveryHandlerRouter(stub, token, resolver, audit)
					req := httptest.NewRequest(http.MethodGet, "/v1/api/workspaces/"+test.workspace.Hex()+"/applications/"+a.Hex()+"/"+endpoint+suffix, nil)
					req.Header.Set("Authorization", "Bearer ko_test")
					response := httptest.NewRecorder()
					router.ServeHTTP(response, req)
					require.Equal(t, test.status, response.Code, response.Body.String())
					if test.status == 200 {
						assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
						assert.Equal(t, 1, stub.calls)
						assert.Equal(t, 1, token.used)
						require.Len(t, audit.events, 1)
						assert.Equal(t, "api_token.authenticated", audit.events[0].Action)
						if endpoint == "costs" {
							assert.Equal(t, 24*time.Hour, stub.query.End.Sub(stub.query.Start))
							assert.True(t, stub.query.IncludeSevenDay)
						}
					} else {
						assert.Zero(t, stub.calls)
						assert.Zero(t, token.used)
						assert.Empty(t, audit.events)
					}
				})
			}
		})
	}
}
func TestApplicationCostsRejectUserScopeSpoofAndUnboundedQueries(t *testing.T) {
	w, a, e := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	resolver := deliveryResolver{w, a, e}
	token := &deliveryTokenStub{token: models.APIToken{ID: primitive.NewObjectID(), UserID: primitive.NewObjectID(), WorkspaceID: w, Scopes: []string{"costs:read", "applications:read"}, EnvironmentIDs: []string{e.Hex()}}}
	stub := &deliveryHandlerStub{}
	router := deliveryHandlerRouter(stub, token, resolver, &auditRecorderStub{})
	base := "/v1/api/workspaces/" + w.Hex() + "/applications/" + a.Hex() + "/costs"
	id := primitive.NewObjectID().Hex()
	for _, query := range []string{"", "?integrationId=invalid", "?integrationId=" + id + "&applicationId=" + a.Hex(), "?integrationId=" + id + "&environmentId=" + e.Hex(), "?integrationId=" + id + "&integrationId=" + id, "?integrationId=" + id + "&start=2026-01-01T00:00:00Z&end=2026-10-12T00:00:00Z", "?integrationId=" + id + "&limit=1001", "?integrationId=" + id + "&start=invalid", "?integrationId=" + id + "&sevenDay=invalid"} {
		response := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, base+query, nil)
		req.Header.Set("Authorization", "Bearer ko_test")
		router.ServeHTTP(response, req)
		assert.Equal(t, 400, response.Code, response.Body.String())
		assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	}
	response := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, strings.TrimSuffix(base, "costs")+"manifests?workspaceId=spoofed", nil)
	req.Header.Set("Authorization", "Bearer ko_test")
	router.ServeHTTP(response, req)
	assert.Equal(t, 400, response.Code)
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	assert.Zero(t, stub.calls)
}
