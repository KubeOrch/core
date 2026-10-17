# Finite current-resource Agent evidence

New evidence transport requires explicit events.read/logs.read capabilities;
Agent producers default off. Sources bind registration/current session,
workspace/environment/namespace, inventory resource key and immutable Kubernetes
UID. Only typed Pod/Job state or opted-in structured Pod log facts are accepted.

Dedicated mTLS paths are `/v1/api/agent-sessions/:sessionId/event-stream/v1` and
`/log-stream/v1`; the established `/api` listener prefix is supported too. Events
use kubeorch.agent.event-batch.v1 with batchId, sequence, source and1..64 typed
envelopes. Logs use kubeorch.agent.log-page.v1 with dataPolicy, batchId, sequence,
source, windowStart/windowEnd, entries and omission count. Strict parsing rejects
unknown/duplicate/case-aliased/null/trailing/deep/invalid-UTF8 or64KiB-overflow input.

Workspace GET `/agent-registrations/:registrationId/events` and `/logs` require
environmentId/namespace/resourceId plus optional paired start/end, limit1..50
(default20) and signed cursor. Services repeat exact current membership/token/
role/grant/source/session/resource UID proof under shared policy/source fences.
Source writers, resume/revoke and current-grant writes honor those fences.
Token scopes are agents:events:read and agents:logs:read.

All selected stored batches/rows/lookahead validate before page/cursor disclosure.
Expiry is filtered before TTL cleanup. Fifteen-minute history holds at most128
bounded batches shared across events and logs per current registration/session, and parent BSON is checked before decode. Payload-bound
replay cannot duplicate append; unknown writes retain their fence. Quotas refuse
before new work. Index initialization failure leaves the new family unavailable.

Human pages use kubeorch.agent.events-page.v1/logs-page.v1 with current source,
fresh receivedAt, stale:false, positive items and pageInfo. Logs add
dataPolicy:kubeorch.workload-log.v1. No-history/stale/corrupt state returns safe503;
scope mismatch404, invalid cursors400, busy/capacity/replay409. Authorized empty
windows never imply unavailable sources or health.

Structured workload input has exactly schemaVersion/timestamp/level/eventCode/
count/durationMs, fixed enum labels, count0..1e6 and durationMs0..300000. Pod opt-in
annotation kubeorch.io/log-policy=kubeorch.workload-log.v1 and exactly one regular
container are required. Plain text/messages/unknown fields are omitted by Agent
and rejected by Core. No untrusted label is treated as secret detection.

No general raw-log fallback, arbitrary endpoint, live follow, execution, terminal,
apply or deployment is added. Acceptance uses owned Mongo/kind/Agent/mTLS,
current-role/namespace/source races, UID recreation, synthetic secret omission,
MCP stdio and password-browser evidence. Production trust, published artifacts,
physical platforms and hosted operations remain separate gates.
