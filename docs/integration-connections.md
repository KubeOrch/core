# Integration connections

Connections are workspace scoped. Owner/admin interactive sessions can create,
rename, replace credentials, run a provider check and remove a connection. API
tokens can read allowed workspace connections; secret mutations require a user
session. Environment-restricted tokens continue to fail closed on integration
reads because the current read policy has no complete environment attribution.

The shipped adapter is OpenCost. Direct mode uses an administrator-approved HTTPS
host in `OPENCOST_ALLOWED_HOSTS` and credentials `baseUrl`, `currency`, and optional
`token`. Agent mode uses immutable `agentRegistrationId` and `environmentId`, plus
`currency` alone; the registration must belong to the workspace/environment and
have `costs.read`. The Agent owns its local provider endpoint. Other provider names
remain unsupported; an unknown name does not imply an implemented adapter.

Configure encryption through `KUBEORCH_ENCRYPTION_KEY` or `ENCRYPTION_KEY` in the
loaded YAML configuration. Missing configuration rejects credential writes. No
fallback key is used. Stored credentials are encrypted and never returned in API
responses, audit events or connection lists.

The UI journey is **Integrations > OpenCost connections**. A direct credential
replacement requires the full endpoint and currency. Omitting a token from that
replacement removes the previous provider token. Rename preserves credentials.
The provider, transport, registration and environment cannot be changed in place.

After reading the connection, send its numeric `revision` as `If-Match` and a
fresh `Idempotency-Key` for PATCH, POST `/:integrationId/test`, or DELETE. The
creation endpoint also requires an idempotency key. Lifecycle retries reuse the
original key, revision and body. Concurrent stale writes return 409; refresh before
starting a new change. Legacy documents start at revision zero. CORS permits
`If-Match` so the same flow works between separately hosted UI/Core origins.

Mutations atomically compare the revision and persist a receipt in the same
document. Receipts expire after 24 hours and permit 128 active mutations per
connection; exceeding that capacity returns 429. A stale revision cannot repeat
an action after receipt expiry. An identical replay returns current safe state,
which may include later health or a revoked tombstone. An audit-completion failure
may follow a committed mutation; retry the same request or read its current state.

Removal is irreversible for that connection identity: encrypted credentials,
capabilities and permissions are erased, the status becomes disconnected, and a
`revokedAt` tombstone is retained. Lists omit it; GET and a consumed creation-key
replay can return the redacted tombstone. Update/recheck cannot restore it.

Cost queries/discovery verify the current revision after provider I/O. Private
tasks additionally bind connection identity/revision and validate before enqueue,
delivery, completion and result consumption. Rotation/removal makes old results
unavailable. An already issued read may reach the provider; no late result can
write health or restore credentials. Claimed jobs keep their existing bounded
deadline/lease cleanup instead of being reassigned.

Status is the normalized last check: healthy, degraded, disconnected,
unauthorized or unsupported. Provider bodies and error details do not enter the
connection response. Only the test endpoint persists another check; GET discovery
does not overwrite connection state. Adapter health is bounded by revision CAS.
This implementation is not proof of a real provider's allocation reconciliation.

Validation includes memory and actual opt-in Mongo lifecycle, legacy revision,
concurrent CAS, restart replay, persistence failure, ambiguous retry, credential
erasure, cross-workspace/role/token denials, audit confidentiality and late direct
or private result rejection. Set `KUBEORCH_INTEGRATION_TEST_MONGO_URI` to a
disposable Mongo instance; tests create and drop randomly named databases.
