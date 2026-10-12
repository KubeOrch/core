package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type stubOpenCostApplication struct {
	query func(context.Context, primitive.ObjectID, primitive.ObjectID, services.OpenCostQuery) (models.OpenCostCostResponse, error)
}

func (s stubOpenCostApplication) Query(ctx context.Context, w, id primitive.ObjectID, q services.OpenCostQuery) (models.OpenCostCostResponse, error) {
	return s.query(ctx, w, id, q)
}
func (s stubOpenCostApplication) Detect(context.Context, primitive.ObjectID, primitive.ObjectID) (models.OpenCostDiscoveryResponse, error) {
	return models.OpenCostDiscoveryResponse{Provider: "opencost", Status: models.IntegrationHealthy, Capabilities: []string{"cost.allocation"}}, nil
}

func openCostTestRouter(application OpenCostApplication) (*gin.Engine, primitive.ObjectID) {
	gin.SetMode(gin.TestMode)
	workspaceID, actorID := primitive.NewObjectID(), primitive.NewObjectID()
	resolver := stubWorkspaceMembershipResolver{find: func(_ context.Context, w, u primitive.ObjectID) (models.Membership, bool, error) {
		if w != workspaceID || u != actorID {
			return models.Membership{}, false, nil
		}
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive}, true, nil
	}}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", actorID.Hex()); c.Next() })
	scoped := router.Group("/v1/api/workspaces/:workspaceId")
	scoped.Use(middleware.WorkspaceAuthorizationMiddleware(resolver), middleware.WorkspaceRoleMiddleware())
	handler := NewOpenCostHandler(application)
	handler.now = func() time.Time { return time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC) }
	scoped.GET("/integrations/:integrationId/costs", handler.Costs)
	scoped.GET("/integrations/:integrationId/opencost", handler.Detect)
	return router, workspaceID
}

func TestOpenCostHandlerDefaultsBoundedWindowAndViewerRead(t *testing.T) {
	integrationID := primitive.NewObjectID()
	called := false
	var workspaceID primitive.ObjectID
	app := stubOpenCostApplication{query: func(_ context.Context, w, id primitive.ObjectID, q services.OpenCostQuery) (models.OpenCostCostResponse, error) {
		called = true
		assert.Equal(t, workspaceID, w)
		assert.Equal(t, integrationID, id)
		assert.Equal(t, 24*time.Hour, q.End.Sub(q.Start))
		assert.Equal(t, 500, q.Limit)
		assert.True(t, q.IncludeSevenDay)
		return models.OpenCostCostResponse{Status: models.CostAvailable}, nil
	}}
	router, workspaceID := openCostTestRouter(app)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/api/workspaces/"+workspaceID.Hex()+"/integrations/"+integrationID.Hex()+"/costs", nil))
	require.Equal(t, http.StatusOK, response.Code)
	assert.True(t, called)
	assert.Equal(t, "costs:read", middleware.APITokenRouteScope("/v1/api/workspaces/:workspaceId/integrations/:integrationId/costs", http.MethodGet))
}

func TestOpenCostHandlerRejectsAmbiguousQueryBeforeProvider(t *testing.T) {
	app := stubOpenCostApplication{query: func(context.Context, primitive.ObjectID, primitive.ObjectID, services.OpenCostQuery) (models.OpenCostCostResponse, error) {
		t.Fatal("provider must not be called")
		return models.OpenCostCostResponse{}, nil
	}}
	router, workspaceID := openCostTestRouter(app)
	base := "/v1/api/workspaces/" + workspaceID.Hex() + "/integrations/" + primitive.NewObjectID().Hex() + "/costs"
	for _, query := range []string{"?start=not-a-time", "?limit=0", "?limit=1001", "?sevenDay=maybe", "?limit=10&limit=20", "?unknown=value"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, base+query, nil))
		assert.Equal(t, http.StatusBadRequest, response.Code)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/api/workspaces/"+primitive.NewObjectID().Hex()+"/integrations/"+primitive.NewObjectID().Hex()+"/costs", nil))
	assert.Equal(t, http.StatusNotFound, response.Code)
}

func TestOpenCostHandlerStableErrorsNeverExposeProviderSecrets(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{services.ErrOpenCostUnauthorized, 502, "opencost_unauthorized"},
		{services.ErrOpenCostDisconnected, 503, "opencost_disconnected"},
		{services.ErrOpenCostUnsupported, 502, "opencost_unsupported"},
		{services.ErrOpenCostUnavailable, 502, "opencost_data_unavailable"},
		{services.ErrOpenCostCredentialStore, 503, "integration_credentials_unavailable"},
		{services.ErrIntegrationNotFound, 404, "not_found"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			app := stubOpenCostApplication{query: func(context.Context, primitive.ObjectID, primitive.ObjectID, services.OpenCostQuery) (models.OpenCostCostResponse, error) {
				return models.OpenCostCostResponse{}, errors.Join(tc.err, errors.New("SECRET credential/body"))
			}}
			router, workspaceID := openCostTestRouter(app)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/api/workspaces/"+workspaceID.Hex()+"/integrations/"+primitive.NewObjectID().Hex()+"/costs", nil))
			assert.Equal(t, tc.status, response.Code)
			assert.Equal(t, tc.code, problemCode(t, response))
			assert.NotContains(t, response.Body.String(), "SECRET")
		})
	}
}
