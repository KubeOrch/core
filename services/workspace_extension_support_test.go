package services

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Enabling an extension makes its nodes available for authoring. It must not
// change the support status or imply that the integration is healthy.
func TestExtensionResponseSeparatesEnablementFromSupport(t *testing.T) {
	plugin, ok := extensionPlugin("kubevirt")
	require.True(t, ok)

	disabled := extensionDTO(plugin, models.WorkspaceExtension{})
	enabled := extensionDTO(plugin, models.WorkspaceExtension{
		ID:        primitive.NewObjectID(),
		Status:    models.PluginStatusEnabled,
		Revision:  1,
		EnabledAt: time.Now().UTC(),
	})
	require.False(t, disabled.Enabled)
	require.True(t, enabled.Enabled)
	require.Equal(t, models.PluginSupportExperimental, enabled.Support.Status)
	require.Equal(t, disabled.Support, enabled.Support)
	require.False(t, enabled.Support.IsCompatible())

	raw, err := json.Marshal(enabled)
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))
	require.Equal(t, true, body["enabled"])
	support, ok := body["support"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "experimental", support["status"])
	for _, key := range []string{"installed", "healthy", "health"} {
		require.NotContains(t, body, key)
		require.NotContains(t, support, key)
	}
}

func TestExtensionResponseCarriesSupportForEveryBuiltIn(t *testing.T) {
	for _, plugin := range models.BuiltInPlugins {
		dto := extensionDTO(plugin, models.WorkspaceExtension{})
		require.Equal(t, plugin.Support, dto.Support, plugin.ID)
		require.NoError(t, dto.Support.Validate(), plugin.ID)
	}
}
