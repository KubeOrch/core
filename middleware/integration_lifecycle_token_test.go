package middleware

import (
	"context"
	"github.com/KubeOrch/core/models"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"testing"
)

func TestEnvironmentRestrictedTokensCannotReadUnattributedIntegrations(t *testing.T) {
	w, u := primitive.NewObjectID(), primitive.NewObjectID()
	for _, path := range []string{"/integrations", "/integrations/:integrationId", "/integrations/:integrationId/opencost", "/integrations/:integrationId/costs"} {
		scope := APITokenRouteScope("/v1/api/workspaces/:workspaceId"+path, "GET")
		token := &tokenAuthenticatorStub{token: models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Scopes: []string{scope}, EnvironmentIDs: []string{primitive.NewObjectID().Hex()}}}
		resolver := stubMembershipResolver{find: func(_ context.Context, workspace, user primitive.ObjectID) (models.Membership, bool, error) {
			return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: workspace, UserID: user, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}, true, nil
		}}
		r := gin.New()
		r.Use(BetaAuthMiddleware(token))
		g := r.Group("/v1/api/workspaces/:workspaceId")
		g.Use(WorkspaceAuthorizationMiddleware(resolver), APITokenAuthorizationMiddleware())
		g.GET(path, func(c *gin.Context) { t.Fatal("restricted token reached integration") })
		url := fillRoleTestPath("/v1/api/workspaces/" + w.Hex() + path)
		request := httptest.NewRequest("GET", url, nil)
		request.Header.Set("Authorization", "Bearer ko_fake")
		response := httptest.NewRecorder()
		r.ServeHTTP(response, request)
		require.Equal(t, 403, response.Code, path)
		require.Zero(t, token.used)
	}
}
