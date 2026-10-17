package config

import (
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestWorkspaceQuotaClosedOperatorProfile(t *testing.T) {
	limits, hash, err := ParseWorkspaceQuotaLimits("")
	require.NoError(t, err)
	require.Len(t, limits, 14)
	require.Len(t, hash, 64)
	lower, digest, err := ParseWorkspaceQuotaLimits(`{"applications":1,"environments":0}`)
	require.NoError(t, err)
	require.Equal(t, int64(1), lower["applications"])
	require.Zero(t, lower["environments"])
	require.NotEqual(t, hash, digest)
	for _, raw := range []string{`{"members":0}`, `{"unknown":1}`, `{"applications":-1}`, `{"applications":129}`, `{"applications":1,"applications":2}`, `{"applications":null}`, `{"applications":"1"}`, `{"applications":1.2}`, `{"applications":1e0}`, `{"applications":9223372036854775808}`, `[]`, `null`, `{} {}`, strings.Repeat(" ", 8193)} {
		_, _, err = ParseWorkspaceQuotaLimits(raw)
		require.Error(t, err, raw)
	}
	_, same, err := ParseWorkspaceQuotaLimits(`{"environments":0,"applications":1}`)
	require.NoError(t, err)
	require.Equal(t, digest, same)
}
