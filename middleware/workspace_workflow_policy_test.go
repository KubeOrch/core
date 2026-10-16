package middleware

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestWorkflowDefinitionVersionedPolicySessionsAndNamespaceAuthority(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w, u := primitive.NewObjectID(), primitive.NewObjectID()
	operations := 0
	for key, scope := range workspaceOperationScopes {
		if !strings.Contains(key, "/workflow-definitions") {
			continue
		}
		operations++
		method, path, _ := strings.Cut(key, " ")
		suffix := strings.TrimPrefix(path, "/v1/api/workspaces/:workspaceId")
		require.False(t, workflowNamespaceOperation(method, strings.Replace(suffix, "/workflow-definitions", "/workflows", 1)), "retired operations cannot inherit current namespace authority")
		for _, role := range []models.MembershipRole{models.MembershipRoleOwner, models.MembershipRoleAdmin, models.MembershipRoleOperator, models.MembershipRoleViewer, models.MembershipRoleMember} {
			for _, restricted := range []bool{false, true} {
				for _, token := range []bool{false, true} {
					t.Run(key+"/"+string(role)+"/"+map[bool]string{true: "restricted", false: "plain"}[restricted]+"/"+map[bool]string{true: "token", false: "session"}[token], func(t *testing.T) {
						var grants *models.ResourceAccessScope
						if restricted {
							grants = &models.ResourceAccessScope{}
						}
						membership := models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: role, Status: models.MembershipStatusActive, AccessScope: grants}
						resolver := stubMembershipResolver{find: func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
							return membership, true, nil
						}}
						auth := &tokenAuthenticatorStub{token: models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Scopes: []string{scope}}}
						router := gin.New()
						if token {
							router.Use(BetaAuthMiddleware(auth))
						} else {
							router.Use(func(c *gin.Context) { c.Set("userID", u.Hex()) })
						}
						called := false
						router.Handle(method, path, WorkspaceAuthorizationMiddleware(resolver), WorkspaceRoleMiddleware(), ResourceScopeMiddleware(nil), APITokenAuthorizationMiddleware(), SessionIdentityOnly(), func(c *gin.Context) { called = true; c.Status(204) })
						request := httptest.NewRequest(method, fillRoleTestPath(path), nil)
						parts := strings.Split(request.URL.Path, "/workspaces/")
						request.URL.Path = parts[0] + "/workspaces/" + w.Hex() + parts[1][24:]
						if token {
							request.Header.Set("Authorization", "Bearer ko_workflow_fixture")
						}
						response := httptest.NewRecorder()
						router.ServeHTTP(response, request)
						want := 204
						if token || !role.AllowsScope(scope) || restricted && !workflowNamespaceOperation(method, suffix) {
							want = 403
						}
						require.Equal(t, want, response.Code, response.Body.String())
						require.Equal(t, want == 204, called)
						require.Zero(t, auth.used)
						require.Empty(t, APITokenRouteScope(path, method))
					})
				}
			}
		}
	}
	require.Equal(t, 23, operations)
	for _, operation := range []struct{ method, path string }{{"GET", "/workflow-definitions/future"}, {"PATCH", "/workflow-definitions/:id"}, {"POST", "/workflow-definitions/:id/versions/:version/delete"}} {
		require.False(t, workflowNamespaceOperation(operation.method, operation.path))
		_, known := WorkspaceOperationScope(operation.method, "/v1/api/workspaces/:workspaceId"+operation.path)
		require.False(t, known)
	}
}
