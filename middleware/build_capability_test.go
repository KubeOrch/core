package middleware

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/KubeOrch/core/utils/config"
	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestRuntimeBuildCapabilityRequiresConfigurationAndActualStartupPreflight(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "community")
	binary, err := os.Executable()
	require.NoError(t, err)
	for key, value := range map[string]any{"BUILD_ENABLED": true, "BUILD_SOURCE_ALLOWED_ORIGINS": "https://source.example", "BUILD_DOCKER_HOST": "unix:///var/run/docker.sock", "BUILD_GIT_BINARY": binary, "BUILD_DOCKER_BINARY": binary} {
		old := viper.Get(key)
		viper.Set(key, value)
		t.Cleanup(func() { viper.Set(key, old) })
	}
	read := func(mode config.DeploymentMode, startup bool) (bool, []string) {
		r := gin.New()
		r.GET("/capabilities", RuntimeCapabilitiesHandler(mode, func() bool { return startup }))
		recorder := httptest.NewRecorder()
		r.ServeHTTP(recorder, httptest.NewRequest("GET", "/capabilities", nil))
		require.Equal(t, 200, recorder.Code)
		require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
		var body struct {
			Available   bool     `json:"workspaceBuildsAvailable"`
			Unavailable []string `json:"unavailableLegacySurfaces"`
		}
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
		return body.Available, body.Unavailable
	}
	available, unavailable := read(config.DeploymentCommunity, true)
	require.True(t, available)
	require.Contains(t, unavailable, "user-notifications", "retired personal global contracts must not be advertised as available")
	require.NotContains(t, unavailable, "builds")
	available, unavailable = read(config.DeploymentCommunity, false)
	require.False(t, available)
	require.Contains(t, unavailable, "builds")
	viper.Set("BUILD_ENABLED", false)
	available, unavailable = read(config.DeploymentCommunity, true)
	require.False(t, available)
	require.Contains(t, unavailable, "builds")
	viper.Set("BUILD_ENABLED", true)
	viper.Set("BUILD_GIT_BINARY", filepath.Join(t.TempDir(), "missing-git.exe"))
	available, unavailable = read(config.DeploymentCommunity, true)
	require.False(t, available)
	require.Contains(t, unavailable, "builds")
	viper.Set("BUILD_GIT_BINARY", binary)
	available, unavailable = read(config.DeploymentHosted, true)
	require.False(t, available)
	require.Contains(t, unavailable, "builds")
	require.Contains(t, unavailable, "user-notifications")
}
