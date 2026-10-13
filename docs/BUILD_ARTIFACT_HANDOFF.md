# Immutable Community build handoff

A successful source build records the registry manifest's verified SHA-256 digest and full pinned Git commit. The handoff creates an Artifact, a saved immutable desired-state revision, a Release and a **proposed** Plan ready for review. It does not edit the current Application, a legacy Workflow, or any Kubernetes resource. Approval and deployment are separate operations; this slice contains no deployment executor.

The existing Beta Artifact source contract is preserved: a HTTPS repository URL without embedded credentials, query parameters or fragments, plus a full 40- or 64-character commit SHA. No SBOM, provenance, scan, cost estimate or deployment-validation evidence is synthesized. The human-initiated Release uses the existing `manual` source; the Plan uses its existing `managed-build` source. Validation and policy checks are `unknown`, cost is `unavailable`, and self-approval is forbidden.

## Durable publication

`BuildPublication` is trusted executor output, not a HTTP request. It captures the build, workspace, application, environment and component identities; application authorization revision; registry credential ID/revision; pinned source; paths; image repository and verified digest; and initiating user.

The `build_publications` receipt is keyed by build ID. Its complete typed input hash binds retries to the original execution. Stable build-derived IDs identify the Artifact, Release, Plan and `build_desired_revisions` record. An existing identical Artifact may be reused under its existing immutable identity. Receipt stages are `prepared`, `artifact`, `release` and `ready-for-review`. A failure between writes leaves durable progress; recovery resumes using the same identities and never overwrites a Plan decision or rebuilds the image.

Every publication and recovery reacquires current active unrestricted owner/admin membership and the exact canonical application revision. Short Mongo-clock leases fence workspace membership mutations and application updates/archive throughout the handoff. The operation has a 30-second maximum deadline (the build service supplies a shorter parent deadline); leases last 90 seconds, providing time for abandoned work to expire after a process crash. Claim-specific cleanup cannot release another worker's lease. Application mutations during publication return a conflict and can be retried after the write completes. The build service owns the separate job publication/cancellation claim.

An audit attempt is persisted before each Artifact, Release and Plan write. Missing audit storage fails closed. Audit entries contain fixed identities and outcomes, never source credentials, customer manifests or process output.

## Supported desired-state changes

The new immutable snapshot changes only the selected saved component's image to `repository@sha256:digest`. Supported component types are Deployment, StatefulSet, DaemonSet, Job and CronJob. Canonical template components must have the capitalized `templateValues.Image` field. Raw Kubernetes manifests must have exactly one main container; ambiguous container selection, unsupported components, duplicate node IDs, missing images and conflicting top-level workspace/application/environment identities are unavailable. Existing other component images remain unchanged.

Raw snapshot content remains server-side with the same sensitivity as the saved Application. Public build DTOs expose safe identity, status, stage, event metadata and publication IDs. Build reads are joined to the current canonical Application and its current environment/namespace grants. They do not grant access to global Artifact or Plan routes. Restricted readers may see the authorized build result; the UI does not fetch the global Plan preview for them.

## UI behavior

`/dashboard/build` selects a workspace Application and lists its real jobs. `/dashboard/build/new` requires that application selection and a current unrestricted owner/admin session. It accepts a public HTTPS source, full pinned commit, bounded relative context/Dockerfile paths, image repository and stored registry credential reference. Raw build arguments, secrets, branch/tag resolution, Nixpacks and workflow image updates are absent.

Detail pages poll the workspace application build endpoint, request cancellation using the current job revision, and allow a handoff retry for a failed job with a verified image. Completed results show the registry digest, Artifact, Release, immutable revision and Plan ready for review. An authorized read-only preview fetches the actual Plan. Account/workspace changes, logout and unmount discard pending responses and cancel requests; stale results cannot restore data or navigate to an old tenant's job.

The runtime capability gate keeps hosted source builds unavailable. The Core is the authority for membership, namespace, revision and execution policy.

## Verification

Service tests exercise immutable snapshots, unchanged live images, complete replay, each partial-write stage, changed input, missing evidence, current membership/revision checks, audit failure and cancellation. Standalone Mongo tests exercise actual concurrent mutation fences, current revision matching, server-clock expiry, claim-specific cleanup, immutable replay and preservation of a later Plan decision. UI tests exercise typed submission, stable retry keys, account/workspace changes, viewer/hosted gating, current-revision cancellation and a read-only proposed Plan result.

Actual source/registry/Core/UI acceptance is recorded in the root phase report. Published images and production deployment are separate gates.
