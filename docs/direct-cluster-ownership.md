# Explicit Community direct connections

Direct inventory is a separate, Community-only alternative to outbound Agent
Observe inventory. Its namespace-bound IDs cannot be used as Agent registration,
alert, context, cost, workflow execution or Application resource identities.

An operator must configure `DIRECT_CLUSTER_ALLOWED_ORIGINS` with one or more
exact canonical HTTPS literal-IP origins, separated by commas, and configure the
persistent credential encryption key. For example, a disposable local API may
use `https://127.0.0.1:6443` if its certificate is valid for127.0.0.1. The actual
port and CA must match the intended server. No destination is implicitly trusted
because it is private or loopback. A malformed allowlist entry denies the entire
feature. Metadata/link-local/unspecified/multicast destinations remain denied.

`GET /v1/api/runtime-capabilities` exposes `workspaceDirectClustersAvailable`.
It is false on hosted Core and when operator origins or encryption are absent.
All scoped direct operations return503 when that feature is unavailable. This
capability does not enable old global cluster/resource routes or direct execution.

## Connection and credential lifecycle

The workspace path supplies ownership. Each connection has one immutable
environment, one literal Kubernetes DNS-label namespace and one immutable origin.
Only current unrestricted workspace owners/admins, using interactive sessions,
may create, rename, rotate, revoke or explicitly replace a legacy connection.
API tokens cannot use this family. Current members of every valid role may read
metadata and explicitly request inventory within their current namespace grants.

The only accepted credentials are an inline current PEM CA bundle and a static
bearer token. There is no kubeconfig, client certificate authentication, OIDC,
provider execution, credential file, ambient/in-cluster/default credential,
insecure TLS, proxy, personal default or historical share fallback. Ordinary
metadata responses never decrypt credentials. Encrypted payload binding includes
source/workspace/environment/creator/namespace/origin/revision. Renaming reseals
that revision; rotation supplies the complete fresh write-only credential pair.

Use these routes below `/v1/api/workspaces/{workspaceId}/direct-clusters`:

| Method and suffix | Request |
| --- | --- |
| GET and POST `/` | List allowed metadata; create with `environmentId`, `namespace`, `name`, `origin`, `credentials: {caData, token}` |
| GET and PATCH `/{clusterId}` | Read metadata; rename with `{name}` |
| POST `/{clusterId}/rotate` | `{credentials: {caData, token}}` |
| POST `/{clusterId}/revoke` | `{}` permanently erases the credential payload |
| GET `/{clusterId}/resources` | Explicit finite live read with no query parameters |

Names are at most120 UTF-8 bytes. Inputs reject unknown/duplicate fields,
trailing JSON and unsupported structures. Requests are bounded to96KiB. Every
mutation requires a canonical UUID `Idempotency-Key`; all except new creation
also require the current decimal `If-Match` revision, optionally double quoted.
Exact actor/request replay returns the original source's current metadata and
`Idempotency-Replayed: true`, even after later edits or revocation. Reusing the
key for a different request conflicts. Replay never repeats an HTTP inventory
request. Create/migrate do not test connectivity or report a connected status.

Each workspace has32 lifetime connection slots, including revoked tombstones.
Each source has512 permanent operation receipts, without eviction. The last
receipt is reserved for revoke. Source revocation/replay remains possible after
that origin is withdrawn while the global feature remains configured. Removing
all operator origins disables the entire direct feature, including management.
Safe metadata remains readable for a structurally valid withdrawn source; every
credential replacement and live inventory read requires current origin approval.

## Finite live inventory

Each successful read completes four fixed namespace-scoped GET lists: Pods,
Services, Deployments and Jobs. Each uses `limit=129`, accepts at most128 objects
and a2MiB response; any continuation, malformed/duplicate object, denied request
or incomplete kind fails the whole read. Total HTTP time is bounded to10seconds.
TLS verifies the literal IP against only the supplied CA. Redirects, proxies,
client reuse, discovery, arbitrary paths and retry are absent.

The result contains source metadata, observation time and source/namespace/UID-
bound positive facts. It excludes labels, annotations, manifests/specs, container
commands/environment, messages, addresses, Secret/config data and raw errors.
Objects explicitly labeled for another workspace or environment are excluded.
There is no persisted inventory, cache, history, background monitor, watcher,
SSE, logs, exec, resource delete, workload mutation, automatic alert or deployment.

An exact-current-membership workspace policy lease and Mongo-time30-second source
lease serialize reads, credential rotation and revocation across Core instances.
The15-second operation context checks current canonical environment/namespace,
membership and sufficient source lease before decryption/HTTP and again before
returning. Uncertain database/time-out outcomes retain leases until expiry;
clients refresh and retry rather than assuming success. Fixed attempted/completed
audit records cover mutations and explicit inventory reads without payloads.

## Existing personal connections and cached resources

Any current unrestricted member may list and archive only their own original
legacy primary rows through `/legacy/clusters` and `/legacy/resources`. Lists
contain IDs, dates and revision0 only, with bounded limit/cursor pagination.
Restricted membership cannot establish attribution and cannot read legacy rows.
Historical `shared_with`, organization/default names and workflow links grant
no access. Malformed metadata is quarantined rather than legitimized.

Owners/admins may POST `/legacy/clusters/{legacyId}/migrate` with fresh supported
create input, revision0 and a permanent operation key. This exact same-ID replace
erases every old credential/provider/default/share/raw primary metadata field;
it does not copy cached resources or old status into trusted observations.
POST `/legacy/clusters/{legacyId}/archive` or
`/legacy/resources/{legacyId}/archive` with `{}`, revision0 and a fresh operation
key erases the primary row's raw fields and retains a permanent metadata receipt.
Resource archives also keep an internal name derived solely from the immutable
row ID so existing compound unique indexes continue to permit multiple archives
by one owner. This synthetic discriminator is never returned as a resource name;
the original cluster, namespace, type, name and specification are erased.
Separate old access/log/history collections remain inaccessible and are retained;
this is not a claimed atomic multi-collection history deletion.

Global `/clusters`, `/resources`, `/metrics`, direct workflow diagnostics/fixes,
pod logs, terminal tickets/exec and resource SSE are retired in Community too.
Their compatibility helpers/repositories/monitors/watchers construct no clients,
read no credentials or ambient kubeconfig, and start no background work. Generic
terminal ticket primitives remain separate; no direct terminal feature is enabled.

Outbound Agent Observe remains its existing scoped product path, including its
own management, current grants, alert/inbox facts and installation preview.
