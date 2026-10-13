# Environment and namespace grants

Workspace membership may contain `accessScope`:

```json
{"environments":[{"environmentId":"<canonical workspace environment ID>","namespaces":["apps","staging"]}]}
```

An absent/null scope preserves existing unrestricted memberships. A present
scope with no environments grants nothing. Environment IDs must be canonical,
nonzero, unique and belong to this workspace. Each environment grant requires
1–100 unique literal Kubernetes DNS namespace labels. Wildcards are invalid.
Owners/admins remain unrestricted and manage grants through interactive sessions.
Clear restrictions explicitly before promoting a member to admin/owner.

Read the member's `accessScopeRevision`, then call:

```
PATCH /v1/api/workspaces/{workspaceId}/members/{memberId}/access-scope
{"accessScope":{"environments":[...]},"expectedRevision":0}
```

`accessScope` and `expectedRevision` are required. Explicit null clears grants;
omission is invalid. Scope and role mutations increment one monotonic persisted
revision. Atomic Mongo predicates fence stale updates and concurrent promotion;
timestamps are not concurrency tokens. Changes are audited. A stale client gets
409 and must reload the member before retrying.

Session users and API tokens resolve active membership on each request. Token
environment IDs and optional `namespaces` intersect current membership; they
cannot expand it. Omitted token namespaces inherit membership, while explicit
empty/null, malformed, duplicate or wildcard namespaces are rejected. Existing
tokens immediately follow membership removal, role changes and narrower grants.

Environment/application lists scan beyond denied rows and expose continuation
only for authorized rows. They expose no denied counts or internal cursors. A
bounded scan that cannot complete returns an error rather than a false end of
the list. Application detail/create/update/archive/export checks every managed
node, the actual capitalized template `Namespace`, raw manifest namespaces,
canonical identity, and supported manifest kinds/API versions. Restricted reads
reject unknown desired-state shapes. Generated manifests are checked again.
Restricted application operations carry a persisted authorization revision to
repository reads and atomic writes; every application update/archive increments
that revision, fencing concurrent replacement by an unrestricted writer. Create
idempotency replays revalidate the returned current application before disclosure.

Cluster inventory reads delegate namespace checks to the authoritative Agent
registration/projection service. New route templates are denied by default;
query/body environment claims never establish ownership. All scoped responses
are `Cache-Control: no-store`. The refresh helper reloads membership for future
streams; no new restricted stream is enabled by this feature. Token streams would
also need token reauthentication before each event.

The current Artifact, immutable Release, Plan evidence, workflow, integration,
notification-destination and cost-aggregate contracts lack complete namespace
attribution. Restricted callers are denied these operations, including application
cost totals that combine namespaces. This intentionally withholds incomplete
totals and immutable evidence rather than inferring namespace ownership from a
current application or caller query. Approved deployment execution stays closed.
Unrestricted existing memberships and tokens retain their existing operations.

Run the Core suite, `go vet ./...`, `go build ./...`, and OpenAPI validation. Set
`SCOPE_TEST_MONGO_URI` to an explicitly disposable Mongo server to exercise live
scope CAS, current membership lookup, promotion races, same-timestamp stale
rejections, and application update/archive authorization fences.
