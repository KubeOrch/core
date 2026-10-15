package kubernetes

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func TestLegacyDirectHelpersFailBeforeFilesProvidersOrNetwork(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "must-not-execute")
	input := filepath.Join(t.TempDir(), "config")
	content := []byte("apiVersion: v1\nkind: Config\nusers:\n- name: injected\n  user:\n    exec:\n      command: unsupported-provider\n      args: [" + marker + "]\n")
	require.NoError(t, os.WriteFile(input, content, 0600))
	t.Setenv("KUBECONFIG", input)
	for _, kind := range []models.ClusterAuthType{models.ClusterAuthKubeConfig, models.ClusterAuthServiceAccount, models.ClusterAuthToken, models.ClusterAuthCertificate, models.ClusterAuthOIDC} {
		auth := NewAuthConfig(kind)
		auth.KubeConfigContent = string(content)
		auth.KubeConfigPath = input
		auth.ServerURL = "https://127.0.0.1:1"
		auth.BearerToken = "private-token-must-not-log"
		_, err := auth.BuildRESTConfig()
		require.ErrorIs(t, err, models.ErrLegacyDirectUnavailable)
		require.ErrorIs(t, ValidateAuthConfig(t.Context(), auth), models.ErrLegacyDirectUnavailable)
		_, err = CreateClientFromAuth(auth)
		require.ErrorIs(t, err, models.ErrLegacyDirectUnavailable)
	}
	loader := NewKubeConfigLoader().WithKubeConfigPath(input).WithContext("injected").WithNamespace("apps")
	_, err := loader.Load()
	require.ErrorIs(t, err, models.ErrLegacyDirectUnavailable)
	_, err = loader.LoadRawConfig()
	require.ErrorIs(t, err, models.ErrLegacyDirectUnavailable)
	_, err = GetConfigForContext(input, "injected")
	require.ErrorIs(t, err, models.ErrLegacyDirectUnavailable)
	_, err = ListAvailableClusters(input)
	require.ErrorIs(t, err, models.ErrLegacyDirectUnavailable)
	// Nil inputs prove no configuration access occurs before the guard.
	_, err = CreateClientFromConfig(nil)
	require.ErrorIs(t, err, models.ErrLegacyDirectUnavailable)
	require.ErrorIs(t, ValidateClusterConnection(context.Background(), nil), models.ErrLegacyDirectUnavailable)
	require.ErrorIs(t, ValidateClusterConnectionWithRetry(context.Background(), &rest.Config{Host: "https://127.0.0.1:1"}), models.ErrLegacyDirectUnavailable)
	require.False(t, IsInCluster())
	_, err = os.Stat(marker)
	require.True(t, os.IsNotExist(err))
	current, err := os.ReadFile(input)
	require.NoError(t, err)
	require.Equal(t, content, current)
}
