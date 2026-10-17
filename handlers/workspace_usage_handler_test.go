package handlers

import (
	"context"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"testing"
)

func TestWorkspaceUsageHandlerOwnerAdminSessionOnlyAndSafeQuotaErrors(t *testing.T) {
	w, u, m := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	role := models.MembershipRoleViewer
	var scope *models.ResourceAccessScope
	token := false
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("userID", u.Hex())
		if token {
			c.Set("apiTokenIdentity", models.APIToken{ID: primitive.NewObjectID()})
		}
	})
	g := r.Group("/v1/api/workspaces/:workspaceId", middleware.WorkspaceAuthorizationMiddleware(stubWorkspaceMembershipResolver{find: func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: m, WorkspaceID: w, UserID: u, Role: role, Status: models.MembershipStatusActive, AccessScope: scope}, true, nil
	}}))
	h := &WorkspaceUsageHandler{Service: services.NewWorkspaceUsageService(nil)}
	g.GET("/usage", h.Get)
	request := func(path string) *httptest.ResponseRecorder {
		out := httptest.NewRecorder()
		r.ServeHTTP(out, httptest.NewRequest("GET", path, nil))
		return out
	}
	path := "/v1/api/workspaces/" + w.Hex() + "/usage"
	require.Equal(t, 403, request(path).Code)
	role = models.MembershipRoleOwner
	require.Equal(t, 503, request(path).Code)
	token = true
	require.Equal(t, 403, request(path).Code)
	token = false
	scope = &models.ResourceAccessScope{}
	require.Equal(t, 403, request(path).Code)
	scope = nil
	require.Equal(t, 400, request(path+"?namespace=PRIVATE_HIDDEN").Code)
	r.GET("/quota", func(c *gin.Context) {
		quotaProblem(c, &models.WorkspaceQuotaExceeded{Family: "applications", Limit: 2})
	})
	out := request("/quota")
	require.Equal(t, 409, out.Code)
	require.Contains(t, out.Body.String(), "workspace_quota_exceeded")
	require.NotContains(t, out.Body.String(), "committed")
	policy, ok := middleware.WorkspaceOperationScope("GET", "/v1/api/workspaces/:workspaceId/usage")
	require.True(t, ok)
	require.Equal(t, "usage:read", policy)
	require.Empty(t, middleware.APITokenRouteScope("/v1/api/workspaces/:workspaceId/usage", "GET"))
}
