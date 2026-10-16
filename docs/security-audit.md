# Account and platform security evidence

Architecture decision, October 16, 2026: account authentication and platform
settings have an identity boundary independent of workspace membership. They
must not use a fabricated workspace ID or expose one account's evidence through
another account's workspace role. Existing workspace AuditEvent storage and API
schemas remain unchanged.

`GET /v1/api/account/security-events` requires a signed interactive session and a
current active account. Its Mongo predicate selects only that exact account's
trusted actor/subject IDs, before document decoding, lookahead or pagination.
There is no account selector. `GET /v1/api/platform/security-events` additionally
loads the account's current platform `admin` role from Mongo; a JWT admin claim,
workspace owner/admin role or API token cannot grant it. Both operations are
available in Community and Hosted. These are additive identity operations; no
global account administration or role mutation is introduced.

Each query accepts only `limit` (default 20, range 1..50), `cursor` (maximum 2,048
characters), a supported fixed `action`, `outcome` (attempted/succeeded/failed),
and RFC3339 `from`/`to`. Duplicate, empty and unknown parameters are rejected.
Ordering is descending creation time then event ID. Five-minute signed cursors
are bound to purpose, current account ID and platform role, account/platform
boundary, every filter and page size. Current active account/role proof repeats
for every page. Responses expose only `items` and `pageInfo`; no totals or
foreign-account metadata are calculated. All authorized rows including the
lookahead must satisfy the positive event schema before any response or cursor
is released. Expired evidence is excluded even before Mongo TTL cleanup runs.

## Recorded operations and privacy

The fixed action set covers registration, password login, token refresh, OAuth
authorize/callback/exchange, profile reads/name updates/password changes, invite
reads/rotation/policy reads/policy updates, and both security evidence queries.
Public authentication-method discovery is static capability discovery. There
is no server logout/session-revocation, account-delete or platform-role-management
endpoint to claim as audited.

Events contain server event/operation IDs and UTC timestamps; canonical UUID
request correlation; an anonymous/human actor type; optional trusted actor and
subject account IDs; and fixed action/outcome/reason labels. They have no
workspace ID, arbitrary metadata, email or email hash, display name, password,
invite material, JWT, OAuth code/state, provider name/error, URL, address, header,
request body or response body. Unknown-email and incorrect-password failures
are anonymous and identical in evidence. Submitted email never selects a
subject. Successful password verification, valid session signature/current-user
proof, account creation, or verified OAuth/one-time exchange may resolve a trusted
account for completion; the earlier anonymous attempt remains anonymous.

Handler logs omit account/invite/provider values and raw database/provider
errors. OAuth state must match its configured callback provider. Failed provider
redirects are explicitly failed evidence despite returning HTTP 307. A failed
account-link write is not reported as a successful OAuth login. Redeeming an
exchange code also requires that its account is still active.

## Durability, bounds and failures

The separate `security_audit_events` collection accepts append-only attempted
and completion rows. A unique operation/phase index prevents duplicate
completion. Majority writes persist an attempt before security side effects;
responses, JWTs, invite material, cookies and redirect headers are buffered until
completion persists. Audited responses and queries use `Cache-Control: no-store`;
failure restores the original safe headers and removes cookies/redirect headers.
Evidence has an explicit 90-day expiry and Mongo TTL index;
there is no public update/delete/suppression API. Queries reject malformed or
oversized authorized evidence rather than returning raw records.

Durable UTC-hour admission counters reserve two event slots before any action:
4,096 anonymous operations/hour, 16,384 authenticated operations/hour and 128
authenticated operations/hour per account. Anonymous admission has an independent
pool and cannot consume the authenticated pool. In-flight completions retain
their reserved capacity when new admission is exhausted. Failed reservations or
attempt writes may conservatively consume capacity; no retry or lease expiry
reopens an operation. Counter rows expire 72 hours after the hour starts, well
after the closed window; this is bounded quota bookkeeping, not credential/use
claim revocation. The event retention plus admission limits bound retained event
volume, subject to Mongo's asynchronous TTL deletion. Existing request rate
limiting remains separate. Exhaustion fails closed with safe 503 before action.

An initial reservation/append failure returns
`security_audit_unavailable` (503), before mutation, token issue, code consumption
or provider calls. A completion failure returns
`security_audit_completion_unavailable` (503), with credentials and redirect
withheld. The mutation or single-use code consumption may already have happened;
read current account/settings state before retrying and restart an uncertain
OAuth flow. Existing auth/settings request and successful response shapes are
preserved; this audit work does not invent idempotency, session revocation,
transactional rollback or an atomic transaction spanning provider/config writes.
An interrupted process can leave a durable attempt without completion; that is
incomplete evidence and must not be converted automatically into success.

Mongo writes and evidence queries have five-second deadlines. Existing account
operations retain their individual timeouts; audit admission holds no Mongo
transaction across provider calls or local configuration writes. Fresh current
platform role proof is required again by each settings handler before use of
configuration. This is current authorization at the operation boundary, not a
claim that identity mutations and configuration writes are one cross-store
transaction.

## Integration and verification

`routes.registerSecurityAudit` installs the finite operation wrapper before
registering auth/profile/settings routes and adds the two identity query paths.
The only shared router edit is `registerSecurityAudit(r)` immediately after
the existing API rate-limiter registration. No workspace audit model change is
required. OpenAPI additions are separate paths and closed security-event schemas;
original Beta auth/settings schemas remain intact, with additional safe 503
failure documentation.

Focused tests exercise initial/completion/panic response withholding, anonymous
failure privacy, signed cursor boundaries, malformed lookahead and current active
account authority. Opt-in actual Mongo tests cover two-instance quota contention,
reserved completion, independent pools, per-account capacity, TTL metadata and
expired-record exclusion, scope before decoding, stale-role/cursor rejection,
actual server write errors before/after a real profile mutation, and production
registration/password/profile/invite/settings plus an owned local OAuth provider.
Set `SECURITY_AUDIT_TEST_MONGO_URI` to disposable Mongo to run them. External OAuth
provider acceptance is outside these owned local tests.
