package handlers

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestTerminalOriginAllowsOnlyExactConfiguredBrowserOrigins(t *testing.T) {
	configured := "https://ui.example.test, http://localhost:31014"
	for _, origin := range []string{"https://ui.example.test", "http://localhost:31014"} {
		require.True(t, terminalOriginAllowed(origin, configured), origin)
	}
	for _, origin := range []string{"", "null", "*", "https://ui.example.test.evil", "http://ui.example.test", "https://ui.example.test:443", "https://user@ui.example.test", "https://ui.example.test/", "https://ui.example.test?x=y", "https://ui.example.test#x", "https://ui.example.test\n"} {
		require.False(t, terminalOriginAllowed(origin, configured), origin)
	}
	require.False(t, terminalOriginAllowed("https://arbitrary.example", "*"))
	require.True(t, terminalOriginAllowed("http://localhost:3001", ""))
	require.False(t, terminalOriginAllowed("http://localhost:31014", ""))
}
