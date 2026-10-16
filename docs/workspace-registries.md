# Workspace registry credentials

Use the session-only `/v1/api/workspaces/:workspaceId/registry-credentials`
family in Community and Hosted. Each finite read/mutation and replay proves
current unrestricted owner/admin membership, role, scope and revision inside
the service under the shared workspace policy fence. API tokens, restricted
members and zero-workspace scope cannot manage credentials. Hosted supports
management and explicit approved tests; local builds remain unavailable there.

GET collection returns `{registries,pageInfo}`, default20/max50 positive metadata
items. Signed expiring cursors bind actor/workspace/membership/role/scope,
page size and purpose. GET `/:id` returns metadata. No stored username/password,
configuration, ciphertext, arbitrary error or provider response enters JSON.

POST collection accepts `{name,registryType,registryUrl?,credentials:{username,
password}}`, `If-Match: 0` and a nonzero canonical UUID `Idempotency-Key`.
PUT `/:id` requires complete fresh credentials and current numeric If-Match.
DELETE `/:id` clears the secret and retains a terminal metadata/receipt tombstone.
All mutations require both headers and have permanent actor/operation/revision/
payload-bound receipts. Exact replay requires current authority; changed input
or revision with the same key conflicts.

POST `/:id/test` has no body and consumes one durable attempt before outbound
work. HTTP200 returns `{registry,attempt:{status,code}}`, with status `succeeded`,
`failed` or `unknown`. Exact replay never calls the provider again. Unknown
network/provider results retain a claim for operator reconciliation. Creation
and rotation never probe automatically. Custom Basic probes require an anonymous
401 challenge then authenticated200; reachability is not authentication.
Docker Hub, GHCR and custom Basic are supported; ECR/GCR/ACR remain unavailable.

Limits are128 lifetime parents per family/workspace including revoked/preupgrade
assigned rows,1MiB BSON per parent and256 permanent receipts. The final receipt
slot is reserved for terminal revoke/archive. Cross-instance use claims exclude
rotation, revoke and replacement. Ambiguous, malformed, nonexpiring and expired
uncertain claims are never automatically cleared because time elapsed.

GET `/legacy` exposes only current unrestricted original-owner
`id/revision/createdAt/updatedAt/status` metadata for unassigned or same-workspace
preupgrade rows. Any unrestricted original-owner role may POST
`/legacy/:id/archive`. POST `/legacy/:id/replace` additionally requires current
target owner/admin and explicit complete new credentials. Both use current
If-Match plus UUID. Replacement keeps the ID, advances the old revision and
copies no old credentials/config/receipts. Foreign-workspace parents and
uncertain use claims cannot be reassigned or auto-cleared.

Encryption binds record/original-owner/workspace/provider/origin. Missing/wrong
keys, copied ciphertext and plaintext fallback fail closed. Historical backups
may contain old plaintext and need separate retention/access handling. Never
remove attribution or downgrade to code without these fences to roll back data.

Custom origins require exact operator `REGISTRY_ALLOWED_ORIGINS` approval. No
userinfo/path/query/fragment/routing headers are accepted. DNS answers are checked
and pinned with normal TLS verification; proxies and redirects are disabled.
Deadlines/responses are bounded. Docker Hub/GHCR retain fixed official token
realm/service/probe relationships and public DNS protection.

Builds retain explicit `{kind:"registry",id,revision}` references and bounded
server-only `WithBuildRegistry` callbacks. Correctly encrypted, explicitly
attributed preupgrade rows may continue only under current actor/revision/use
claims. No user-only/plaintext/default/image-lookup fallback exists. Replacement
advances revision so captured old references conflict. Independent pushed-manifest
digest/media/structure verification remains required; management does not build
or deploy resources.

Historical workspace `/registries` aliases return authenticated410 before
membership/body/audit/credential work. Community personal `/registries` and
`/admin/registries`, old public service/repository methods and image-pull callback
are inert. Hosted retains its outer403 legacy gate. Historical OpenAPI schemas
stay deprecated and unchanged. UI forms are write-only and retain exact uncertain
retry data only in memory, clearing on success or context change.
