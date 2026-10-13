package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func configuredBuildDriverFixture(t *testing.T) {
	t.Helper()
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "community")
	binary, err := os.Executable()
	require.NoError(t, err)
	for key, value := range map[string]any{"BUILD_ENABLED": true, "BUILD_SOURCE_ALLOWED_ORIGINS": "https://source.example", "BUILD_DOCKER_HOST": "unix:///var/run/docker.sock", "BUILD_GIT_BINARY": binary, "BUILD_DOCKER_BINARY": binary} {
		old := viper.Get(key)
		viper.Set(key, value)
		t.Cleanup(func() { viper.Set(key, old) })
	}
}

func TestBuildCapabilityChecksConfigurationWithoutStartingDriver(t *testing.T) {
	configuredBuildDriverFixture(t)
	// The installed test binary is not a Git/Docker implementation. Success here
	// establishes that a capability check performs no child-process preflight.
	require.True(t, CommunityBuildDriverConfigured())
	viper.Set("BUILD_ENABLED", false)
	require.False(t, CommunityBuildDriverConfigured())
	viper.Set("BUILD_ENABLED", true)
	viper.Set("BUILD_DOCKER_BINARY", filepath.Join(t.TempDir(), "missing-docker.exe"))
	require.False(t, CommunityBuildDriverConfigured())
}

func TestBuildCapabilityRejectsUnsafeSourceOrRemoteDriverConfiguration(t *testing.T) {
	configuredBuildDriverFixture(t)
	for _, origin := range []string{"", "http://source.example", "https://user:secret@source.example", "https://source.example/path", "https://source.example?token=secret", "https://source.example#fragment", "https://source.example/", "https://source.example%25"} {
		viper.Set("BUILD_SOURCE_ALLOWED_ORIGINS", origin)
		require.False(t, CommunityBuildDriverConfigured(), origin)
	}
	viper.Set("BUILD_SOURCE_ALLOWED_ORIGINS", "https://source.example")
	for _, host := range []string{"tcp://127.0.0.1:2375", "unix://remote/socket", "unix:///tmp/../var/run/docker.sock", "unix:///var/run/docker.sock?key=secret", "npipe://remote/pipe/docker_engine", "npipe:////./pipe/"} {
		viper.Set("BUILD_DOCKER_HOST", host)
		require.False(t, CommunityBuildDriverConfigured(), host)
	}
	viper.Set("BUILD_DOCKER_HOST", "npipe:////./pipe/dockerDesktopLinuxEngine")
	require.True(t, CommunityBuildDriverConfigured())
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "hosted")
	require.False(t, CommunityBuildDriverConfigured())
}
