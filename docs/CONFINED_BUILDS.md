# Confined Community builds

Builds belong to a saved workspace application and image-bearing workload component. Start,
cancel and publication retry require a current unrestricted owner/admin session;
API tokens cannot use these endpoints. Read sessions require current application
environment/namespace grants. Hosted mode refuses source execution at the service
boundary. Legacy `/builds` execution is retired, including direct service calls and
old queued jobs, because those records have no canonical application authority.

`POST /api/workspaces/{workspaceId}/applications/{applicationId}/builds` accepts
only `componentId`, `expectedApplicationRevision`, approved HTTPS `sourceUrl`, a
full lowercase 40/64-character `sourceCommit`, relative `contextPath` and
`dockerfilePath`, relative `imageRepository`, and
`registryCredential: {kind: "registry", id, revision}`. `Idempotency-Key` is
required. Branches, tags, raw credentials, build arguments and Nixpacks are
unsupported. Read/list returns only structured stages and immutable provenance.
Cancel/publish use an empty body and current numeric `If-Match` revision.

Execution is disabled by default. An operator must provide a local Community
Docker driver and explicitly set `KUBEORCH_BUILD_ENABLED=true`,
`KUBEORCH_BUILD_SOURCE_ALLOWED_ORIGINS` (comma-separated exact HTTPS origins),
optionally `KUBEORCH_BUILD_SOURCE_CA_FILE`, and a trusted local
`KUBEORCH_BUILD_DOCKER_HOST` (`unix://` or `npipe://`). Optional
`KUBEORCH_BUILD_GIT_BINARY` / `KUBEORCH_BUILD_DOCKER_BINARY` select trusted installed
executables. Driver preflight and Mongo index setup must succeed. The stock Core
container does not contain a Docker CLI/buildx driver or a mounted Docker socket;
its source build capability remains unavailable. Native driver runtime evidence
does not establish production-container driver support.

`GET /api/runtime-capabilities` always reports `workspaceBuildsAvailable` and
includes `builds` among unavailable surfaces when the Community driver is
disabled, binaries/configuration are absent, or startup daemon/buildx/index
preflight failed. Reads check cheap local configuration and the captured startup
result, without running Docker commands. This keeps source forms closed on stock
Core installations and distinguishes Community setup from hosted restrictions.

The approved origin is an operator trust boundary: Git certificate validation
remains enabled, optional CA files are trusted operator input, HTTPS redirects
are disabled, and URL userinfo/query/fragment/encoded paths are rejected. Explicit
custom CA bundles use Git's OpenSSL backend on Windows with verification enabled.
Git runs with an empty home/config, no credential helpers, no hooks or submodules, and no
alternate protocols. Only the requested full commit is accepted. A bounded bare
repository is exported as regular files into one owned snapshot. Traversal,
links, special files, submodules and platform path aliases are refused.

The Moby Dockerfile parser produces the inspected instruction tree. Custom
frontends/directives, ADD, ARG, ONBUILD, heredocs, RUN flags/secret/SSH/cache mounts,
network overrides and external COPY sources are rejected. COPY permits only
local snapshot paths or prior stages, and literal `--chmod=0755`/`0644` (including
three-digit forms). FROM accepts `scratch`, or an immutable sha256 image whose
registry hostname appears in `KUBEORCH_BUILD_BASE_IMAGE_ALLOWED_ORIGINS`.
No Core host command evaluates source files. RUN executes only inside the
operator's Docker builder, with build network disabled and no supplied secrets,
auth or host entitlements. A dedicated builder/daemon with operator resource and
storage quotas is needed for hostile or high-volume source: a shared Docker
daemon's global storage/kernel isolation is not established by these checks.

Limits: 10-minute execution deadline; four running jobs per Core instance; one
active job per workspace; 10,000 archive entries; 64 MiB source; 128 MiB Git
storage checked during fetch every 200 ms (monitoring can overshoot between
checks); 64 KiB Dockerfile; 256 MiB final image; 8 MiB discarded command output.
All user-visible progress is a closed stage/code, not stdout/stderr. Client
environment omits host credentials, proxies and Git/Docker user configuration.
Registry auth is written only after build into a separate private push config;
the credential lease blocks revision changes throughout use. Cleanup removes
only the owned temporary directory and server-generated job tag, with a bounded
image removal deadline. Cleanup failures may require operator recovery; shared
builder cache is controlled by daemon quotas rather than deleting other jobs'
cache.

Mongo's clock fences renewable job claims, cancellation and completion across
Core instances. Current initiating membership and application revisions are
checked at stages and every two seconds during execution. Lease expiry fails a
job and never automatically rebuilds or repeats an uncertain push. A durably
recorded registry-verified digest can retry only idempotent publication.
Publication holds current workspace/application mutation fences, produces
Artifact, immutable desired revision, Release and Plan for review, and never
updates the live application/workflow or applies the Plan.

`BUILD_TEST_MONGO_URI` enables disposable Mongo claim tests. The opt-in
`TestLiveConfinedBuildExecutorClonesBuildsPushesAndReadsRegistryDigest` uses
`BUILD_LIVE_FIXTURE_DIR` and `BUILD_LIVE_DOCKER_HOST` to exercise actual controlled
HTTPS Git, native Docker build/push and independent registry manifest reads. No
external source credentials or live deployment authority are required.

