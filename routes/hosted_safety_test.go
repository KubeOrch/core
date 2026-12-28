package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func routeFixtureDatabase(t *testing.T) {
	t.Helper()
	// Router constructors need a Database handle, but these tests deliberately
	// do not connect. Any escaped handler/database call must fail the test.
	client, err := mongo.Connect(context.Background(), options.Client().ApplyURI("mongodb://127.0.0.1:1").SetServerSelectionTimeout(10*time.Millisecond))
	require.NoError(t, err)
	previous := database.Database
	database.Database = client.Database("hosted_route_fixture")
	t.Cleanup(func() { database.Database = previous; _ = client.Disconnect(context.Background()) })
}

func TestHostedBlocksCompleteLegacyRouteInventoryBeforeAuthOrUpgrade(t *testing.T) {
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "hosted")
	routeFixtureDatabase(t)
	gin.SetMode(gin.TestMode)
	r := SetupRouter()
	viper.Set("JWT_SECRET", "hosted-route-test-secret")
	t.Cleanup(func() { viper.Set("JWT_SECRET", nil) })
	user := &models.User{ID: primitive.NewObjectID(), Role: models.RoleAdmin}
	token, err := services.GenerateJWTToken(user.ID, "hosted-test@example.test", user.Role)
	require.NoError(t, err)
	// This independent inventory covers all families inspected for legacy data,
	// cluster credential access, build processes, mutations and stream/WS paths.
	families := []string{"workflows", "clusters", "resources", "builds", "import", "dashboard", "search", "registries", "admin/registries", "alerts", "notifications", "user-notifications", "metrics"}
	counts := map[string]int{}
	parameter := regexp.MustCompile(`:[^/]+`)
	for _, route := range r.Routes() {
		family := ""
		for _, candidate := range families {
			prefix := "/v1/api/" + candidate
			if route.Path == prefix || strings.HasPrefix(route.Path, prefix+"/") {
				family = candidate
				break
			}
		}
		if family == "" {
			continue
		}
		counts[family]++
		path := parameter.ReplaceAllString(route.Path, "507f1f77bcf86cd799439011")
		for _, auth := range []string{"", "Bearer " + token, "Bearer ko_api_invalid"} {
			t.Run(route.Method+" "+route.Path+" "+auth[:min(len(auth), 6)], func(t *testing.T) {
				w := httptest.NewRecorder()
				req := httptest.NewRequest(route.Method, path+"?ticket=do-not-consume&token=do-not-log", nil)
				req.Header.Set("Authorization", auth)
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
				r.ServeHTTP(w, req)
				require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
				require.Contains(t, w.Body.String(), "hosted_surface_unavailable")
				require.NotContains(t, w.Body.String(), "do-not-")
			})
		}
	}
	for _, family := range families {
		require.Positive(t, counts[family], "missing route coverage for %s", family)
	}
	for _, path := range []string{"/v1/api/profile", "/v1/api/runtime-capabilities", "/v1/api/workspaces", "/v1/api/workspaces/507f1f77bcf86cd799439011/integrations"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusUnauthorized, w.Code, path)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/api/runtime-capabilities", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"deploymentMode":"hosted"`)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}

func TestCommunityPreservesLegacyAuthAndCapabilities(t *testing.T) {
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "community")
	routeFixtureDatabase(t)
	r := SetupRouter()
	for _, path := range []string{"/v1/api/builds/start", "/v1/api/workflows/507f1f77bcf86cd799439011/run", "/v1/api/resources/507f1f77bcf86cd799439011/exec/terminal"} {
		method := http.MethodPost
		if strings.HasSuffix(path, "terminal") {
			method = http.MethodGet
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		require.Equal(t, http.StatusUnauthorized, w.Code)
		require.NotContains(t, w.Body.String(), "hosted_surface_unavailable")
	}
}

func TestRouterRejectsInvalidModeWithoutMain(t *testing.T) {
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "hostedd")
	require.Panics(t, func() { SetupRouter() })
}
