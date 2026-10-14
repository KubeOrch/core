# Workspace Roles (Beta)

Workspace membership roles are `owner`, `admin`, `operator`, `viewer`, and the
legacy `member`. `member` remains accepted for compatibility and keeps the
previous Beta domain-write behavior; new workspaces may use operator/viewer.
Existing legacy user-owned routes do not become workspace-governed from this
policy and remain outside until their migration features land.

- `owner`: all scoped Beta operations, including metadata/membership writes,
  environment boundary changes, plan decisions and audit history.
- `admin`: owner-level scoped Beta operations except owner-only membership
  transitions and final-owner invariants.
- `operator`: application, artifact, release and proposed-plan writes plus
  approval requests. It cannot change environments, metadata, memberships,
  audit history, or approve plan decisions.
- `viewer`: scoped reads and self token lifecycle only; all domain writes are
  denied before handlers or audit/token last-used side effects.
- `member` (deprecated): existing Beta behavior, including environment writes,
  application/artifact/release/plan proposal writes; it cannot administer
  memberships, audit history or approve plans.

Role checks are server-side and run after canonical active membership resolution
and before scoped API-token checks, token last-used updates, authentication audit,
and action audit wrappers. Each request re-reads membership, so demotion takes
effect on the next request. Unknown scoped Beta routes fail closed. API-token
scope grants and rotations must be a subset of the caller's current role policy;
a role cannot be escalated by a token. This policy is scoped to current Beta
workspace routes and is not namespace-level authorization (P11).

Uploaded Compose import jobs add `imports:read` for current members and
`imports:manage` for owner/admin sessions. Reads additionally prove current
Environment and namespace grants; management requires unrestricted membership.
API tokens are excluded. See [WORKSPACE_IMPORTS.md](WORKSPACE_IMPORTS.md) for the
closed subset, durable lifecycle and reviewed Application draft handoff.
