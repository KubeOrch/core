package services

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestApplicationManifestFindingsGolden pins the codes and their ordering for a
// saved desiredState. Set UPDATE_GOLDEN=1 to rewrite the fixture.
func TestApplicationManifestFindingsGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "intentcheck", "desiredstate.json"))
	require.NoError(t, err)
	var desiredState map[string]any
	require.NoError(t, json.Unmarshal(raw, &desiredState))
	service, application := deliveryFixture("checkout")
	application.DesiredState = desiredState
	result, err := service.Manifests(context.Background(), application.WorkspaceID, application.ID)
	require.NoError(t, err)
	require.NotEmpty(t, result.Manifests)
	encoded, err := json.MarshalIndent(result.Findings, "", "  ")
	require.NoError(t, err)
	encoded = append(encoded, '\n')
	goldenPath := filepath.Join("testdata", "intentcheck", "findings.golden.json")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		require.NoError(t, os.WriteFile(goldenPath, encoded, 0o644))
	}
	golden, err := os.ReadFile(goldenPath)
	require.NoError(t, err)
	assert.Equal(t, string(golden), string(encoded))
	labels := map[string]string{}
	for _, component := range result.Components {
		labels[component.NodeID] = component.ComponentLabel
	}
	for _, finding := range result.Findings {
		require.NotEmpty(t, finding.NodeID)
		assert.Equal(t, labels[finding.NodeID], finding.ComponentLabel)
		assert.NotEmpty(t, finding.Message)
		assert.NotContains(t, finding.Message, "plaintext-token")
	}
	again, err := service.Manifests(context.Background(), application.WorkspaceID, application.ID)
	require.NoError(t, err)
	assert.Equal(t, result.Findings, again.Findings)
}

// TestApplicationManifestFindingsStayAdditive checks that a clean desired state
// still serializes findings as an empty array and leaves existing fields intact.
func TestApplicationManifestFindingsStayAdditive(t *testing.T) {
	service, application := deliveryFixture("checkout")
	application.DesiredState["nodes"] = []any{map[string]any{"id": "api", "type": "deployment", "data": map[string]any{"templateValues": map[string]any{
		"Name": "api", "Namespace": "checkout", "Image": "example/api@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "Port": 8080,
		"Resources": map[string]any{"Requests": map[string]any{"CPU": "100m", "Memory": "128Mi"}},
	}}}}
	result, err := service.Manifests(context.Background(), application.WorkspaceID, application.ID)
	require.NoError(t, err)
	assert.Empty(t, result.Findings)
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"findings":[]`)
	assert.Contains(t, string(encoded), `"manifests":[`)
	assert.Contains(t, string(encoded), `"yaml":`)
}
