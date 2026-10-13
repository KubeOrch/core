package config

import (
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestDeploymentModeExactEnvironmentOverrideAndInvalidValues(t *testing.T) {
	viper.Set("DEPLOYMENT_MODE", "community")
	t.Cleanup(func() { viper.Set("DEPLOYMENT_MODE", nil) })
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "hosted")
	mode, err := GetDeploymentMode()
	require.NoError(t, err)
	require.Equal(t, DeploymentHosted, mode)
	require.ErrorIs(t, RequireCommunityExecution(), ErrHostedSurfaceUnavailable)
	for _, value := range []string{"", "production", "Hosted", "false", "hostedd"} {
		t.Setenv("KUBEORCH_DEPLOYMENT_MODE", value)
		_, err := GetDeploymentMode()
		require.Error(t, err)
		require.Error(t, RequireCommunityExecution())
	}
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "community")
	require.NoError(t, RequireCommunityExecution())
}
