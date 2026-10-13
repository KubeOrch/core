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
	"strings"
	"testing"
)

func integrationHandlerRouter(t *testing.T, role models.MembershipRole, token bool) (*gin.Engine, primitive.ObjectID, *auditRecorderStub) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w, actor := primitive.NewObjectID(), primitive.NewObjectID()
	cipher, err := services.NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
	require.NoError(t, err)
	service := services.NewIntegrationConnectionService(repositories.NewIntegrationConnectionMemoryStore(), cipher, services.FakeIntegrationAdapter{ProviderName: "fixture"})
	handler := NewIntegrationConnectionHandler(service)
	audit := &auditRecorderStub{}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("userID", actor.Hex())
		if token {
			c.Set("apiTokenId", primitive.NewObjectID().Hex())
		}
	})
	g := r.Group("/v1/api/workspaces/:workspaceId")
	g.Use(middleware.WorkspaceAuthorizationMiddleware(stubWorkspaceMembershipResolver{find: func(_ context.Context, workspace, user primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: workspace, UserID: user, Role: role, Status: models.MembershipStatusActive}, true, nil
	}}), middleware.WorkspaceRoleMiddleware())
	g.GET("/integrations", handler.List)
	g.GET("/integrations/:integrationId", handler.Get)
	g.POST("/integrations", middleware.SessionIdentityOnly(), AuditedMutation(audit, "integration.created", handler.Create))
	g.PATCH("/integrations/:integrationId", middleware.SessionIdentityOnly(), AuditedMutation(audit, "integration.updated", handler.Update))
	g.POST("/integrations/:integrationId/test", middleware.SessionIdentityOnly(), AuditedMutation(audit, "integration.tested", handler.Test))
	g.DELETE("/integrations/:integrationId", middleware.SessionIdentityOnly(), AuditedMutation(audit, "integration.revoked", handler.Revoke))
	return r, w, audit
}
func integrationHTTP(r *gin.Engine, method, path, body, key, revision string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "lifecycle-"+key)
	req.Header.Set("If-Match", revision)
	response := httptest.NewRecorder()
	r.ServeHTTP(response, req)
	return response
}
func TestIntegrationConnectionHTTPJourneyAuditAndConfidentiality(t *testing.T) {
	r, w, audit := integrationHandlerRouter(t, models.MembershipRoleOwner, false)
	root := "/v1/api/workspaces/" + w.Hex() + "/integrations"
	created := integrationHTTP(r, "POST", root, `{"name":"Costs","provider":"fixture","credentials":{"token":"do-not-return-this-secret"}}`, "create", "")
	require.Equal(t, 201, created.Code, created.Body.String())
	require.NotContains(t, created.Body.String(), "do-not-return-this-secret")
	require.Equal(t, "no-store", created.Header().Get("Cache-Control"))
	var connection models.IntegrationConnectionResponse
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &connection))
	path := root + "/" + connection.ID
	missingRevision := integrationHTTP(r, "PATCH", path, `{"name":"new"}`, "update", "")
	require.Equal(t, 400, missingRevision.Code)
	updated := integrationHTTP(r, "PATCH", path, `{"name":"new","credentials":{"token":"rotated-private-secret"}}`, "update", "1")
	require.Equal(t, 200, updated.Code, updated.Body.String())
	require.NotContains(t, updated.Body.String(), "rotated-private-secret")
	replay := integrationHTTP(r, "PATCH", path, `{"name":"new","credentials":{"token":"rotated-private-secret"}}`, "update", "1")
	require.Equal(t, 200, replay.Code)
	stale := integrationHTTP(r, "PATCH", path, `{"name":"stale"}`, "stale", "1")
	require.Equal(t, 409, stale.Code)
	checked := integrationHTTP(r, "POST", path+"/test", "", "test", "2")
	require.Equal(t, 200, checked.Code, checked.Body.String())
	removed := integrationHTTP(r, "DELETE", path, "", "remove", "3")
	require.Equal(t, 200, removed.Code, removed.Body.String())
	require.Contains(t, removed.Body.String(), "revokedAt")
	listed := integrationHTTP(r, "GET", root, "", "", "")
	require.Equal(t, 200, listed.Code)
	require.JSONEq(t, `{"items":[]}`, listed.Body.String())
	foreign := integrationHTTP(r, "GET", "/v1/api/workspaces/"+primitive.NewObjectID().Hex()+"/integrations/"+connection.ID, "", "", "")
	require.Equal(t, 404, foreign.Code)
	for _, action := range []string{"integration.created", "integration.updated", "integration.tested", "integration.revoked"} {
		found := false
		for _, event := range audit.events {
			if event.Action == action && event.Outcome == "succeeded" {
				found = true
				require.Equal(t, w, event.WorkspaceID)
			}
		}
		require.True(t, found, action)
		require.True(t, models.ValidAuditAction(action))
	}
	raw, _ := json.Marshal(audit.events)
	require.NotContains(t, string(raw), "private-secret")
	require.NotContains(t, string(raw), "do-not-return")
}
func TestIntegrationConnectionMutationsRequireOwnerAdminSession(t *testing.T) {
	for _, role := range []models.MembershipRole{models.MembershipRoleOwner, models.MembershipRoleAdmin, models.MembershipRoleOperator, models.MembershipRoleMember, models.MembershipRoleViewer} {
		for _, token := range []bool{false, true} {
			r, w, audit := integrationHandlerRouter(t, role, token)
			response := integrationHTTP(r, "POST", "/v1/api/workspaces/"+w.Hex()+"/integrations", `{"provider":"fixture","name":"Costs"}`, "create", "")
			allowed := !token && (role == models.MembershipRoleOwner || role == models.MembershipRoleAdmin)
			if allowed {
				require.Equal(t, 201, response.Code)
			} else {
				require.Equal(t, 403, response.Code)
				require.Empty(t, audit.events)
			}
		}
	}
}
func TestIntegrationConnectionAuditFailureCannotSucceed(t *testing.T) {
	r, w, audit := integrationHandlerRouter(t, models.MembershipRoleOwner, false)
	root := "/v1/api/workspaces/" + w.Hex() + "/integrations"
	audit.failAt = 1
	response := integrationHTTP(r, "POST", root, `{"provider":"fixture","name":"Costs"}`, "create", "")
	require.Equal(t, 503, response.Code)
	require.NotContains(t, response.Body.String(), "secret database")
	listed := integrationHTTP(r, "GET", root, "", "", "")
	require.JSONEq(t, `{"items":[]}`, listed.Body.String())
}
