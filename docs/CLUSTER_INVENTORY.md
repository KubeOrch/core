# Workspace cluster inventory

`GET /v1/api/workspaces/:workspaceId/clusters` lists existing outbound Observe
Agent registrations as namespace-bound connections. Each registration has its
own ID, workspace, environment and namespace. A connection is not a claim of
cluster-wide access. Community direct kubeconfig/token connections stay on the
existing `/v1/api/clusters` paths and remain unavailable in hosted mode.

The workspace **Cluster inventory** page lists sources, their current state,
read-only resource summaries and summary details. **Install Observe Agent**
uses the existing installation flow. **Refresh inventory** reads the most recent
persisted snapshot; it does not send a relist command or synthesize fresh state.
No apply, logs, exec or workflow execution endpoint is enabled here.

`GET /clusters/:clusterId/resources` returns at most 1024 redacted observations.
`GET /clusters/:clusterId/resources/:resourceId` joins the same source and
current grants before selecting the deterministic resource identity. Resource
IDs are meaningful only within their workspace/connection route. Arbitrary
specification, secret data and status messages are never returned.
Objects with canonical managed workspace/environment labels conflicting with
the source are excluded, even when those workloads share a physical namespace.
Unlabeled objects remain governed by the explicit namespace grant.

`?applicationId=...` resolves the application in the workspace and matching
environment, then selects objects carrying all three canonical
`kubeorch.io/workspace-id`, `kubeorch.io/environment-id` and
`kubeorch.io/application-id` labels in the authorized namespace. Missing labels
produce no mapping; names never substitute for ownership. The application
detail page links to this inventory selection.
Explicit environment selections are checked against grants before any existence
lookup. Application mappings also require the same authoritative desired-state
namespace visibility as application reads; denied and missing selections both
return the same not-found response.

Session and API-token reads share current membership/environment/namespace
authorization. The persisted registration and observation keys join workspace,
environment and source; current source/session capability and resource narrowing
are checked again before summaries are returned. Pagination counts only
authorized namespace sources. No process-local inventory cache, stream or job
is introduced. Each request uses its validated membership/token snapshot;
in-flight HTTP responses are not a linearizable revocation barrier. Subsequent
requests reload authorization and durable source/session state. Frontend keys
fence old results after workspace switch or logout.

Expired session snapshots remain explicitly stale, authorized historical
summaries. Revoked registrations, revoked sessions, replaced sessions and
removed capability/resource grants never expose removed objects on later
reads. Owner/admin interactive sessions can `POST /clusters/:clusterId/disconnect`;
this uses existing durable registration/session revocation and audit events.
Projection/replay history remains stored. Reconnect requires a new registration.

Automatic migration of legacy direct connections is unsupported. Existing
global cluster-name watcher/cache identities and running operations cannot be
assigned to a workspace safely across Core instances. No ownership is guessed
or partially transferred. Install a scoped Observe source instead. Direct
cluster/resource ownership migration and legacy watcher invalidation remain
separate open work; this inventory slice does not close those entire families.
