# Workspace workflow definitions and explicit legacy migration

Workspace workflows are an incremental tenancy migration. Definitions, versions
and run-history reads are available at `/v1/api/workspaces/{workspaceId}/workflows`.
Interactive sessions are required. `workflows:read` permits all active roles;
`workflows:write` permits owner, admin, operator and legacy member. API tokens
cannot use these operations yet because a workflow has no attributable environment.
The canonical URL and current membership determine authorization; body workspace
or owner fields are rejected. Viewer responses carry `can_edit: false`.

Community `/workflows` remains available for unassigned, owner-only records.
Assigned and pending records are excluded from legacy workflows, versions, runs,
build image updates, imports, diagnostics, search, dashboard counts and watchers.
The separate hosted safety policy disables legacy surfaces in hosted mode.
This slice does not make all other legacy objects workspace-isolated.

Definitions are detached from legacy clusters. Creating, saving, cloning,
publishing, archiving and deleting a scoped definition perform no Kubernetes
operations. `run`, live `status/stream`, diagnostics and fixes authorize the
object, then return HTTP 409 `workspace_cluster_migration_required`. Actual
execution requires the next cluster/environment/namespace ownership slice.

Versions are persisted under the workspace parent to atomically commit snapshot,
counter and restore on standalone MongoDB. Every mutation uses a monotonic private
storage revision to reject concurrent stale writes, including writes sharing one
BSON millisecond timestamp. History allows at most 100 versions and the entire
BSON document at most 12 MiB, below Mongo's 16 MiB limit. Requests are limited
to 1 MiB. A limit is HTTP 409 `workflow_history_limit`; reload on
`workflow_conflict`. The workflow audit wrapper permits bounded 32 MiB JSON
responses because a restore returns both graph and snapshot. Other audited
operations retain their existing 1 MiB response limit.

Migration is never inferred from membership or run automatically at startup.
The original legacy owner must also hold owner/admin membership in the explicit
target workspace. Read `/workflows/legacy` under that workspace to select an owned
source, then POST `/workflows/migrate` with `{"workflow_id":"<source id>"}`.
The UI presents this choice in the selected workspace workflow list. Migration
moves the definition and owned history and clears the active legacy cluster link.
The original cluster name remains private migration metadata for reconciliation;
no Kubernetes resource is deleted. Another target cannot reassign a migrated ID.

Migration uses a durable visibility fence. A conditional claim stores workspace
ownership and `migration_pending: true`; both route families hide that parent.
Children are assigned, the complete history is copied, and only then does the
parent become visible. A failed or interrupted operation stays quarantined.
Retry the same source and workspace as its original owner to resume; an already
finished retry is idempotent. Conflicting child ownership is rejected. Oversized
legacy histories are rejected before claim and checked again before activation.

Finish legacy runs and close SSE streams before migration. Execution, cleanup,
fixes and version insertion acquire durable mutation leases. SSE and diagnostic
reads acquire shared leases that can coexist with execution. Migration cannot
claim while either lease exists; historical running rows are rejected too.
Local watchers stop after claim; new legacy watchers recheck the ownership fence.
General cross-instance legacy stream/cache/job tenancy remains a separate P09 gate.

Before migration, back up workflows, workflow_versions and workflow_runs and
record the explicit mapping. To recover a crashed lease, stop every Core instance
that could still run that operation, reconcile actual cluster state, and remove
only the stale `legacy_operation_id` or corresponding `legacy_read_leases` value.
Leases intentionally have no automatic expiry: elapsed time does not prove an
old process stopped mutating Kubernetes. Do not clear a live lease.

Code rollback must retain the legacy tenancy fence. Data rollback requires a
maintenance window, the recorded mapping, backup comparison and confirmation that
no workspace writes occurred afterward. Never automatically unset ownership.
Pending errors can be repaired and resumed; conflicting records remain quarantined
until an operator resolves their ownership. Preserve original snapshots and backups.

Local acceptance uses a disposable database and removes only that generated DB:

```powershell
$env:WORKFLOW_TEST_MONGO_URI = 'mongodb://127.0.0.1:27113'
go test ./services ./handlers -run WorkspaceWorkflow -count=1 -v
go test ./...
go vet ./...
```

HTTP/Mongo acceptance covers two-workspace ID substitution, viewer writes,
inactive membership, session-only token rejection, immutable owner/workspace,
CRUD/version/restore/diff, runtime rejection, original-owner migration, conflicting
children, competing targets, durable pending retry, active operation/read fences,
legacy indirect paths, same-millisecond stale writes, near-limit persisted
snapshots and an audited restore whose response exceeds 1 MiB. UI tests cover
explicit Community versus workspace routing, tenant-preserving navigation,
late-response rejection, canvas remount and transient secret/environment clearing.
