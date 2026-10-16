package docs_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestWorkflowDefinitionContractVersionsRequiredAuthority(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	require.NoError(t, err)
	var document map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &document))
	paths := mustMap(t, document["paths"])
	oldCreate := mustMap(t, mustMap(t, paths["/api/workspaces/{workspaceId}/workflows"])["post"])
	newCreate := mustMap(t, mustMap(t, paths["/api/workspaces/{workspaceId}/workflow-definitions"])["post"])
	requestSchema := func(operation map[string]any) map[string]any {
		body := mustMap(t, operation["requestBody"])
		content := mustMap(t, body["content"])
		media := mustMap(t, content["application/json"])
		return mustMap(t, media["schema"])
	}
	require.Equal(t, []any{"name"}, requestSchema(oldCreate)["required"], "the historical Beta request must not gain required input")
	require.Equal(t, []any{"name", "environmentId", "namespace"}, requestSchema(newCreate)["required"])
	require.Equal(t, "createWorkspaceWorkflow", oldCreate["operationId"])
	require.Equal(t, "createWorkspaceWorkflowV2", newCreate["operationId"])
	require.Equal(t, true, newCreate["x-kubeorch-session-only"])
	require.NotEqual(t, oldCreate["operationId"], newCreate["operationId"])
	require.Equal(t, true, oldCreate["deprecated"])
	require.NotEmpty(t, mustMap(t, oldCreate["responses"])["410"])
	require.NotEmpty(t, mustMap(t, oldCreate["responses"])["201"], "retired success contracts remain historical")
	require.Contains(t, oldCreate["description"], "before workspace lookup")
	newParams := newCreate["parameters"].([]any)
	require.Contains(t, newParams, map[string]any{"$ref": "#/components/parameters/WorkflowDefinitionOperationKey"})
	require.Contains(t, newParams, map[string]any{"$ref": "#/components/parameters/WorkflowDefinitionRevision"})
	oldParams := oldCreate["parameters"].([]any)
	require.Len(t, oldParams, 1, "retired operation keeps its original workspace path parameter")
	oldMigration := mustMap(t, mustMap(t, paths["/api/workspaces/{workspaceId}/workflows/migrate"])["post"])
	require.Equal(t, []any{"workflow_id"}, requestSchema(oldMigration)["required"])
	require.Nil(t, paths["/api/workspaces/{workspaceId}/workflows/legacy/{id}/archive"], "new archive operation exists only in the new family")
	newArchive := mustMap(t, mustMap(t, paths["/api/workspaces/{workspaceId}/workflow-definitions/legacy/{id}/archive"])["post"])
	require.Equal(t, "archiveOwnedLegacyWorkflowV2", newArchive["operationId"])
	retiredOperations := 0
	for _, path := range []string{"/api/workflows", "/api/workflows/{id}", "/api/workflows/{id}/run", "/api/dashboard/stats", "/api/search"} {
		for method, value := range mustMap(t, paths[path]) {
			if method != "get" && method != "post" && method != "put" && method != "delete" {
				continue
			}
			retiredOperations++
			operation := mustMap(t, value)
			require.Equal(t, true, operation["deprecated"], path+" "+method)
			require.NotEmpty(t, mustMap(t, operation["responses"])["410"], path+" "+method)
			require.Contains(t, operation["description"], "Hosted outer middleware", path+" "+method)
		}
	}
	require.Equal(t, 8, retiredOperations)
}
