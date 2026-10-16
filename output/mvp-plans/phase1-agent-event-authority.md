# Phase 1 Agent event and log-tail authority inventory

Date: 2026-10-16

## Inventory

The existing Agent boundary is split between `models.AgentRegistration`/`AgentSession`,
`services.AgentRegistrationService.AuthorizeSessionContext`, and the Mongo
`AgentRegistrationRepository`. Registration and session rows already bind a source to
workspace, environment, namespace, capabilities, resources, current session, expiry,
and revocation. `services.AgentObservationService` validates the same bindings before
accepting read-only observed summaries, and `middleware.WorkspaceAuthorization` provides
the human/API-token membership and access-scope revision used by workspace handlers.

Audit events are persisted through `AuditEventRepository` and `AuditEvent` has a closed
schema and action allowlist. It is safe to add event/log action names and bounded source
metadata fields only if the existing JSON/BSON fields and validation remain compatible.
The current observation projection deliberately excludes raw Kubernetes specs and free
form payloads; the new read contracts must preserve that rule.

There is no existing workspace Agent event or log-tail read model, cursor signer, or
workspace-facing route in this branch. This implementation therefore adds only models,
bounded Mongo storage, service-level authorization, and focused tests. Route/OpenAPI/UI
integration remains with the parent integration lane.

## Frozen additive contract for the integration lane

The parent may expose these session-only, read-only operations:

* `GET /v1/api/workspaces/{workspaceId}/agent-events`
* `GET /v1/api/workspaces/{workspaceId}/agent-logs`
* `GET /v1/api/workspaces/{workspaceId}/agent-registrations/{registrationId}/events`
* `GET /v1/api/workspaces/{workspaceId}/agent-registrations/{registrationId}/logs`

Each operation requires the canonical workspace membership middleware, the requested
environment/namespace to be allowed by the current access scope, and a currently active
Agent registration plus its current unexpired session. A registration/session from a
different workspace, environment, namespace, or source identity fails closed. Viewer and
restricted memberships can read only their current scope. No operation applies, executes,
opens a terminal, or returns raw Kubernetes objects.

The positive event DTO contains only `id`, `workspaceId`, `environmentId`, `namespace`,
`registrationId`, `sessionId`, `source`, `sequence`, `kind`, `reason`, `message`,
`occurredAt`, and a bounded `fields` map of safe scalar values. The positive log DTO
contains `id`, the same scope/source identifiers, `stream`, `sequence`, `line`, and
`occurredAt`. Labels, annotations, specs, data, token material, secret values, and
arbitrary payloads are never returned or persisted.

Pages are bounded to 1..100 items and 256 KiB encoded response size. Event messages and
log lines are each capped at 4 KiB; field maps are capped at 16 keys and 256 bytes per
value. Retention is seven days or 100,000 rows per workspace/source family, with Mongo
TTL indexes and a deterministic `(occurred_at, _id)` ordering. Cursor tokens are signed
and expiry-bound, carrying actor, workspace, membership, access-scope revision,
environment, namespace, source/registration, stream/filter, limit, and last position.
Tampered, expired, actor-mismatched, scope-revision-mismatched, or foreign cursors are
rejected without querying unscoped data.

## Implementation and verification

This branch will add additive `AgentEvent`/`AgentLogLine` models, Mongo repositories,
cursor signing helpers, and service methods that receive a frozen authorization value or
explicit workspace authorization input. Focused tests cover current role/scope narrowing,
namespace and source mismatch, registration revocation/session expiry, cursor tampering
and expiry, ordering/limits, bounded retention, and redaction. Existing audit schemas,
routes, OpenAPI, and observation contracts remain unchanged.
