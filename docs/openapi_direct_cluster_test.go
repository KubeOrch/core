package docs_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestWorkspaceDirectClusterContractSeparatesStaticSessionOnlyInventory(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	paths := mustMap(t, doc["paths"])
	count := 0
	for path, value := range paths {
		if !strings.HasPrefix(path, "/api/workspaces/{workspaceId}/direct-clusters") {
			continue
		}
		for method, entry := range mustMap(t, value) {
			if method != "get" && method != "post" && method != "patch" {
				continue
			}
			count++
			op := mustMap(t, entry)
			require.Equal(t, true, op["x-kubeorch-session-only"])
			require.Equal(t, "workspace", op["x-kubeorch-workspace-boundary"])
			require.Equal(t, []any{"community"}, op["x-kubeorch-deployment-modes"])
			scopes := op["x-kubeorch-required-scopes"].([]any)
			require.Len(t, scopes, 1)
			require.Contains(t, []any{"direct-clusters:read", "direct-clusters:manage", "direct-clusters:legacy"}, scopes[0])
		}
	}
	require.Equal(t, 12, count)
	schemas := mustMap(t, mustMap(t, doc["components"])["schemas"])
	for _, name := range []string{"CreateDirectCluster", "RenameDirectCluster", "RotateDirectCluster", "DirectClusterCredentials", "DirectCluster", "DirectClusterInventory", "DirectInventoryResource", "LegacyDirectMetadata"} {
		require.Equal(t, false, mustMap(t, schemas[name])["additionalProperties"], name)
	}
	creds := mustMap(t, mustMap(t, schemas["DirectClusterCredentials"])["properties"])
	require.Len(t, creds, 2)
	require.Equal(t, true, mustMap(t, creds["token"])["writeOnly"])
	require.Equal(t, true, mustMap(t, creds["caData"])["writeOnly"])
	for _, name := range []string{"RenameDirectCluster", "RotateDirectCluster"} {
		props := mustMap(t, mustMap(t, schemas[name])["properties"])
		for _, key := range []string{"workspaceId", "environmentId", "namespace", "origin", "sharedWith", "default", "credentialsFile", "kubeconfig"} {
			require.NotContains(t, props, key)
		}
	}
	props := mustMap(t, mustMap(t, schemas["DirectInventoryResource"])["properties"])
	for _, key := range []string{"labels", "annotations", "spec", "manifest", "message", "containers", "logs", "data"} {
		require.NotContains(t, props, key)
	}
	for _, path := range []string{"/api/clusters", "/api/resources"} {
		entry := mustMap(t, mustMap(t, paths[path])["get"])
		require.Equal(t, true, entry["deprecated"])
		require.Contains(t, mustMap(t, entry["responses"]), "410")
	}
}
