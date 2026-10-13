package config

import (
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestEncryptionKeyUsesDocumentedPrefixedConfiguration(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	viper.SetEnvPrefix("KUBEORCH")
	viper.AutomaticEnv()
	t.Setenv("ENCRYPTION_KEY", "unprefixed-must-not-override")
	t.Setenv("KUBEORCH_ENCRYPTION_KEY", "configured-private-key")
	require.Equal(t, "configured-private-key", GetEncryptionKey())
	t.Setenv("KUBEORCH_ENCRYPTION_KEY", "")
	require.Empty(t, GetEncryptionKey(), "unconfigured encryption must remain unavailable")
}
