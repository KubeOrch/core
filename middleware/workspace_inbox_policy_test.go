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

func TestWorkspaceInboxPolicyPersonalSessionsRestrictedGrantsAndTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w, u := primitive.NewObjectID(), primitive.NewObjectID()
	for key, scope := range workspaceOperationScopes {
		if scope != "inbox:self" {
			continue
		}
		method, path, _ := strings.Cut(key, " ")
		for _, role := range []models.MembershipRole{models.MembershipRoleOwner, models.MembershipRoleAdmin, models.MembershipRoleOperator, models.MembershipRoleViewer, models.MembershipRoleMember} {
			for _, restricted := range []bool{false, true} {
				if restricted && role.CanManageMembers() {
					continue
				}
				for _, token := range []bool{false, true} {
					t.Run(key+"/"+string(role)+"/"+map[bool]string{false: "plain", true: "restricted"}[restricted]+"/"+map[bool]string{false: "session", true: "token"}[token], func(t *testing.T) {
						var grants *models.ResourceAccessScope
						if restricted {
							grants = &models.ResourceAccessScope{}
						}
						m := models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: role, Status: models.MembershipStatusActive, AccessScope: grants}
						resolver := stubMembershipResolver{find: func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
							return m, true, nil
						}}
						auth := &tokenAuthenticatorStub{token: models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Scopes: []string{"inbox:self"}}}
						r := gin.New()
						if token {
							r.Use(BetaAuthMiddleware(auth))
						} else {
							r.Use(func(c *gin.Context) { c.Set("userID", u.Hex()) })
						}
						called := false
						r.Handle(method, path, WorkspaceAuthorizationMiddleware(resolver), WorkspaceRoleMiddleware(), ResourceScopeMiddleware(nil), APITokenAuthorizationMiddleware(), SessionIdentityOnly(), func(c *gin.Context) { called = true; c.Status(204) })
						request := httptest.NewRequest(method, fillRoleTestPath(path), strings.NewReader("{}"))
						request.URL.Path = strings.Replace(request.URL.Path, "/workspaces/"+strings.Split(request.URL.Path, "/workspaces/")[1][:24], "/workspaces/"+w.Hex(), 1)
						if token {
							request.Header.Set("Authorization", "Bearer ko_api_fixture")
						}
						response := httptest.NewRecorder()
						r.ServeHTTP(response, request)
						want := 204
						if token || restricted && strings.Contains(path, "/legacy") {
							want = 403
						}
						require.Equal(t, want, response.Code, response.Body.String())
						require.Equal(t, want == 204, called)
						require.Zero(t, auth.used)
						require.Empty(t, APITokenRouteScope(path, method), "personal inbox authority is never delegatable")
					})
				}
			}
		}
	}
}
