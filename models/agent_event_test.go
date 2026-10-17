package models

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"strings"
	"testing"
	"time"
)

func TestAgentEvidenceStrictPositiveContracts(t *testing.T) {
	source := AgentEvidenceSource{RegistrationID: primitive.NewObjectID().Hex(), SessionID: primitive.NewObjectID().Hex(), WorkspaceID: primitive.NewObjectID().Hex(), EnvironmentID: primitive.NewObjectID().Hex(), Namespace: "apps", Resource: AgentEvidenceResource{Version: "v1", Resource: "pods", Name: "worker", UID: uuid.NewString()}}
	source.ResourceID = EvidenceResourceID(source.Resource, source.Namespace)
	now := time.Now().UTC()
	batch := AgentEventBatch{SchemaVersion: "kubeorch.agent.event-batch.v1", BatchID: uuid.NewString(), Sequence: 1, Source: source, Events: []AgentEventEnvelope{{SchemaVersion: "kubeorch.agent.event.v1", EventID: uuid.NewString(), Sequence: 1, OccurredAt: now, Source: source, Kind: "STATUS", State: AgentEventState{Phase: "Running"}}}}
	raw, err := json.Marshal(batch)
	require.NoError(t, err)
	var decoded AgentEventBatch
	require.NoError(t, DecodeAgentEvidence(raw, &decoded))
	require.True(t, decoded.Valid(now))
	for name, body := range map[string]string{"free_text": strings.Replace(string(raw), "\"state\":{", "\"state\":{\"message\":\"token=PRIVATE_SECRET\",", 1), "null": strings.Replace(string(raw), "\"state\":{\"phase\":\"Running\"}", "\"state\":null", 1), "duplicate": strings.Replace(string(raw), "\"phase\":\"Running\"", "\"phase\":\"Running\",\"phase\":\"Failed\"", 1), "alias": strings.Replace(string(raw), "\"phase\":", "\"Phase\":", 1), "missing": strings.Replace(string(raw), "\"state\":{\"phase\":\"Running\"}", "\"state\":{}", 1), "trailing": string(raw) + " {}", "invalid_utf8": string(raw) + string([]byte{0xff})} {
		t.Run(name, func(t *testing.T) {
			var bad AgentEventBatch
			require.ErrorIs(t, DecodeAgentEvidence([]byte(body), &bad), ErrAgentEvidenceInvalid)
		})
	}
	logs := AgentLogBatch{SchemaVersion: "kubeorch.agent.log-page.v1", DataPolicy: "kubeorch.workload-log.v1", BatchID: uuid.NewString(), Sequence: 1, Source: source, WindowStart: now.Add(-time.Second), WindowEnd: now, Entries: []AgentLogEntry{{Sequence: 1, Timestamp: now, Level: "info", EventCode: "READY", Count: 0, DurationMs: 0, Untrusted: true}}, OmittedCount: 0}
	raw, err = json.Marshal(logs)
	require.NoError(t, err)
	var parsed AgentLogBatch
	require.NoError(t, DecodeAgentEvidence(raw, &parsed))
	require.True(t, parsed.Valid(now))
	logs.Entries[0].Level = "token=PRIVATE_SECRET"
	require.False(t, logs.Valid(now))
	logs.Entries[0].Level = "info"
	logs.Entries[0].EventCode = "PRIVATE_MESSAGE"
	require.False(t, logs.Valid(now))
	logs.Entries[0].EventCode = "READY"
	logs.Entries[0].Untrusted = false
	require.False(t, logs.Valid(now))
}
