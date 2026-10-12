package middleware

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"testing"
)

type tokenAuthenticatorStub struct {
	token models.APIToken
	err   error
	used  int
}

type tokenResourceResolverStub struct{ environment primitive.ObjectID }

func (s tokenResourceResolverStub) ResolveApplicationEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error) {
	return s.environment, true, nil
}
func (s tokenResourceResolverStub) ResolveArtifactEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error) {
	return primitive.NilObjectID, false, nil
}
func (s tokenResourceResolverStub) ResolveReleaseEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error) {
	return primitive.NilObjectID, false, nil
}
func (s tokenResourceResolverStub) ResolvePlanEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error) {
	return primitive.NilObjectID, false, nil
}

func (s *tokenAuthenticatorStub) Authenticate(context.Context, string) (models.APIToken, error) {
	return s.token, s.err
}
func (s *tokenAuthenticatorStub) MarkUsed(context.Context, models.APIToken) error {
	s.used++
	return nil
}
func TestAPITokenBoundaryScopeRoleAndMembership(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w, u, env := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	for _, tc := range []struct {
		name, method, path, scope                              string
		status                                                 int
		disabled, wrongWorkspace, restricted, wrongEnvironment bool
		role                                                   models.MembershipRole
	}{
		{name: "read", method: "GET", path: "/applications", scope: "applications:read", status: 204},
		{name: "missing scope", method: "GET", path: "/applications", scope: "plans:read", status: 403},
		{name: "cross workspace", method: "GET", path: "/applications", scope: "applications:read", wrongWorkspace: true, status: 404},
		{name: "disabled member", method: "GET", path: "/applications", scope: "applications:read", disabled: true, status: 404},
		{name: "token lifecycle", method: "POST", path: "/api-tokens", scope: "applications:write", status: 403},
		{name: "future route", method: "GET", path: "/new-resource", scope: "applications:read", status: 403},
		{name: "unknown method", method: "DELETE", path: "/environments", scope: "environments:write", status: 403},
		{name: "role downgrade", method: "PATCH", path: "", scope: "workspaces:write", status: 403},
		{name: "role admin", method: "PATCH", path: "", scope: "workspaces:write", role: models.MembershipRoleAdmin, status: 204},
		{name: "restricted list", method: "GET", path: "/applications", scope: "applications:read", restricted: true, status: 403},
		{name: "restricted environment", method: "GET", path: "/environments/:environmentId", scope: "environments:read", restricted: true, status: 204},
		{name: "wrong environment", method: "GET", path: "/environments/:environmentId", scope: "environments:read", restricted: true, wrongEnvironment: true, status: 403},
		{name: "audit scope", method: "GET", path: "/audit-events", scope: "audit:read", role: models.MembershipRoleOwner, status: 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role := tc.role
			if role == "" {
				role = models.MembershipRoleMember
			}
			identity := models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Scopes: []string{tc.scope}}
			if tc.wrongWorkspace {
				identity.WorkspaceID = primitive.NewObjectID()
			}
			if tc.restricted {
				identity.EnvironmentIDs = []string{env.Hex()}
			}
			auth := &tokenAuthenticatorStub{token: identity}
			resolver := stubMembershipResolver{find: func(_ context.Context, workspace, user primitive.ObjectID) (models.Membership, bool, error) {
				status := models.MembershipStatusActive
				if tc.disabled {
					status = models.MembershipStatusDisabled
				}
				return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: workspace, UserID: user, Status: status, Role: role}, true, nil
			}}
			router := gin.New()
			router.Use(BetaAuthMiddleware(auth))
			group := router.Group("/v1/api/workspaces/:workspaceId")
			group.Use(WorkspaceAuthorizationMiddleware(resolver), APITokenAuthorizationMiddleware())
			group.Handle(tc.method, tc.path, func(c *gin.Context) { require.Equal(t, identity.ID.Hex(), c.GetString("apiTokenId")); c.Status(204) })
			suffix := tc.path
			if tc.path == "/environments/:environmentId" {
				id := env
				if tc.wrongEnvironment {
					id = primitive.NewObjectID()
				}
				suffix = "/environments/" + id.Hex()
			}
			req := httptest.NewRequest(tc.method, "/v1/api/workspaces/"+w.Hex()+suffix, nil)
			req.Header.Set("Authorization", "Bearer ko_fake")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			require.Equal(t, tc.status, response.Code, response.Body.String())
			if tc.status == 204 {
				require.Equal(t, 1, auth.used)
			} else {
				require.Equal(t, 0, auth.used)
			}
		})
	}
}
func TestAPITokensCannotBootstrapAndInvalidNeverFallsBack(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		auth := &tokenAuthenticatorStub{token: models.APIToken{ID: primitive.NewObjectID(), UserID: primitive.NewObjectID()}}
		if invalid {
			auth.err = errors.New("revoked")
		}
		router := gin.New()
		router.Use(BetaAuthMiddleware(auth))
		router.GET("/v1/api/workspaces", SessionIdentityOnly(), func(c *gin.Context) { t.Fatal("token reached identity handler") })
		req := httptest.NewRequest("GET", "/v1/api/workspaces", nil)
		req.Header.Set("Authorization", "Bearer ko_fake")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		expected := 403
		if invalid {
			expected = 401
		}
		require.Equal(t, expected, response.Code)
	}
}

func TestAPITokenMalformedIdentityFailsClosed(t *testing.T) {
	w, u := primitive.NewObjectID(), primitive.NewObjectID()
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("apiTokenIdentity", "malformed"); c.Set("userID", u.Hex()); c.Next() })
	resolver := stubMembershipResolver{find: func(_ context.Context, workspace, user primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: workspace, UserID: user, Status: models.MembershipStatusActive, Role: models.MembershipRoleOwner}, true, nil
	}}
	group := router.Group("/v1/api/workspaces/:workspaceId")
	group.Use(WorkspaceAuthorizationMiddleware(resolver), APITokenAuthorizationMiddleware())
	group.GET("/applications", func(c *gin.Context) { c.Status(204) })
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("GET", "/v1/api/workspaces/"+w.Hex()+"/applications", nil))
	require.Equal(t, 401, response.Code)
}

func TestAPITokenEnvironmentRestrictionResolvesApplication(t *testing.T) {
	w, u, env := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	identity := models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Scopes: []string{"applications:read"}, EnvironmentIDs: []string{env.Hex()}}
	auth := &tokenAuthenticatorStub{token: identity}
	membership := stubMembershipResolver{find: func(_ context.Context, workspace, user primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: workspace, UserID: user, Status: models.MembershipStatusActive, Role: models.MembershipRoleOwner}, true, nil
	}}
	router := gin.New()
	router.Use(BetaAuthMiddleware(auth))
	group := router.Group("/v1/api/workspaces/:workspaceId")
	group.Use(WorkspaceAuthorizationMiddleware(membership), APITokenAuthorizationMiddlewareWithResolver(tokenResourceResolverStub{environment: env}))
	group.GET("/applications/:applicationId", func(c *gin.Context) { c.Status(204) })
	request := httptest.NewRequest("GET", "/v1/api/workspaces/"+w.Hex()+"/applications/"+primitive.NewObjectID().Hex(), nil)
	request.Header.Set("Authorization", "Bearer ko_fake")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, 204, response.Code)
	identity.EnvironmentIDs = []string{primitive.NewObjectID().Hex()}
	auth.token = identity
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, 403, response.Code)
}
