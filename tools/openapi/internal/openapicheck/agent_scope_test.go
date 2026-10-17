package openapicheck

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClosedAgentReadScopesPreserveConventionalValidation(t *testing.T) {
	fixture := string(readFixture(t, "additive.yaml"))
	for _, scope := range []string{"agents:events:read", "agents:logs:read", "agents:rollouts:read"} {
		violations, err := Validate([]byte(strings.ReplaceAll(fixture, "widgets:read", scope)), "agent-read.yaml")
		require.NoError(t, err)
		require.Empty(t, violations, scope)
	}
	for _, scope := range []string{"events.read", "agents:events:write", "agents:rollouts:apply", "agents:any:read", "agents::read"} {
		violations, err := Validate([]byte(strings.ReplaceAll(fixture, "widgets:read", scope)), "invalid-agent-scope.yaml")
		require.NoError(t, err)
		require.NotEmpty(t, violations, scope)
	}
}
