# Workspace audit events

GET `/v1/api/workspaces/{workspaceId}/audit-events` requires active owner/admin
membership, plus `audit:read` when using a scoped API token. Other active members
receive 403; outsiders, disabled/revoked memberships and malformed workspace IDs
receive the existing non-disclosing 404. There is no audit insert/update/delete
HTTP API. The response uses `items` and `pageInfo`.

Default page size 20, maximum 100. Filters: `action`, `outcome`, `actorId`,
`actorType` (`human` or `api-token`), `resourceType`, `resourceId`, `from`, `to`.
Times are inclusive RFC3339 bounds; events sort by server creation time and ID,
newest first. Duplicate/empty/unknown parameters are rejected. Cursor is opaque
and bound to workspace and normalized filters; changing page size is allowed.
Cursor contents are not signed; altering a position can skip history, never
change the authorization boundary. IDs are exposed as opaque resource IDs.

Events contain actor user ID, optional opaque API-token ID, action, resource
kind/ID, generated operation ID, UUID request ID, outcome and server-generated timestamp. No
extensible metadata is accepted. No request bodies, credentials, token hashes,
kubeconfigs, diff text, log lines, arbitrary names or raw errors are persisted.
Attempt/completion share operation ID and the response/log request ID. The recorder normalizes valid UUID request IDs and generates a canonical UUID for direct recorder calls with missing/invalid request IDs. Approval actions target the plan resource ID (`resourceType=plan`). Each request, including idempotency
replay, is audited; an event describes that request, not a unique state transition.

## Persistence and failures

Covered finite Beta mutations persist an `attempted` event with majority write
concern before invoking the handler. Failure returns 503 `audit_unavailable`
and prevents the action. Completion is persisted before releasing the buffered
JSON response and headers. Failure returns 503 `audit_completion_unavailable`
with explicit advice to read current state before retrying and to reuse the
original idempotency key for supported creates. **The action may already have
committed.** Action and audit writes are not a transaction; no automatic rollback
or blind retry occurs. Client disconnection does not cancel the bounded audit
write. An interrupted/crashed handler may leave only an attempt; outcome is then
unknown. Response buffers are capped at 1 MiB and overflow returns an error with
reconciliation advice rather than a partial success response. These wrappers
must never be used on streaming, websocket or hijacking routes.

Workspace bootstrap attempts have no workspace yet. Only successful creation
completion belongs to the generated workspace history. Failed bootstrap attempts
are retained in storage without being visible through another workspace query.

## Append-only and retention authority

The repository only exposes append and query operations, and there is no TTL
index. The safe default retains events indefinitely. Deployment retention is an
explicit operator-controlled archive policy: configure retention days in the
backup/archive tooling and verify archived history before any privileged removal.
The external policy schema convention is `retentionDays: 0` for indefinite
retention (default), or a positive integer for archive-verified privileged
cleanup eligibility after that many days. This is an operator policy document,
not a Core environment variable or a shipped archival tool. Core does not
consume this policy or automatically remove any event.
This release intentionally does not implement in-process automatic deletion;
selecting a shorter retention period requires an explicit operational policy.
Provision the runtime database role with only `insert` and `find` on
`audit_events`; provision index setup separately with deployment credentials.
The current general-purpose Mongo connection still uses the deployment's supplied
credentials, so absent delete APIs are **not tamper-proof storage**. Mongo
administrators and any broadly privileged credential can alter history. Backup,
collection roles, archive durability and external integrity controls remain
operator responsibilities. No claim of cryptographic tamper evidence is made.

## Coverage boundary

Route assembly wraps Beta workspace creation/update; membership add/change/remove;
environment creation/update; application creation/update/archive; artifact/release
registration; plan creation; approval request/decision. API-token create/rotate/
revoke wrappers integrate through the same narrow recorder. Authentication hooks
can record `api_token.authenticated` with opaque token ID and no credential bytes.
Workspace middleware denials occur before handlers and remain security logs.
Query/read operations, legacy user-owned cluster/workflow/build/import/resource
routes and direct internal service calls are excluded until tenancy migration.
There is no audit dashboard in this increment.
