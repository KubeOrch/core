package handlers

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRegistryRequestRejectsAliasesDuplicatesUnknownAndNull(t *testing.T) {
	valid := `{"name":"Fixture","registryType":"ghcr","credentials":{"username":"fixture","password":"token"}}`
	require.True(t, closedRegistryRequest([]byte(valid), false))
	for _, body := range []string{
		`null`, `[]`, `"value"`,
		`{"Name":"Fixture","registryType":"ghcr","credentials":{"username":"fixture","password":"token"}}`,
		`{"name":null,"registryType":"ghcr","credentials":{"username":"fixture","password":"token"}}`,
		`{"name":"Fixture","registryType":null,"credentials":{"username":"fixture","password":"token"}}`,
		`{"name":"Fixture","registryType":"ghcr","registryUrl":null,"credentials":{"username":"fixture","password":"token"}}`,
		`{"name":"Fixture","registryType":"ghcr","credentials":null}`,
		`{"name":"Fixture","registryType":"ghcr","credentials":{"Username":"fixture","password":"token"}}`,
		`{"name":"Fixture","registryType":"ghcr","credentials":{"username":"fixture","password":null}}`,
		`{"name":"Fixture","registryType":"ghcr","credentials":{"username":"fixture","password":"token","password":"different"}}`,
		`{"name":"Fixture","name":"Duplicate","registryType":"ghcr","credentials":{"username":"fixture","password":"token"}}`,
		`{"name":"Fixture","registryType":"ghcr","registryType":"custom","credentials":{"username":"fixture","password":"token"}}`,
		`{"name":"Fixture","registryType":"ghcr","credentials":{"username":"fixture","password":"token","config":"token"}}`,
		`{"name":"Fixture","registryType":"ghcr","workspaceId":"spoofed","credentials":{"username":"fixture","password":"token"}}`,
		`{"name":"Fixture","registryType":"ghcr","credentials":{"username":"fixture","password":"token"},"credentials":{"username":"fixture","password":"different"}}`,
		valid + ` {"another":"body"}`,
		strings.Replace(valid, `"name":"Fixture"`, `"name":"Fixture","id":"extra"`, 1),
	} {
		require.False(t, closedRegistryRequest([]byte(body), false), body)
	}
	var request map[string]any
	require.NoError(t, json.Unmarshal([]byte(valid), &request))
	request["id"] = "012345678901234567890123"
	migration, err := json.Marshal(request)
	require.NoError(t, err)
	require.True(t, closedRegistryRequest(migration, true))
	require.False(t, closedRegistryRequest([]byte(valid), true))
	request["id"] = nil
	migration, err = json.Marshal(request)
	require.NoError(t, err)
	require.False(t, closedRegistryRequest(migration, true))
}
