package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func roleTestRouter(role *models.MembershipRole, method, path string, called *int) *gin.Engine {
	r := gin.New()
	actor := primitive.NewObjectID()
	r.Use(func(c *gin.Context) { c.Set("userID", actor.Hex()) })
	resolver := stubMembershipResolver{find: func(_ context.Context, w, u primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: *role, Status: models.MembershipStatusActive}, true, nil
	}}
	r.Handle(method, path, WorkspaceAuthorizationMiddleware(resolver), WorkspaceRoleMiddleware(), func(c *gin.Context) { *called++; c.Status(204) })
	return r
}
func TestRoleMiddlewareViewerCannotMutateAnyScopedDomain(t *testing.T) {
	role := models.MembershipRoleViewer
	for key, scope := range workspaceOperationScopes {
		if scope == "registries:legacy" || scope == "notifications:legacy" || scope == "workflows:legacy" || scope == "direct-clusters:legacy" || scope == "inbox:self" || scope == "tokens:manage-self" || scope == "audit:read" || scope[len(scope)-5:] == ":read" {
			continue
		}
		method, path := splitRoleTestKey(key)
		calls := 0
		r := roleTestRouter(&role, method, path, &calls)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, fillRoleTestPath(path), nil))
		require.Equal(t, 403, w.Code, key)
		require.Zero(t, calls, key)
	}
}

func TestRoleMiddlewareViewerCanReviewAndArchiveOwnLegacyCredentials(t *testing.T) {
	role := models.MembershipRoleViewer
	for _, family := range []string{"registry-credentials", "notification-destinations"} {
		for _, operation := range []struct{ method, suffix string }{
			{"GET", "/legacy"}, {"POST", "/legacy/:id/archive"},
		} {
			calls := 0
			path := "/v1/api/workspaces/:workspaceId/" + family + operation.suffix
			router := roleTestRouter(&role, operation.method, path, &calls)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(operation.method, fillRoleTestPath(path), nil))
			require.Equal(t, 204, response.Code)
			require.Equal(t, 1, calls)
		}
	}
}
func TestRoleMiddlewareOperatorAndCompatibilityMember(t *testing.T) {
	for _, tt := range []struct {
		role         models.MembershipRole
		method, path string
		want         int
	}{{models.MembershipRoleOperator, "POST", "/v1/api/workspaces/:workspaceId/applications", 204}, {models.MembershipRoleOperator, "POST", "/v1/api/workspaces/:workspaceId/artifacts", 204}, {models.MembershipRoleOperator, "POST", "/v1/api/workspaces/:workspaceId/applications/:applicationId/releases", 204}, {models.MembershipRoleOperator, "POST", "/v1/api/workspaces/:workspaceId/plans", 204}, {models.MembershipRoleOperator, "POST", "/v1/api/workspaces/:workspaceId/plans/:planId/approval-requests", 204}, {models.MembershipRoleOperator, "POST", "/v1/api/workspaces/:workspaceId/plans/:planId/decisions", 403}, {models.MembershipRoleOperator, "POST", "/v1/api/workspaces/:workspaceId/environments", 403}, {models.MembershipRoleOperator, "PATCH", "/v1/api/workspaces/:workspaceId", 403}, {models.MembershipRoleOperator, "POST", "/v1/api/workspaces/:workspaceId/members", 403}, {models.MembershipRoleViewer, "GET", "/v1/api/workspaces/:workspaceId/applications", 204}, {models.MembershipRoleMember, "POST", "/v1/api/workspaces/:workspaceId/environments", 204}, {models.MembershipRoleMember, "POST", "/v1/api/workspaces/:workspaceId/plans", 204}, {models.MembershipRoleAdmin, "POST", "/v1/api/workspaces/:workspaceId/environments", 204}, {models.MembershipRoleOwner, "POST", "/v1/api/workspaces/:workspaceId/plans/:planId/decisions", 204}} {
		calls := 0
		role := tt.role
		r := roleTestRouter(&role, tt.method, tt.path, &calls)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tt.method, fillRoleTestPath(tt.path), nil))
		require.Equal(t, tt.want, w.Code, string(role)+tt.path)
		require.Equal(t, tt.want == 204, calls == 1)
	}
}
func TestRoleMiddlewareRechecksEveryRequestAndFailsClosed(t *testing.T) {
	role := models.MembershipRoleOperator
	calls := 0
	path := "/v1/api/workspaces/:workspaceId/applications"
	r := roleTestRouter(&role, "POST", path, &calls)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", fillRoleTestPath(path), nil))
	require.Equal(t, 204, w.Code)
	role = models.MembershipRoleViewer
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", fillRoleTestPath(path), nil))
	require.Equal(t, 403, w.Code)
	require.Equal(t, 1, calls)
	role = models.MembershipRoleOwner
	unknown := "/v1/api/workspaces/:workspaceId/new-feature"
	r = roleTestRouter(&role, "POST", unknown, &calls)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", fillRoleTestPath(unknown), nil))
	require.Equal(t, 403, w.Code)
	require.Equal(t, 1, calls)
	r = gin.New()
	r.GET("/", WorkspaceRoleMiddleware(), func(c *gin.Context) { calls++; c.Status(204) })
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Equal(t, 1, calls)
}
func splitRoleTestKey(key string) (string, string) {
	for i, c := range key {
		if c == ' ' {
			return key[:i], key[i+1:]
		}
	}
	panic("bad route key")
}
func fillRoleTestPath(path string) string {
	result := ""
	for i := 0; i < len(path); {
		if path[i] == ':' {
			for i < len(path) && path[i] != '/' {
				i++
			}
			result += primitive.NewObjectID().Hex()
		} else {
			result += string(path[i])
			i++
		}
	}
	return result
}
