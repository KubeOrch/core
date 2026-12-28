package models

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

func TestBuiltInPluginsHaveHonestDefaultSupport(t *testing.T) {
	require.NotEmpty(t, BuiltInPlugins)
	require.NoError(t, ValidateCatalogue(BuiltInPlugins))
	for _, plugin := range BuiltInPlugins {
		// No built-in entry has integration-contract evidence in this
		// repository, so none may claim to be compatible.
		require.Equal(t, PluginSupportExperimental, plugin.Support.Status, plugin.ID)
		require.NotEmpty(t, plugin.Support.Reason, plugin.ID)
		require.Empty(t, plugin.Support.Evidence, plugin.ID)
		require.False(t, plugin.Support.IsCompatible(), plugin.ID)
	}
}

func TestPluginSupportCompatibleRequiresEvidence(t *testing.T) {
	for _, support := range []PluginSupport{
		{Status: PluginSupportCompatible},
		{Status: PluginSupportCompatible, TestedVersion: "1.2.0"},
		{Status: PluginSupportCompatible, Evidence: "docs/evidence.md"},
	} {
		require.ErrorIs(t, support.Validate(), ErrPluginSupportEvidenceRequired, support)
		require.False(t, support.IsCompatible())
	}
	blank := PluginSupport{Status: PluginSupportCompatible, TestedVersion: "1.2.0", Evidence: " "}
	require.Error(t, blank.Validate())
	require.False(t, blank.IsCompatible())
	compatible := PluginSupport{Status: PluginSupportCompatible, TestedVersion: "1.2.0", Evidence: "KubeOrch/core#154"}
	require.NoError(t, compatible.Validate())
	require.True(t, compatible.IsCompatible())

	require.Panics(t, func() {
		withDefaultPluginSupport([]Plugin{{ID: "claims", Support: PluginSupport{Status: PluginSupportCompatible}}})
	})
}

func TestPluginSupportValidation(t *testing.T) {
	for _, status := range []PluginSupportStatus{PluginSupportExperimental, PluginSupportDeprecated, PluginSupportUnsupported} {
		require.NoError(t, PluginSupport{Status: status}.Validate(), status)
	}
	for _, status := range []PluginSupportStatus{"", "Compatible", "certified", "healthy"} {
		require.ErrorIs(t, PluginSupport{Status: status}.Validate(), ErrPluginSupportStatusUnknown, status)
	}
	for _, support := range []PluginSupport{
		{Status: PluginSupportExperimental, Reason: strings.Repeat("a", PluginSupportReasonMaxLength+1)},
		{Status: PluginSupportExperimental, Reason: "line\nbreak"},
		{Status: PluginSupportExperimental, Reason: " padded"},
		{Status: PluginSupportExperimental, TestedVersion: strings.Repeat("1", PluginSupportTestedVersionMaxLength+1)},
		{Status: PluginSupportExperimental, Evidence: "bad\x00ref"},
		{Status: PluginSupportExperimental, Evidence: string([]byte{0xff})},
	} {
		require.ErrorIs(t, support.Validate(), ErrPluginSupportMetadataInvalid, support)
	}
}

func TestPluginSupportSerialization(t *testing.T) {
	t.Run("known", func(t *testing.T) {
		plugin := Plugin{ID: "x", Support: PluginSupport{Status: PluginSupportCompatible, Reason: "tested", TestedVersion: "1.2.0", Evidence: "KubeOrch/core#154"}}
		raw, err := json.Marshal(plugin)
		require.NoError(t, err)
		var body map[string]any
		require.NoError(t, json.Unmarshal(raw, &body))
		require.Equal(t, map[string]any{"status": "compatible", "reason": "tested", "testedVersion": "1.2.0", "evidence": "KubeOrch/core#154"}, body["support"])

		data, err := bson.Marshal(plugin)
		require.NoError(t, err)
		var decoded Plugin
		require.NoError(t, bson.Unmarshal(data, &decoded))
		require.Equal(t, plugin.Support, decoded.Support)
	})

	t.Run("omitted", func(t *testing.T) {
		raw, err := json.Marshal(Plugin{ID: "x", Support: PluginSupport{Status: PluginSupportExperimental}})
		require.NoError(t, err)
		var body map[string]any
		require.NoError(t, json.Unmarshal(raw, &body))
		require.Equal(t, map[string]any{"status": "experimental"}, body["support"])

		// Documents stored before support metadata existed decode with no
		// status and are read as the experimental default.
		data, err := bson.Marshal(bson.M{"_id": "legacy", "name": "legacy"})
		require.NoError(t, err)
		var decoded Plugin
		require.NoError(t, bson.Unmarshal(data, &decoded))
		require.Equal(t, PluginSupportStatus(""), decoded.Support.Status)
		require.Equal(t, PluginSupportExperimental, decoded.Support.Normalized().Status)
		require.False(t, decoded.Support.Normalized().IsCompatible())
	})

	t.Run("unknown", func(t *testing.T) {
		var decoded Plugin
		require.NoError(t, json.Unmarshal([]byte(`{"id":"x","support":{"status":"certified","futureField":true}}`), &decoded))
		require.Equal(t, PluginSupportStatus("certified"), decoded.Support.Status)
		require.False(t, decoded.Support.Status.Known())
		require.False(t, decoded.Support.IsCompatible())
		require.Equal(t, PluginSupportStatus("certified"), decoded.Support.Normalized().Status)

		data, err := bson.Marshal(bson.M{"_id": "x", "support": bson.M{"status": "certified"}})
		require.NoError(t, err)
		decoded = Plugin{}
		require.NoError(t, bson.Unmarshal(data, &decoded))
		require.Equal(t, PluginSupportStatus("certified"), decoded.Support.Status)
	})
}
