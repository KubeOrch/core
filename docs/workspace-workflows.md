# Workspace workflow saved definitions

`/v1/api/workspaces/{workspaceId}/workflows` is a session-only saved-definition
contract. Schema v2 has one immutable workspace, environment and literal DNS
namespace. It authorizes editing and versioning intent. Runtime execution,
deployment, live status, diagnostics, fixes and historical runtime rows are
unavailable (`409 workspace_workflow_runtime_unavailable`). It creates no
Kubernetes connection, watcher, Plan executor or Agent operation.

All current active roles may read a definition within their current namespace
grants. Owner, admin, operator and compatibility member may edit within those
grants. An exact current membership/grant check and the shared Mongo-time
90-second workspace policy fence serialize reads and mutations against membership
edits; each operation has a 15-second context. API tokens are unavailable for this
family. Each historical snapshot must have the exact parent workspace,
environment, workflow ID and namespace, and every saved node must declare that
same namespace, before graph content, history counts, comparison or restore.
Malformed, oversized or unprovable stored histories fail closed.

Create requires `name`, `environmentId` and `namespace`; description is optional.
The positive workflow response keeps existing snake-case graph fields and adds
`environmentId`, `namespace` and public `revision`. List is metadata only:
`{workflows: [...], pageInfo: {nextCursor, hasMore}}`. `limit` is 1–50, default 20.
Opaque five-minute purpose-signed cursors bind current actor, workspace, exact
membership/grants, family and limit. Unknown or duplicate query fields fail.
One bounded document is validated at a time; list never materializes an entire
page of full graph histories. Its extra pagination sentinel is validated too.

Every mutation requires a canonical UUID `Idempotency-Key` and current revision
in `If-Match` (zero for create/fresh legacy replacement). Receipts are permanent,
not a TTL cache. Reusing a key with another actor, operation, expected revision or
payload conflicts. Exact retries return the current authorized parent and the
original snapshot number where relevant, with `Idempotency-Replayed: true`, and
perform no second mutation. Keep the exact key, body and revision after network,
5xx or `409 workflow_policy_busy`; do not replace an uncertain action with a new
key. `workflow_conflict`, `workflow_history_limit` and `workflow_quarantined` are
definite finite failures. Audit completion failure remains explicitly ambiguous.

There are at most 128 lifetime assigned definitions per workspace, including
archived rows, and 512 management receipts per definition. The final receipt is
reserved for terminal archive. DELETE and setting status to `archived` retain
positive validated history, immutable authority and receipts, prohibit further
edits and permit authorized reads/clone. No TTL field is written. Snapshots are
embedded atomically under the parent: at most 100 and at most 12 MiB aggregate
BSON. Active rows reserve 1 KiB of that budget so a minimal terminal archive can
always add its receipt and timestamp without discarding saved history. Requests
are strict 1 MiB JSON, reject duplicate keys at every depth and
reject unknown fields and nesting beyond 32. Name length is 200 bytes,
description 8192, snapshot tag 100, graphs 128 nodes/256 edges; nested arrays/maps
have 128 entries and strings at most 8192 bytes. Text is UTF-8 without NUL.

Supported saved node types are deployment, service, ingress, configmap, secret,
persistentvolumeclaim, statefulset, job, cronjob, daemonset, hpa and networkpolicy.
Fields follow the finite schemas in OpenAPI and `workspace_workflow_graph.go`.
Authored ConfigMap configuration, Service annotations, resource settings and
NetworkPolicy selectors remain saved intent. Secret key names and environment
key names are supported; literal Secret/environment values, raw manifests,
credentials, arbitrary plugin/cluster-scoped nodes and unknown fields fail.
Known canvas runtime caches are stripped only at their exact schema locations;
authored ConfigMap/annotation keys with similar names are preserved. Every node
explicitly names the immutable parent namespace. There is no inferred/default
namespace and no attempt to authorize by an old cluster name.

Versions use the existing page/limit API and fully validated embedded snapshots.
Snapshot creation, metadata editing and restore return `{version, workflow}` so
the caller receives the new parent revision. Restore creates a new snapshot and
counter in one parent replacement. Compare reads only those positive snapshots;
it never consults old separate collections. All supported authority reads and
mutations use finite durable attempted/completed audit records, with no graph,
configuration, credential, runtime output or node identifiers in audit metadata.

Old personal `/workflows`, versions/history/SSE, global workflow dashboard/search,
background consumers and pod-log compatibility are retired in every mode. Hosted
outer safety gates may reject those surfaces before the retired handler. The
canonical workspace definition family remains independent of those old routes.

Existing assigned drafts without explicit attribution are not automatically
rebound. GET `/workflows/legacy` returns only original-owner ID/date/revision and
status metadata for unassigned rows or unattributed rows already in this exact
workspace. Any unrestricted current role can preview/archive its own row;
restricted membership cannot infer a namespace for legacy data. Shared/foreign
owners and assignments in another workspace are excluded. No old name, graph,
cluster selection or runtime result is exposed in preview.

POST `/workflows/migrate` requires unrestricted owner/admin AND original
ownership. Supply `workflow_id`, a fresh `name`, explicit `environmentId` and
`namespace`, plus fresh `nodes` and `edges` (empty arrays are valid). This is an
explicit SAME-ID replacement: the old parent graph/history/runtime metadata is
erased and v2 starts a fresh initial snapshot. Old separate versions/runs remain
inaccessible and are not copied or relabelled. The UI must disclose the history
reset before the action. POST `/workflows/legacy/{id}/archive` replaces an eligible
raw parent with bounded original-owner metadata and a permanent receipt. Both use
legacy `If-Match: 0` and UUID replay protection; archived legacy revision is 1.

Persisted legacy operation/read leases, pending migration, running child rows and
conflicting child workspace ownership quarantine replacement/archive. They are
never cleared automatically, even after a restart. Old lease acquisition helpers
are inert. Operator reconciliation must first stop every potentially old Core
instance and independently prove its former operation stopped. Keep backups and
the original attribution record; elapsed time is not reconciliation. Rollback
must retain the workspace exclusion fence and must never automatically remove
ownership. Core and UI must be upgraded together for the v2 required fields,
public revision and stable mutation keys.

Actual Mongo tests use a generated disposable DB only:

```powershell
$env:WORKFLOW_TEST_MONGO_URI = 'mongodb://127.0.0.1:27913'
go test -p 1 ./services ./handlers -run WorkspaceWorkflow -count=1
```
