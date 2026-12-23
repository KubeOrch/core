# Workspace editor extension preferences

Extension preferences control which static node definitions appear in a workspace
editor. Enabling a preference does not install an operator or CRD, detect installed
versions, authorize Kubernetes access, or apply resources. The legacy executor's
static catalogue lookup is separate from preferences and retains its existing
Community execution gates.

`GET /v1/api/workspaces/{workspaceId}/extensions` and `/templates` require a current,
active, unrestricted workspace membership and an interactive session. Viewer,
operator, deprecated member, admin and owner can read. Restricted environment or
namespace memberships cannot read these workspace-wide settings. API tokens are
excluded. Status mutations and migration require the current unrestricted owner
or admin. Database policy fencing serializes each mutation against membership and
grant changes; the ten-second operation deadline ends before the ninety-second
Mongo server-clock fence can expire. Cancelled or unknown-error operations leave
the policy claim quarantined until its ninety-second server-clock expiry rather
than immediately releasing it. This relies on the existing Mongo driver/server
cancellation behavior; it is not a transaction or a guarantee against an
indefinitely pending server write.

`PUT .../extensions/{pluginId}` accepts exactly `{"enabled":true}` or false, a
canonical nonzero UUID `Idempotency-Key`, and `If-Match` containing the current
decimal revision (optionally one pair of quotes). An absent binding has revision0;
the first explicit choice creates revision1. Caller ownership fields, unknown keys,
case aliases, duplicate JSON keys, nulls and trailing JSON are rejected. A conflict
requires a fresh read. Every write uses canonical workspace/plugin identity and
revision CAS, and returns its preference ObjectID for audited attribution.

An operation key is scoped to a workspace/plugin binding. Within that binding it
is bound permanently to actor, expected revision, operation type and payload.
Exact replay returns the original result and `Idempotency-Replayed: true`, even
after subsequent changes. Clients must refresh state after reconciling a replay.
Receipts never expire or get evicted: after128 status operations the binding
returns409 `extension_history_full` for new operations. Existing exact replays and
the permanent migration receipt remain available. Unlimited preference history
requires a future durable compaction protocol; this version does not silently
forget old keys.

`GET .../extensions/legacy` lists only the current original user's unassigned
records, including disabled and unknown catalogue preferences. Unknown catalogue
IDs cannot be migrated. `POST .../extensions/migrate` accepts exactly
`{"legacyId":"<ObjectID>","pluginId":"kubevirt"}`, its legacy revision (0 for
older records), and an operation key. One atomic Mongo update assigns the original
row to exactly one selected workspace, preserving its `_id`, `user_id` and choice.
An occupied workspace/plugin target, foreign original owner, malformed ownership,
stale revision or assignment to another workspace cannot be imported. Assignment
cannot be undone or copied, and there is no legacy read fallback.

During repository initialization, only missing `workspace_id` is normalized to the
zero ObjectID sentinel, which explicitly means unassigned. Both replacement unique
constraints are created before dropping the historical `unique_user_plugin` index:
legacy `(user_id,plugin_id)` when workspace equals the sentinel, and canonical
`(workspace_id,plugin_id)` when workspace is greater than the sentinel. Malformed
null/string ownership stays excluded. Duplicate records, incompatible indexes or
initialization errors disable scoped preference access with503; they are never
silently merged. Stop old Core instances before upgrading: parallel legacy writers
and downgrade to the personal-preference implementation are unsupported.

## Support status

Every catalogue entry carries a `support` object in `GET /plugins`, in
`GET /v1/api/workspaces/{workspaceId}/extensions` and in the extension returned
by the `PUT .../extensions/{pluginId}` and `POST .../extensions/migrate`
mutations. It says whether the
entry has passed the integration contract. `GET .../extensions/legacy` is not
covered: its entries are personal preference rows, not catalogue metadata, and
carry no `support` field, even for known plugins.

| `support.status` | Meaning |
|---|---|
| `experimental` | Authoring extension only; not tested against the integration contract. Default for every built-in entry. |
| `compatible` | Passed the integration contract. Always published with `testedVersion` and `evidence`. |
| `deprecated` | Kept for existing workflows; do not choose it for new work. |
| `unsupported` | Known not to work. |

Optional fields are `reason` (plain text), `testedVersion` (the adapter or
extension version the evidence covers) and `evidence` (a reference such as an
issue, test or document path; never a credential). Text fields are bounded and
reject control characters. Core refuses to start if a built-in entry claims
`compatible` without `testedVersion` and `evidence`. Stored catalogue documents
without a status are read as `experimental`.

Enablement and support status are separate. Enabling an extension means its
nodes are available for authoring in the workspace editor. It does not mean the
operator or CRDs are installed, that the integration is healthy, or that the
entry is `compatible`, and it never changes `support`. Clients must treat a
status value they do not recognize as not compatible instead of failing; later
versions may add values.

## Limits and legacy routes

Lists contain at most512 preference rows; oversized rows above64KiB fail closed.
Catalogue and template metadata are static examples, including catalogue version
strings. `GET /plugins` remains a deprecated static catalogue alias200 without preference
fields or database joins. Other personal `/plugins` preference routes return410 in
every deployment mode;
legacy `/templates` returns only static built-ins. All other legacy family ownership
and execution boundaries remain separate work.
