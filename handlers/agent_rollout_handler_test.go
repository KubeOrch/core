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
	"strings"
	"testing"
)

func TestRolloutHandlerExplicitQueryAndScopeCatalogue(t *testing.T) {
	w, e, u, m, reg := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	h := &AgentRolloutHandler{Service: services.NewAgentEventService(nil, nil)}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("userID", u.Hex()) })
	g := r.Group("/v1/api/workspaces/:workspaceId", middleware.WorkspaceAuthorizationMiddleware(stubWorkspaceMembershipResolver{find: func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: m, WorkspaceID: w, UserID: u, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive}, true, nil
	}}), middleware.WorkspaceRoleMiddleware(), middleware.ResourceScopeMiddleware(nil))
	g.GET("/agent-registrations/:registrationId/rollouts/deployments/:resourceId", h.Get)
	base := "/v1/api/workspaces/" + w.Hex() + "/agent-registrations/" + reg.Hex() + "/rollouts/deployments/" + strings.Repeat("a", 64) + "?environmentId=" + e.Hex() + "&namespace=apps&resourceUid=uid"
	req := func(path string) *httptest.ResponseRecorder {
		out := httptest.NewRecorder()
		r.ServeHTTP(out, httptest.NewRequest("GET", path, nil))
		return out
	}
	require.Equal(t, 503, req(base).Code)
	for _, suffix := range []string{"&cursor=x", "&namespace=other", "&resourceUid=duplicate", "&limit=1"} {
		out := req(base + suffix)
		require.Equal(t, 400, out.Code, out.Body.String())
	}
	path := "/v1/api/workspaces/:workspaceId/agent-registrations/:registrationId/rollouts/deployments/:resourceId"
	scope, ok := middleware.WorkspaceOperationScope("GET", path)
	require.True(t, ok)
	require.Equal(t, "agents:rollouts:read", scope)
	require.Equal(t, scope, middleware.APITokenRouteScope(path, "GET"))
	for _, role := range []models.MembershipRole{models.MembershipRoleOwner, models.MembershipRoleAdmin, models.MembershipRoleOperator, models.MembershipRoleMember, models.MembershipRoleViewer} {
		require.True(t, role.AllowsScope(scope))
	}
}
