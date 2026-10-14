package docs_test

import (
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
	"os"
	"testing"
)

func TestWorkspaceAlertContractHasClosedSourceAndSessionOnlyAuthority(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	paths := mustMap(t, doc["paths"])
	for _, op := range []struct{ path, method, scope string }{{"/rules", "get", "alerts:read"}, {"/rules", "post", "alerts:manage"}, {"/rules/legacy", "get", "alerts:manage"}, {"/rules/migrate", "post", "alerts:manage"}, {"/rules/{ruleId}", "get", "alerts:read"}, {"/rules/{ruleId}", "put", "alerts:manage"}, {"/rules/{ruleId}", "delete", "alerts:manage"}, {"/events", "get", "alerts:read"}, {"/events/{eventId}", "get", "alerts:read"}, {"/events/{eventId}/acknowledge", "post", "alerts:manage"}, {"/events/{eventId}/resolve", "post", "alerts:manage"}} {
		entry := mustMap(t, mustMap(t, paths["/api/workspaces/{workspaceId}/alerts"+op.path])[op.method])
		require.Equal(t, true, entry["x-kubeorch-session-only"])
		require.Equal(t, "workspace", entry["x-kubeorch-workspace-boundary"])
		require.Equal(t, []any{op.scope}, entry["x-kubeorch-required-scopes"])
	}
	schemas := mustMap(t, mustMap(t, doc["components"])["schemas"])
	update := mustMap(t, schemas["UpdateWorkspaceAlert"])
	require.Equal(t, false, update["additionalProperties"])
	props := mustMap(t, update["properties"])
	for _, key := range []string{"environmentId", "registrationId", "namespace", "condition", "userId", "workspaceId", "conditions", "source", "details"} {
		require.NotContains(t, props, key)
	}
	event := mustMap(t, mustMap(t, schemas["WorkspaceAlertEvent"])["properties"])
	for _, key := range []string{"details", "message", "labels", "annotations", "manifest", "spec", "logs"} {
		require.NotContains(t, event, key)
	}
}
