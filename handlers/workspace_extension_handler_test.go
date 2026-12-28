package handlers

import (
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestExtensionClosedBodiesAndExactRevisionRejectAmbiguity(t *testing.T) {
	require.True(t, closedExtensionRequest([]byte(`{"enabled":true}`), false))
	require.True(t, closedExtensionRequest([]byte(`{"pluginId":"kubevirt","legacyId":"012345678901234567890123"}`), true))
	for _, body := range []string{`null`, `{}`, `[]`, `{"enabled":null}`, `{"enabled":true,"enabled":false}`, `{"Enabled":true}`, `{"enabled":true,"Enabled":false}`, `{"enabled":true,"workspaceId":"spoofed"}`, `{"enabled":true} {}`, `{"enabled":1}`} {
		require.False(t, closedExtensionRequest([]byte(body), false), body)
	}
	for _, body := range []string{`{}`, `{"legacyId":null,"pluginId":"kubevirt"}`, `{"legacyId":"x","pluginId":"kubevirt","pluginId":"istio"}`, `{"LegacyId":"x","pluginId":"kubevirt"}`, `{"legacyId":"x","pluginId":"kubevirt","enabled":true}`} {
		require.False(t, closedExtensionRequest([]byte(body), true), body)
	}
	gin.SetMode(gin.TestMode)
	for _, raw := range []string{"", "-1", "+1", "01", "1,2", "\"\"1\"\"", "\"1", "1\"", " 1", "1 ", "9007199254740992"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("PUT", "/", nil)
		c.Request.Header.Set("If-Match", raw)
		_, ok := extensionExpected(c)
		require.False(t, ok, raw)
	}
	for _, raw := range []string{"0", "1", "\"0\"", "\"123\""} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("PUT", "/", nil)
		c.Request.Header.Set("If-Match", raw)
		_, ok := extensionExpected(c)
		require.True(t, ok, raw)
	}
}

func TestPersonalExtensionPreferenceHandlersRetiredWithoutDatabase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &PluginHandler{}
	for _, fn := range []gin.HandlerFunc{handler.GetPlugin, handler.GetEnabledPlugins, handler.EnablePlugin, handler.DisablePlugin} {
		writer := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(writer)
		fn(c)
		require.Equal(t, 410, writer.Code)
		require.Contains(t, writer.Body.String(), "workspace_required")
		require.Equal(t, "no-store", writer.Header().Get("Cache-Control"))
	}
}

func TestLegacyPluginListIsStaticCatalogueWithoutPreferenceFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &PluginHandler{} // No service/database is needed for the static alias.
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	handler.ListPlugins(c)
	require.Equal(t, 200, writer.Code)
	var body struct {
		Plugins []map[string]any `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(writer.Body.Bytes(), &body))
	require.Len(t, body.Plugins, len(models.BuiltInPlugins))
	for _, plugin := range body.Plugins {
		for _, key := range []string{"enabled", "enabledAt", "revision", "preferenceId", "userId", "workspaceId", "status"} {
			require.NotContains(t, plugin, key)
		}
	}
}

func TestLegacyPluginListIncludesSupportMetadataWithExistingFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &PluginHandler{}
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	handler.ListPlugins(c)
	require.Equal(t, 200, writer.Code)
	var body struct {
		Plugins []map[string]any `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(writer.Body.Bytes(), &body))
	require.Len(t, body.Plugins, len(models.BuiltInPlugins))
	for _, plugin := range body.Plugins {
		// Existing response fields stay in place.
		for _, key := range []string{"id", "name", "displayName", "description", "category", "version", "crdGroup", "crdKinds", "nodeTypes"} {
			require.Contains(t, plugin, key)
		}
		support, ok := plugin["support"].(map[string]any)
		require.True(t, ok, plugin["id"])
		require.Equal(t, "experimental", support["status"], plugin["id"])
		require.NotEmpty(t, support["reason"], plugin["id"])
		require.NotContains(t, support, "evidence")
		// Catalogue metadata never reports installation or health.
		for _, key := range []string{"installed", "healthy", "health"} {
			require.NotContains(t, plugin, key)
			require.NotContains(t, support, key)
		}
	}
}
