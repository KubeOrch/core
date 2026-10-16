package docs_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestCredentialManagementUsesNewOperationsAndRetainsHistoricalSchemas(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	require.NoError(t, err)
	var document map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &document))
	paths := mustMap(t, document["paths"])
	for _, family := range []struct{ old, current string }{
		{"registries", "registry-credentials"}, {"notification-channels", "notification-destinations"},
	} {
		old := mustMap(t, mustMap(t, paths["/api/workspaces/{workspaceId}/"+family.old])["post"])
		current := mustMap(t, mustMap(t, paths["/api/workspaces/{workspaceId}/"+family.current])["post"])
		require.Equal(t, true, old["deprecated"])
		require.NotEmpty(t, mustMap(t, old["responses"])["201"])
		require.NotEmpty(t, mustMap(t, old["responses"])["410"])
		require.Equal(t, true, current["x-kubeorch-session-only"])
		require.NotEqual(t, old["operationId"], current["operationId"])
		params := current["parameters"].([]any)
		require.Contains(t, params, map[string]any{"$ref": "#/components/parameters/CredentialOperationKey"})
		require.Contains(t, params, map[string]any{"$ref": "#/components/parameters/CredentialRevision"})
		legacy := mustMap(t, mustMap(t, paths["/api/workspaces/{workspaceId}/"+family.current+"/legacy"])["get"])
		require.Equal(t, true, legacy["x-kubeorch-session-only"])
	}
	components := mustMap(t, document["components"])
	schemas := mustMap(t, components["schemas"])
	for _, name := range []string{"WorkspaceRegistryRequest", "NotificationChannelUpdateRequest"} {
		require.NotEmpty(t, schemas[name], "retired historical request contracts remain present")
	}
	legacy := mustMap(t, schemas["LegacyCredentialMetadata"])
	properties := mustMap(t, legacy["properties"])
	for _, forbidden := range []string{"name", "config", "credentials", "origin", "registryUrl", "workspaceId"} {
		require.NotContains(t, properties, forbidden)
	}
	attempt := mustMap(t, mustMap(t, schemas["CredentialAttempt"])["properties"])
	require.Equal(t, []any{"succeeded", "failed", "unknown"}, mustMap(t, attempt["status"])["enum"])
	require.Equal(t, []any{"credential_attempt_succeeded", "credential_attempt_failed", "credential_attempt_unknown"}, mustMap(t, attempt["code"])["enum"])
}
