package docs_test

import (
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
	"os"
	"testing"
)

func TestWorkspaceImportContractIsScopedSessionOnlyAndClosed(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	require.NoError(t, err)
	var document map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &document))
	paths := mustMap(t, document["paths"])
	for _, operation := range []struct{ suffix, method, scope string }{{"", "get", "imports:read"}, {"", "post", "imports:manage"}, {"/legacy", "get", "imports:manage"}, {"/migrate", "post", "imports:manage"}, {"/{importId}", "get", "imports:read"}, {"/{importId}/cancel", "post", "imports:manage"}, {"/{importId}/draft", "post", "imports:manage"}} {
		entry := mustMap(t, mustMap(t, paths["/api/workspaces/{workspaceId}/imports"+operation.suffix])[operation.method])
		require.Equal(t, "workspace", entry["x-kubeorch-workspace-boundary"])
		require.Equal(t, true, entry["x-kubeorch-session-only"])
		require.Equal(t, []any{operation.scope}, entry["x-kubeorch-required-scopes"])
		if operation.method == "post" {
			require.Equal(t, "required", entry["x-kubeorch-idempotency"])
			require.NotNil(t, mustMap(t, entry["responses"])["413"])
		}
	}
	schemas := mustMap(t, mustMap(t, document["components"])["schemas"])
	for _, name := range []string{"StartWorkspaceImportRequest", "MigrateWorkspaceImportRequest", "WorkspaceImportDraftRequest", "EmptyImportRequest"} {
		require.Equal(t, false, mustMap(t, schemas[name])["additionalProperties"])
	}
	request := mustMap(t, mustMap(t, schemas["WorkspaceImportDraftRequest"])["properties"])
	require.NotContains(t, request, "analysis")
	require.NotContains(t, request, "desiredState")
	require.NotContains(t, request, "manifest")
}
