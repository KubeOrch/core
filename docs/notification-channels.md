# Encrypted notification channels

Notification channel configuration is write-only. MongoDB stores AES-GCM
ciphertext for the entire provider configuration, including URL paths, chat IDs
and custom header values. Authenticated encrypted content binds the channel ID,
original owner, workspace and provider. Responses include only channel metadata,
revision, `credentialsConfigured` and `requiresCredentialReplacement`; no saved
config, ciphertext or partial secret appears in JSON. Encryption uses
`config.GetEncryptionKey()` (`KUBEORCH_ENCRYPTION_KEY` when loaded via environment).
Missing or incorrect keys fail closed. Back up the key separately; changing it
requires explicit credential replacement, not automatic plaintext fallback.

Community `/v1/api/notifications/channels` retains original-user management for
unassigned channels. Workspace routes are
`/v1/api/workspaces/{workspaceId}/notification-channels`. Every workspace
operation, including metadata reads, requires a session and owner/admin role.
Canonical membership middleware selects the tenant; body/header workspace or
owner fields are rejected. API tokens, members, operators and viewers cannot
manage these workspace-global destinations. Hosted legacy routes remain blocked.

- GET collection, GET `/{id}`: redacted metadata (`Cache-Control: no-store`).
- POST collection: `name`, `type`, complete `config`, optional `enabled`.
  Required `Idempotency-Key` is scoped to original actor and workspace. Reusing
  the same key/payload replays the encrypted original response with
  `Idempotency-Replayed: true`. Different payload is HTTP409. Revoked/migrated
  keys remain consumed by durable tombstones and return HTTP409; they cannot
  recreate a removed destination.
- PUT `/{id}`: `If-Match` current numeric revision, `name`, `type`, optional
  `enabled` and `config`. Omitted/null config retains existing encrypted config
  only for the same provider. An explicit empty object is an invalid replacement.
  Rotation supplies the complete replacement config; masked strings have no
  special meaning. Retention never reads a legacy plaintext config.
- DELETE `/{id}`: `If-Match`; tombstones and removes encrypted/plaintext config.
- POST `/{id}/test`: `If-Match` and `Idempotency-Key`; sends a fixed test message
  to the configured destination. Disabled or plaintext channels cannot send.
  A send attempt consumes a revision, even on provider failure. Refresh after
  every result and do not automatically retry: a network failure can be ambiguous.
- GET `/legacy`: the caller's unassigned Community metadata only.
- POST `/migrate`: `If-Match` source revision and `id`, `name`, `type`, complete
  replacement `config`, optional `enabled`. The original owner must also be an
  admin/owner of the target. A single conditional Mongo update encrypts the new
  config, unsets plaintext and assigns workspace ownership. Migration defaults
  disabled. The legacy routes and legacy alert workers immediately exclude it.

Existing plaintext records are never decrypted, returned or sent. Explicit
replacement on the original Community route or explicit workspace migration
unsets the plaintext field atomically. Take a controlled backup before migration;
historical Mongo backups still contain old plaintext and require separate
retention/access remediation. Never downgrade code to a version without the
ownership/encryption fences; never unset workspace ownership to roll back data.

## Approved outbound destinations

Operator configuration `NOTIFICATION_ALLOWED_ORIGINS` is a comma-separated list
of exact origins, e.g. `https://alerts.example.com` or
`http://127.0.0.1:31119` for a disposable local fixture. A tenant request cannot
modify it. Private origins and HTTP require this explicit approval. HTTPS public
Slack, Discord, Telegram and PagerDuty API origins are approved by default.
Teams and generic endpoints require explicit operator origin approval. Approval
is a decision to send credentials to that origin; review it before adding one.

The transport has no ambient proxy, rejects redirects and URL userinfo, resolves
DNS and pins the checked address while preserving TLS hostname verification.
Unapproved origins, private default-provider DNS, multicast, unspecified and
link-local addresses are rejected. Generic custom headers permit `Authorization`
and ordinary `X-*` headers; proxy/forwarding/routing headers are rejected.
Provider/network/database errors are mapped to fixed safe HTTP messages. Remote
response bodies, secret URL paths, tokens and full configs are never logged.

## Concurrency and delivery boundary

All servers use one Mongo channel record. Delivery atomically validates owner,
unassigned/workspace ownership, enabled state, encrypted-only config and revision,
then consumes a revision/replay receipt and a random delivery claim. Rotation,
revocation and migration reject active claims. A 30-second claim exceeds the hard
10-second request deadline. Claim issuance and expiry use Mongo's server clock,
so Core instance clock skew cannot prematurely reclaim a live send. A
canceled/stalled worker cannot start a new request
after that deadline. A crash leaves a claim until expiry. The latest 128 receipts
are retained; older requests remain fenced by their already-consumed revisions.
Release updates match the random claim token so an old worker cannot clear a new
claim. Each real attempt changes revision; failed persistence performs no send.

An already transmitted HTTP request cannot be recalled. Rotation/revocation must
refresh and retry after the bounded active operation completes; HTTP409 is not
success. Provider acceptance after an ambiguous network error needs manual
reconciliation. Delivery is at most once per expected revision, not a guarantee
that the provider processed the message exactly once.

Legacy alert rules/events lack workspace and namespace attribution. Their
automatic dispatch may use only enabled, unassigned channels owned by the same
original user; it uses the same encrypted delivery claims and approved transport.
Canonical source ownership is checked before alert persistence/SSE and again
before queued outbound delivery. Workflow sources acquire a shared read lease
that blocks workspace migration during the send. A crashed workflow read lease
requires the quiesced operator reconciliation documented in workspace-workflows.md;
it must not be removed merely because time elapsed. Cluster/resource sources must
resolve to a currently accessible unassigned Community cluster. There is no
direct-cluster migration in this slice. Workflow aggregate alerts without a
canonical workflow ID now fail closed instead of combining other owners' runs.
Hosted mode disables legacy background delivery as well as its HTTP routes.
Workspace automatic delivery stays unavailable until scoped rule/event/resource
authorization exists. Admin test sends a fixed message without resource content.

Acceptance uses disposable Mongo and local HTTP receivers only:
`NOTIFICATION_TEST_MONGO_URI=mongodb://127.0.0.1:27114 go test ./services -run Notification -count=1`.
