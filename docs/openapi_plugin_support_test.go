package docs_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestPluginSupportContractIsDocumentedAndOpen(t *testing.T) {
	data, err := os.ReadFile("openapi.yaml")
	require.NoError(t, err)
	var document map[string]any
	require.NoError(t, yaml.Unmarshal(data, &document))
	schemas := mustMap(t, mustMap(t, document["components"])["schemas"])

	support := mustMap(t, schemas["PluginSupport"])
	require.Equal(t, []any{"status"}, support["required"])
	properties := mustMap(t, support["properties"])
	for _, key := range []string{"status", "reason", "testedVersion", "evidence"} {
		require.Contains(t, properties, key)
	}
	// Unknown future values must not break clients, so the status is not a
	// closed enum.
	require.NotContains(t, mustMap(t, properties["status"]), "enum")
	require.Contains(t, support["description"], "does not mean an operator or CRD is installed or healthy")

	ref := map[string]any{"$ref": "#/components/schemas/PluginSupport"}
	for _, name := range []string{"CatalogPlugin", "WorkspaceExtension"} {
		schema := mustMap(t, schemas[name])
		require.Equal(t, ref, mustMap(t, schema["properties"])["support"], name)
		// Optional so that responses from older servers stay valid.
		require.NotContains(t, schema["required"], "support", name)
	}

	paths := mustMap(t, document["paths"])
	list := mustMap(t, mustMap(t, paths["/api/plugins"])["get"])
	body := mustMap(t, mustMap(t, mustMap(t, mustMap(t, list["responses"])["200"])["content"])["application/json"])
	plugins := mustMap(t, mustMap(t, mustMap(t, body["schema"])["properties"])["plugins"])
	require.Equal(t, map[string]any{"$ref": "#/components/schemas/CatalogPlugin"}, plugins["items"])
}
