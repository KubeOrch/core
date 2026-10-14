# Workspace import jobs

`/v1/api/workspaces/{workspaceId}/imports` accepts **uploaded Compose YAML only**.
The input is raw UTF-8, at most 256 KiB; JSON requests are limited to 512 KiB.
Choose an existing workspace Environment and a literal Kubernetes namespace.
Current owner/admin sessions with unrestricted membership can start, cancel,
explicitly replace legacy sessions and create reviewed Application drafts.
Current members may read only jobs within their environment and namespace
grants. Tokens are excluded. Every read reloads membership and checks the
canonical Environment before returning data.

The supported subset is closed: `services`, optional `version` and `name`;
service `image`, container-only `ports`, sequence `depends_on`, and
`deploy.replicas` (1–10). Limits are 32 services, 16 ports and dependencies per
service, 24 YAML levels, 8192 nodes and 4096 bytes per scalar. Names start with
a lowercase letter; namespaces may start with a digit. Host port mappings,
volumes, environment values, secrets, builds, commands, mounts, profiles,
anchors, aliases, merge keys, duplicate keys, custom tags, interpolation and
multiple documents are rejected explicitly. Images are normalized references;
tags remain mutable and image contents are not verified. Dependencies are
review information and do not enforce Kubernetes startup order.

Start uses `POST /imports` with `{environmentId, namespace, fileName,
fileContent}` and a canonical nonzero lowercase UUID `Idempotency-Key`.
The response is `{workspaceId, import}`. Poll `GET /imports/{importId}`;
there is no import SSE or raw log stream. States are `queued`, `running`,
`completed`, `failed`, `cancelled`. Errors use fixed codes and never contain
source or parser details. The collection defaults to 25 jobs per page and
allows at most 50. Its opaque cursor is bound to workspace, caller and current
grant revision; a changed grant requires starting pagination again.

Input is encrypted with bindings to job, workspace, Environment, creator,
namespace, filename and source digest. Terminal transitions discard it.
Completed analysis contains only positive service summaries, warning codes
and generated Deployment/ClusterIP Service draft manifests. Core regenerates
the allowed manifests and verifies their canonical digest before exposing or
publishing a persisted result.

`POST /imports/{importId}/cancel` accepts `{}`, the current job revision in
`If-Match`, and an operation UUID. Cancellation of a running job is durable;
another Core instance sees it through the database. A queued cancellation is
immediately terminal. Cancellation that loses to completed publication returns
a conflict rather than promising a cancelled result.

`GET /imports/legacy` exposes only the original user's unassigned identifiers,
revision and creation time. It is limited to 100 records and fails explicitly
on overflow. `POST /imports/migrate` additionally accepts `legacyId`, fresh
source and the original legacy revision (zero for old rows). It atomically
replaces that same ID exactly once. Old URL, branch, analysis, errors and extra
raw fields are erased. Stored old analysis is never trusted or copied. Another
user cannot replace the row; assigned rows have no legacy fallback.

After reviewing analysis and its warnings, use
`POST /imports/{importId}/draft` with `{name, description, analysisDigest}`, the
reviewed completed revision in `If-Match`, and an operation UUID. Core assembles
managed nodes from the stored manifests and creates one **new Application
draft** in the job's canonical Environment. Client manifests and analyses are
not accepted. A permanent reservation binds the first publication actor,
name, description, digest and operation. Other keys or actors conflict.
Retries use a stable server creation identity and converge on one Application,
including after a lost write. `createdBy` on the job is its import creator;
Application `createdBy` is the first publication actor. An exact replay reads
the current Application, which may subsequently have been edited or archived.
No workflow merge, cluster execution, build promotion or deployment occurs.

There is one active job per workspace, at most four executing jobs per Core
instance, a 60-second analysis deadline and a 30-second Mongo-clock claim
renewed every two seconds. Restart preserves queued jobs. An expired running
claim fails without rerunning analysis. Malformed queued records are
quarantined before source decoding; invalid or missing running leases also
fail. Oversized readable records produce an explicit unavailable response.
Extra corrupted fields may require operator repair; failure never converts
them into trusted output.

Management writes and final completion use the existing workspace policy
fence. Operation deadlines are shorter than that fence and publication claim.
Uncertain database writes retain claims until database-clock expiry. Preserve
the original UUID and reviewed revision, read current state and retry the
same operation after expiry. Core does not assume Mongo transactions and does
not roll back an ambiguous Application creation.

The six global `/v1/api/import` handlers return HTTP 410 in Community mode.
Their service entry points are inert fail-closed compatibility stubs with no
DB, Git, Nixpacks, workflow or SSE executor. Hosted mode keeps its existing
unavailable legacy-surface response. Git URLs and automatic source detection
are outside this supported subset.
