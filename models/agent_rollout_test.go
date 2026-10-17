package models

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestRolloutProjectionClosedSchemaAndOptionalCoverage(t *testing.T) {
	raw := `{"schemaVersion":"kubeorch.rollout-object.v1","kind":"Deployment","generation":2,"observedGeneration":2,"revision":2,"desiredReplicas":1,"replicas":1,"readyReplicas":1,"availableReplicas":1,"updatedReplicas":1,"unavailableReplicas":0,"paused":false,"deleting":false,"conditions":[{"type":"Available","status":"True","reasonCode":"MinimumReplicasAvailable"}]}`
	var good AgentRolloutProjection
	require.NoError(t, json.Unmarshal([]byte(raw), &good))
	require.True(t, good.Valid())
	for name, body := range map[string]string{"rawmessage": strings.Replace(raw, `"kind":"Deployment"`, `"kind":"Deployment","message":"PRIVATE_MESSAGE"`, 1), "duplicate": strings.Replace(raw, `"generation":2`, `"generation":2,"generation":3`, 1), "alias": strings.Replace(raw, `"generation":2`, `"Generation":2`, 1), "null": strings.Replace(raw, `"revision":2`, `"revision":null`, 1), "missing": strings.Replace(raw, `"paused":false,`, "", 1), "invalidenum": strings.Replace(raw, `"reasonCode":"MinimumReplicasAvailable"`, `"reasonCode":"PRIVATE_REASON"`, 1), "negative": strings.Replace(raw, `"replicas":1`, `"replicas":-1`, 1)} {
		t.Run(name, func(t *testing.T) {
			var bad AgentRolloutProjection
			require.Error(t, json.Unmarshal([]byte(body), &bad))
		})
	}
	for _, key := range []string{"rollout", "Rollout"} {
		var object AgentObservedObject
		require.Error(t, json.Unmarshal([]byte(`{"groupVersion":"apps/v1","resource":"deployments","namespace":"apps","name":"web","`+key+`":null}`), &object))
	}
	var coverage AgentRolloutCoverage
	require.NoError(t, json.Unmarshal([]byte(`{"schemaVersion":"kubeorch.rollout-coverage.v1","complete":true,"resources":[{"group":"apps","version":"v1","resource":"deployments"},{"group":"apps","version":"v1","resource":"replicasets"}]}`), &coverage))
	require.True(t, coverage.Valid())
}
func TestRolloutObservationDecoderPreservesGenericInventoryIdentity(t *testing.T) {
	var resource ObservedResource
	require.NoError(t, json.Unmarshal([]byte(`{"id":"opaque-id","groupVersion":"v1","resource":"pods","namespace":"apps","name":"web","uid":"uid-web","observedAt":"2026-10-17T10:00:00Z"}`), &resource))
	require.Equal(t, "opaque-id", resource.ID)
	require.Equal(t, "web", resource.Name)
}
