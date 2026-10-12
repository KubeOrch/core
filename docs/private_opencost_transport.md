# Private OpenCost through the outbound Agent

Create a registration for an existing workspace environment and workload
namespace, with `costs.read` (and optionally `observe`). Enrollment and resume
use the dedicated TLS 1.3 Agent listener and certificate registration identity.
The user/API token scopes remain `agents:write`, `integrations:write` and
`costs:read`; cluster capabilities and user scopes are separate contracts.

Create an `opencost` IntegrationConnection with `transport: "agent"`,
`agentRegistrationId`, `environmentId`, and `credentials: {"currency":"USD"}`.
Registration must belong to that exact workspace and environment. Agent mode
rejects every other credential key, including endpoint URLs and bearer tokens.
An enrolled Agent with the local costs worker must be running for detection to
report healthy; a pending/disconnected registration yields unavailable status.
Default/`direct` mode continues to require the Core operator's approved HTTPS
host allowlist and does not accept agent/environment selectors.

The Agent operator chooses exact `opencost_service`, `opencost_namespace` and
`opencost_port` (normally `opencost`, `opencost`, `9003`). This generates one
HTTP Kubernetes Service endpoint (`service.namespace.svc:port`), separate from
the authorized workload namespace. It accepts no URL/path override, HTTP proxy,
redirect, remote headers or arbitrary operation. Optional provider authorization
comes from `opencost_token_file` mounted as a local Secret. Provider tokens are
never persisted in jobs or uploaded to Core. Cluster operators should enforce
the same Service destination with their CNI egress policy.

Core queues typed `installInfo` and `allocation` operations only; allocation
windows are explicit RFC3339 bounds of at most seven days. Agent hardcodes GET,
the two paths, accumulation, and the authorized namespace filter. It returns
only public version information and sanitized allocations with matching
canonical workspace, environment and application IDs. Unknown attribution and
foreign namespaces carry no amounts. Raw provider metadata, unrelated labels,
error messages and credentials do not cross the channel.

Both canonical `/v1/api` and compatibility `/api` Agent routes support POST
`agent-sessions/{sessionId}/cost-tasks/poll` with `{}` and POST
`agent-sessions/{sessionId}/cost-tasks/{taskId}/result`. The bearer and verified
certificate must match the current session/registration and `costs.read` grant.
No inbound cluster access, apply/logs/exec or generic proxy is exposed.

The `agent_cost_tasks` Mongo collection has eight reusable slots per
registration, atomic claiming and session-bound completion. A task has an
absolute deadline of at most 12 seconds; execution uses a five-second HTTP
timeout and four-MiB response cap. Claimed work is never reassigned; reconnect
cannot execute expired jobs. Identical result retries succeed while the job is
live, conflicting results return 409, and old/expired/foreign tasks are denied.
Slots become reusable at deadline and TTL purges rows one minute later; slots
are not freed on first completion to preserve deterministic retries. Saturation
returns unavailable/backpressure. Revocation/narrowing is checked at poll,
completion, and consumption. Read tasks generate payload-free attempted and
succeeded/failed audit events. Mongo startup index creation fails closed.

Existing integration detection and cost APIs synchronously await these bounded
tasks and use the same OpenCost version/allocation parser as direct mode.
External live OpenCost reconciliation remains an operational acceptance gate;
local fixtures, TLS roundtrips and real Mongo CAS verify the implemented channel.

Upstream query reference: https://opencost.io/docs/integrations/api/ and
https://opencost.io/docs/integrations/api-examples/ (`/allocation/compute`).
