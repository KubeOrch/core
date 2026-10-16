# Workspace notification destinations

Use session-only `/v1/api/workspaces/:workspaceId/notification-destinations` in
Community and Hosted. Every finite management read/mutation and replay proves
current exact unrestricted owner/admin membership, role, scope and revision
inside the service under the shared policy fence. API tokens, restricted callers
and user-only scopes are unsupported.

GET collection returns `{channels,pageInfo}`, default20/max50 positive metadata
items, with signed actor/membership/page-size/purpose cursors. GET `/:id` returns
metadata only. Configuration, URL paths, headers, tokens, ciphertext and partial
secrets never enter JSON/errors. AES-GCM binds record/original-owner/workspace/
provider; wrong/missing keys, copied ciphertext and plaintext fallback fail closed.

POST collection uses `{name,type,config,enabled?}`, `If-Match: 0` and a nonzero
canonical UUID `Idempotency-Key`. PUT `/:id` requires complete fresh config and
current numeric If-Match plus UUID. DELETE `/:id` clears config, disables the
destination and retains a terminal tombstone. Replies use `{channel}`. All
mutations have permanent payload-bound receipts and current authority on replay.

POST `/:id/test` accepts no body. A durable attempt is consumed before sending
a fixed test message without resource content. HTTP200 returns
`{channel,attempt:{status,code}}`, with status `succeeded`, `failed` or `unknown`.
Exact replay never sends again. Unknown network/provider outcomes retain their
claim for operator reconciliation; no automatic create/rotation test occurs.

Limits are128 lifetime parents per family/workspace including revoked/preupgrade
assigned rows,1MiB BSON/parent and256 permanent receipts with the last slot
reserved for terminal revoke/archive. Use/delivery claims exclude concurrent
rotation/revoke/replacement. Malformed, nonexpiring and ambiguous expired claims
remain quarantined unchanged; elapsed time alone does not authorize cleanup.

GET `/legacy` returns original-owner `id/revision/createdAt/updatedAt/status`
metadata for unassigned or same-workspace preupgrade rows. Current unrestricted
original owners of any role may POST `/legacy/:id/archive`; fresh same-ID
`/legacy/:id/replace` additionally requires target unrestricted owner/admin and
complete new config. Both use current If-Match plus UUID. Replacement advances
the old revision and copies no old secrets/config/receipts. Foreign workspace
records and uncertain use claims cannot be reassigned or auto-cleared.

Supported types are Slack, Discord, Telegram, PagerDuty, Teams and generic webhook.
`NOTIFICATION_ALLOWED_ORIGINS` approves exact origins outside tenant requests.
Private origins/HTTP require explicit approval; public HTTPS Slack/Discord/
Telegram/PagerDuty API origins are approved by default. Teams/generic endpoints
require approval. Transport rejects proxies/redirects/userinfo, checks and pins
DNS with normal TLS, bounds deadlines/responses and permits only Authorization
and ordinary non-routing X-* custom headers. Provider errors remain safe.

Supported Observe alerts keep explicit workspace/source/resource/channel-revision
proof and finite outbox attempts. Private lookup/delivery requires the alert
service's already-held current membership policy proof, avoiding nested claims.
Correctly encrypted, explicitly attributed preupgrade destinations may continue
only through that proof. Replacement advances revision, invalidating old captured
references. Personal automatic sources and user-only fallback are retired.
Management adds no workflow execution, logs, exec or deployment capability.

Historical workspace `/notification-channels` aliases return authenticated410
before membership/body/audit/credential work. Personal `/notifications/channels`
handlers are inert in Community; Hosted keeps its outer403 legacy unavailable
response. Historical OpenAPI schemas stay deprecated and unchanged. Current UI
uses write-only forms and accessible exact uncertain retry. Back up encryption
keys separately; historical plaintext backups need their own retention controls.
