package docs_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestWorkspaceInboxContractSelfSessionsAndPositiveEvidence(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	paths := mustMap(t, doc["paths"])
	for _, entry := range []struct{ path, method string }{{"/items", "get"}, {"/follows", "get"}, {"/follows/{ruleId}", "put"}, {"/items/{eventId}/read", "post"}, {"/mark-all-read", "post"}, {"/pause", "post"}, {"/legacy", "get"}, {"/legacy/{legacyId}/archive", "post"}} {
		op := mustMap(t, mustMap(t, paths["/api/workspaces/{workspaceId}/inbox"+entry.path])[entry.method])
		require.Equal(t, true, op["x-kubeorch-session-only"])
		require.Equal(t, "workspace", op["x-kubeorch-workspace-boundary"])
		require.Equal(t, []any{"inbox:self"}, op["x-kubeorch-required-scopes"])
	}
	schemas := mustMap(t, mustMap(t, doc["components"])["schemas"])
	for _, name := range []string{"WorkspaceInboxItem", "LegacyWorkspaceInbox"} {
		schema := mustMap(t, schemas[name])
		require.Equal(t, false, schema["additionalProperties"])
		props := mustMap(t, schema["properties"])
		for _, key := range []string{"title", "message", "ruleName", "description", "link", "refId", "details", "manifest", "logs", "deliveries", "receipt", "userId"} {
			require.NotContains(t, props, key, name)
		}
	}
	item := mustMap(t, mustMap(t, schemas["WorkspaceInboxItem"])["properties"])
	require.Equal(t, []any{"pod_failed", "job_failed"}, mustMap(t, item["condition"])["enum"])
	limits := mustMap(t, mustMap(t, mustMap(t, schemas["WorkspaceInboxFollows"])["properties"])["limits"])
	require.Equal(t, []any{512}, mustMap(t, mustMap(t, limits["properties"])["mutationReceipts"])["enum"])
}
