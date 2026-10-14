# Personal workspace inbox

The personal inbox requires an explicit workspace and a password/session identity.
Every current member, including a viewer with namespace grants, can follow only
their own currently permitted canonical Observe rules and change only their own
read state. API tokens cannot access this family. Outbound notification channels
and shared alert acknowledgement or manual closure remain separate decisions.

The finite sources are canonical Pod `Failed` and Job failed-count occurrences.
Items contain validated source identities and positive facts. They do not contain
creator-controlled rule names, descriptions, source logs, arbitrary links,
credentials, legacy messages, deployment claims or outbound delivery results.
The original durable event remains the evidence; no copy or fanout worker exists.

`GET /v1/api/workspaces/:workspaceId/inbox/items` returns a bounded snapshot and
counts for the current permitted followed population. Optional `environmentId`
and `namespace` filters narrow both items and counts. Pagination is tied to that
same population, personal state revision and current membership grants. A change
returns a conflict and requires a fresh first page. Browser polling replaces the
old user-only in-memory SSE queue.

`GET .../inbox/follows` returns the caller's current permitted follows and quotas.
`PUT .../inbox/follows/:ruleId` accepts exactly `{ "enabled": true|false }`.
Enabling records a fresh Mongo server-time boundary and never includes earlier
events. Disabling hides that rule's personal projection. Re-enabling starts fresh
without replaying the disabled interval. Legitimate already-followed historical
facts remain accessible after Agent revocation or rule disable/archive while
membership namespace grants still permit them. Shared alert history is separate.

`POST .../inbox/items/:eventId/read` accepts `{}` and marks one currently eligible
canonical occurrence read. `POST .../inbox/mark-all-read` accepts only
`{ "snapshot": "<markAllToken from items>" }`. Its five-minute HMAC token binds
the exact eligible event IDs, filters, cutoff, recipient, workspace, grants and
personal revision. New events and delayed pre-cutoff inserts cannot silently
become read: a changed exact population returns a conflict. Reading does not
acknowledge or resolve the shared alert.

There are 32 lifetime distinct rule follows, 4,096 permanent read IDs and 512
permanent mutation receipts per workspace and recipient, within a 256 KiB Mongo
document. All state mutations require the current `If-Match` revision and a UUID
`Idempotency-Key`. Exact retries reuse the original revision, key and request;
reuse for another operation conflicts. Receipts are never evicted. The final
512th receipt is reserved for `POST .../inbox/pause {}`, which permanently disables
all personal follows. Paused state is terminal; read-only counts and metadata
remain available. Mutation state and receipt commit together under one revision
CAS and a bounded current-membership fence shared across Core processes.

Legacy global `/user-notifications` REST, counts, mutations and SSE return 410
in Community; hosted mode also blocks that legacy family before authentication.
Legacy workflow execution no longer produces user-only notifications. A current
unrestricted member of any valid role can list only their own bounded legacy
metadata at `GET .../inbox/legacy` and archive one original revision-0 row using
`POST .../inbox/legacy/:legacyId/archive {}` with its own key and `If-Match: "0"`.
Metadata exposes only ID, safe dates, read state and revision. Archive erases all
freeform fields, preserves the original owner and a durable single-operation
receipt, and leaves the row unassigned. Restricted members cannot prove legacy
namespace attribution and cannot list or archive it. No migration guesses an
old notification into canonical workspace evidence.
