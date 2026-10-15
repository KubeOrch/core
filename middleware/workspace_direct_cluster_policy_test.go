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

func TestWorkspaceDirectClusterPolicySessionRolesAndNamespaceReads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w, u := primitive.NewObjectID(), primitive.NewObjectID()
	for key, scope := range workspaceOperationScopes {
		if !strings.HasPrefix(scope, "direct-clusters:") {
			continue
		}
		method, path, _ := strings.Cut(key, " ")
		for _, role := range []models.MembershipRole{models.MembershipRoleOwner, models.MembershipRoleAdmin, models.MembershipRoleOperator, models.MembershipRoleViewer, models.MembershipRoleMember} {
			for _, restricted := range []bool{false, true} {
				for _, token := range []bool{false, true} {
					t.Run(key+"/"+string(role)+"/"+map[bool]string{true: "restricted", false: "plain"}[restricted]+"/"+map[bool]string{true: "token", false: "session"}[token], func(t *testing.T) {
						var grants *models.ResourceAccessScope
						if restricted {
							grants = &models.ResourceAccessScope{}
						}
						m := models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: role, Status: models.MembershipStatusActive, AccessScope: grants}
						resolver := stubMembershipResolver{find: func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
							return m, true, nil
						}}
						auth := &tokenAuthenticatorStub{token: models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Scopes: []string{"clusters:read", "clusters:write", "resources:read", scope}}}
						r := gin.New()
						if token {
							r.Use(BetaAuthMiddleware(auth))
						} else {
							r.Use(func(c *gin.Context) { c.Set("userID", u.Hex()) })
						}
						called := false
						r.Handle(method, path, WorkspaceAuthorizationMiddleware(resolver), WorkspaceRoleMiddleware(), ResourceScopeMiddleware(nil), APITokenAuthorizationMiddleware(), SessionIdentityOnly(), func(c *gin.Context) { called = true; c.Status(204) })
						request := httptest.NewRequest(method, fillRoleTestPath(path), strings.NewReader("{}"))
						parts := strings.Split(request.URL.Path, "/workspaces/")
						request.URL.Path = parts[0] + "/workspaces/" + w.Hex() + parts[1][24:]
						if token {
							request.Header.Set("Authorization", "Bearer ko_api_fixture")
						}
						response := httptest.NewRecorder()
						r.ServeHTTP(response, request)
						want := 204
						if token || scope == "direct-clusters:manage" && (!role.CanManageMembers() || restricted) || scope == "direct-clusters:legacy" && restricted {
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
}
