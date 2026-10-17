# Phase 1 finite Agent evidence authority

Updated 2026-10-17. Initial inventory identified Agent registration/session persistence, the observation projection, exact-current-membership workspace policy lease, API tokens, and closed audit allowlists as the authoritative seams. This implementation replaces the initial permissive unmerged event/log model completely.

## Public operations

GET `/v1/api/workspaces/{workspaceId}/agent-registrations/{registrationId}/events` requires `agents:events:read`; matching `/logs` requires `agents:logs:read`. Human sessions and explicitly scoped API tokens are supported. Required query fields are `environmentId`, `namespace`, and `resourceId`. Optional fields: `limit` (default20, range1..50), signed `cursor` (4096 bytes maximum), and paired RFC3339 `start`/`end` (at most five minutes within the last fifteen minutes). Unknown or duplicate keys fail closed. No workspace aggregate alias or endpoint override exists.

Pages contain schemaVersion, current source, observation receivedAt, stale:false, positive items, and pageInfo:{nextCursor,hasMore}. Log pages additionally require fixed dataPolicy:kubeorch.workload-log.v1. Missing current history, stale observations, corrupt rows, expired sources, and unavailable storage are unavailable outcomes, distinct from a successful empty selected window.

Source contains canonical registration/session/workspace/environment IDs, literal namespace, opaque resourceId, and resource:{group?,version,resource,name,uid}. ResourceId preserves the existing SHA256(groupVersion NUL resource NUL namespace NUL name) inventory algorithm; every operation separately binds the current Kubernetes UID. Events support Pods/Jobs; logs support Pods only.

Event items are kubeorch.agent.event.v1 envelopes with canonical nonzero UUID eventId, sequence, occurredAt, exact source, kind ADDED/MODIFIED/DELETED/STATUS, and typed state. Required phase: Pending/Running/Succeeded/Failed/Unknown/Active/Terminating. Optional ready:boolean; reasonCode:Ready/NotReady/Completed/Failed/Active/Unknown; replica counts:integer0..1000000; observedGeneration:integer0..9000000000000000. All sequences are positive integers at most9000000000000000.

Log facts contain only sequence, timestamp, level debug/info/warn/error, eventCode STARTED/READY/RETRY/SUCCEEDED/FAILED/STOPPED, count0..1000000, durationMs0..300000, and untrusted:true. Raw messages/reasons/fields, labels, annotations, Kubernetes specs/data, environment values, secret values, and workload text are rejected before storage.

## Agent transport

Only the dedicated mTLS router mounts POST `/api/agent-sessions/{sessionId}/event-stream/v1` and `/log-stream/v1`, plus canonical `/v1/api` equivalents. Both require verified certificate registration identity and current bearer session. Event transport accepts exactly kubeorch.agent.event-batch.v1 with UUID batchId, sequence, source, and1..64 EventEnvelope values. Log transport accepts exactly kubeorch.agent.log-page.v1 with the fixed data policy, source, window, at most64 structured facts, and bounded numeric omittedCount. Maximum body64KiB. Duplicate keys, case aliases, nulls, missing required fields, unknown fields, invalid UTF8, excessive nesting, and trailing JSON are rejected.

Registration and installation preview accept explicit events.read/logs.read capabilities. Preview emits disabled-by-default settings based on persisted capabilities; pods/log get permission requires logs.read and an explicit Pod grant. Existing Observe remains separate; no Secret read is added.

## Authority and finite storage

Each human read re-reads exact current active membership, role, scope revision, environment/namespace grants, and token hash/revision/scopes/restrictions. It acquires the existing shared workspace policy. Token reads acquire a finite token lease honored by rotation and revocation. Registration, current session, expiry, capabilities, resource grant, current observation source/session, two-minute freshness, and UID are checked under the existing finite source lease and checked again before returning a page. Observation ingestion shares the source lease; resume/revoke already honor it. Ambiguous writes and cancellation retain leases until expiry; definitive outcomes release them.

Mongo retains one CAS parent per registration/current session with at most128 combined batches. Each batch has at most64 entries/64KiB. Capacity is refused before writing. UUID/payload digest/sequence receipts permit exact replay and reject changed-payload or stale-sequence replay. Fifteen-minute retention uses TTL and explicit expiry filtering before lookup. Mongo checks BSON size before decoding (parent9MiB; observation4MiB). Unknown fields and every stored batch are validated before metadata/lookahead/hasMore. Failed index setup keeps the new family unavailable; no historical index is dropped.

Five-minute HMAC cursors bind operation, actor, workspace, membershipID, role, scopeRevision, tokenID/revision if present, current registration/session/resourceUID, selected window, limit, and position. Encoded JSON pages are at most64KiB.

## Verification

Disposable Mongo tests use two independent services sharing one database: exact/changed-payload replay; cursor tampering/expiry; UID recreation; token rotation/revocation fencing; membership narrowing; read versus grant/resume/revoke/Observe writes; log refusal; corrupt/unknown/oversized parents; failed index setup/readiness; cancellation/ambiguous-write retained claims; expiry; and concurrent final capacity slot. Model tests reject secret-bearing fields, invalid enums, aliases, duplicate keys, nulls, missing fields, malformed UTF8, and trailing JSON. Root owns full-suite/OpenAPI compatibility, native Core/Agent/Kubernetes/browser verification, independent review, and serialized local-main merges.
