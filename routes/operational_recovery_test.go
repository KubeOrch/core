package routes

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

func TestOperationalRecoveryProductionRouterWithholdsPanicAndRequestText(t *testing.T) {
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "community")
	routeFixtureDatabase(t)
	var output bytes.Buffer
	logger := logrus.StandardLogger()
	previous := logger.Out
	logger.SetOutput(&output)
	t.Cleanup(func() { logger.SetOutput(previous) })
	router := SetupRouter()
	router.GET("/test-operational-panic", func(c *gin.Context) { panic("PRIVATE_USAGE_PANIC") })
	request := httptest.NewRequest(http.MethodGet, "/test-operational-panic?password=PRIVATE_USAGE_QUERY", nil)
	request.Header.Set("Authorization", "Bearer PRIVATE_USAGE_AUTH")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusInternalServerError, response.Code)
	require.NotContains(t, output.String(), "PRIVATE_USAGE")
	require.Contains(t, output.String(), "http_panic")
	require.Empty(t, response.Body.String())
}
