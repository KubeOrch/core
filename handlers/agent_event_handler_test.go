package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestAgentEvidenceHandlerQueriesAndScopedRouteCatalogue(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w, e, u, m, reg := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	scope := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"apps"}}}}
	h := NewAgentEventHandler(services.NewAgentEventService(nil, nil))
	var token *models.APIToken
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("userID", u.Hex())
		if token != nil {
			c.Set("apiTokenId", token.ID.Hex())
			c.Set("apiTokenIdentity", *token)
			c.Set("apiTokenAuthenticator", inventoryTokenAuthenticator{})
		}
	})
	group := r.Group("/v1/api/workspaces/:workspaceId", middleware.WorkspaceAuthorizationMiddleware(stubWorkspaceMembershipResolver{find: func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: m, WorkspaceID: w, UserID: u, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive, AccessScope: scope}, true, nil
	}}), middleware.WorkspaceRoleMiddleware(), middleware.ResourceScopeMiddleware(nil), middleware.APITokenAuthorizationMiddleware())
	group.GET("/agent-registrations/:registrationId/events", h.Events)
	group.GET("/agent-registrations/:registrationId/logs", h.Logs)
	base := "/v1/api/workspaces/" + w.Hex() + "/agent-registrations/" + reg.Hex() + "/events?environmentId=" + e.Hex() + "&namespace=apps&resourceId=" + strings.Repeat("a", 64)
	request := func(path string) *httptest.ResponseRecorder {
		out := httptest.NewRecorder()
		r.ServeHTTP(out, httptest.NewRequest("GET", path, nil))
		return out
	}
	out := request(base)
	require.Equal(t, 503, out.Code, out.Body.String())
	require.Equal(t, "no-store", out.Header().Get("Cache-Control"))
	for _, suffix := range []string{"&unknown=PRIVATE_TOKEN", "&namespace=other", "&limit=0", "&limit=51", "&limit=bad", "&start=bad"} {
		out = request(base + suffix)
		require.Equal(t, 400, out.Code, out.Body.String())
		require.NotContains(t, out.Body.String(), "PRIVATE_TOKEN")
	}
	token = &models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Scopes: []string{"agents:read"}, EnvironmentIDs: []string{e.Hex()}, Namespaces: []string{"apps"}}
	require.Equal(t, 403, request(base).Code)
	token.Scopes = []string{"agents:events:read"}
	require.Equal(t, 503, request(base).Code)
	for _, family := range []string{"events", "logs"} {
		path := "/v1/api/workspaces/:workspaceId/agent-registrations/:registrationId/" + family
		scope, ok := middleware.WorkspaceOperationScope("GET", path)
		require.True(t, ok)
		require.Equal(t, "agents:"+family+":read", scope)
		require.Equal(t, scope, middleware.APITokenRouteScope(path, "GET"))
	}
}
func TestAgentEvidenceHandlerRequiresVerifiedCertificateAndBoundedBody(t *testing.T) {
	h := NewAgentEventHandler(services.NewAgentEventService(nil, nil))
	r := gin.New()
	r.POST("/api/agent-sessions/:sessionId/event-stream/v1", h.IngestEvents)
	path := "/api/agent-sessions/" + primitive.NewObjectID().Hex() + "/event-stream/v1"
	out := httptest.NewRecorder()
	r.ServeHTTP(out, httptest.NewRequest("POST", path, strings.NewReader("{}")))
	require.Equal(t, 401, out.Code)
	h.Verify = func(*http.Request) (primitive.ObjectID, error) { return primitive.NewObjectID(), nil }
	req := httptest.NewRequest("POST", path, strings.NewReader(strings.Repeat("x", models.AgentEvidenceMaxBytes+1)))
	req.Header.Set("Authorization", "Bearer bounded-fixture")
	out = httptest.NewRecorder()
	r.ServeHTTP(out, req)
	require.Equal(t, 413, out.Code)
}

func TestAgentEvidenceAuditedBufferSuppressesPageAfterAuthorityFailure(t *testing.T) {
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("userID", primitive.NewObjectID().Hex()) })
	audit := &auditRecorderStub{}
	r.GET("/read", AuditedAgentEvidenceRead(audit, "agent_event.read", func(c *gin.Context) {
		c.Set(evidenceBeforeResponseKey, func() error { return models.ErrAgentEvidenceUnavailable })
		c.JSON(200, gin.H{"privateEvidence": "MUST_NOT_BE_RELEASED"})
	}))
	out := httptest.NewRecorder()
	r.ServeHTTP(out, httptest.NewRequest("GET", "/read", nil))
	require.Equal(t, 503, out.Code)
	require.NotContains(t, out.Body.String(), "MUST_NOT_BE_RELEASED")
}
