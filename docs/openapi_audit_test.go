package docs_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAuditContractIsScopedReadOnlyAndContainsSafeFields(t *testing.T) {
	document := readPlanContract(t)
	paths := mustMap(t, document["paths"])
	path := mustMap(t, paths["/api/workspaces/{workspaceId}/audit-events"])
	require.Len(t, path, 2)
	operation := mustMap(t, path["get"])
	require.Equal(t, "workspace", operation["x-kubeorch-workspace-boundary"])
	require.Equal(t, []any{"audit:read"}, operation["x-kubeorch-required-scopes"])
	schemas := mustMap(t, mustMap(t, document["components"])["schemas"])
	event := mustMap(t, schemas["AuditEvent"])
	require.Equal(t, false, event["additionalProperties"])
	properties := mustMap(t, event["properties"])
	for _, key := range []string{"actorId", "actorType", "resourceId", "resourceType", "requestId", "operationId", "createdAt", "outcome"} {
		require.Contains(t, properties, key)
	}
	for _, key := range []string{"metadata", "token", "secret", "requestBody", "diff", "logs"} {
		require.NotContains(t, properties, key)
	}
	responses := mustMap(t, operation["responses"])
	for _, code := range []string{"200", "400", "401", "403", "404", "503"} {
		require.Contains(t, responses, code)
	}
}
