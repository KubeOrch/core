# Agent registration contract

The Core API creates a pending registration scoped to one workspace, optional environment, and namespace. It returns a random enrollment secret once; only its SHA-256 hash is stored. `POST /agent-registrations/{registrationId}/enroll` exchanges that secret for a short-lived session. Sessions carry a copied capability allow-list and are renewed by strictly increasing heartbeat sequence numbers.

Revoking a registration invalidates every session. Heartbeats and command validation fail closed after revocation or expiry. Command envelopes must include a session ID, capability, issued/expiry timestamps, and a strictly increasing sequence. Unknown capabilities, expired envelopes, and replayed sequences are rejected.

Workspace lifecycle mutations are wired into `SetupRouter` behind workspace
authorization. Enrollment and heartbeat require TLS that terminates in Core,
a verified client certificate, and a single certificate URI of the form
`spiffe://kubeorch/agent/{registrationId}`. HTTP requests and forwarded client
certificate headers are rejected. Heartbeats also require `Authorization:
Bearer {credential}`; the session must belong to the certificate registration.

Set `AGENT_TLS_ADDR`, `AGENT_TLS_CERT_FILE`, `AGENT_TLS_KEY_FILE`, and
`AGENT_TLS_CLIENT_CA_FILE` to enable the dedicated TLS 1.3 listener. It exposes
only `/api/agent-registrations/{registrationId}/enroll` and
`/api/agent-sessions/{sessionId}/heartbeat`. The main API keeps its `/v1` routes,
but plaintext requests cannot cross the agent trust boundary. Trust bundles
may contain the current and next CA during rotation. An agent client may
replace its certificate with another valid certificate carrying the same
registration identity; session authorization continues to check registration
revocation on every heartbeat.

Core never logs enrollment secrets or bearer credentials. Error responses are
generic and credentials are stored only as hashes. Certificate signing,
production CA issuance, trust-root distribution, durable client credential
storage, and Kubernetes operations remain separate stages. The listener is
safe to leave disabled until a deployment has provisioned its CA and keys.

Only workspace owners/admins can create or revoke registrations. Creation
checks that any environment belongs to the route workspace; revocation uses a
workspace-and-registration database filter. Unknown JSON fields and trailing
data are rejected, and problem responses use the shared API request-ID contract.
Responses that issue or invalidate enrollment credentials use `Cache-Control:
no-store`.

Enrollment/session writes propagate persistence errors; no credential is
returned until the session write succeeds. The enrollment secret is still
single use: if the response is lost, or persistence fails after the secret has
been consumed, operators must revoke the registration and create a replacement.
The current Agent holds the bearer in memory; restarting it cannot resume that
session and requires a new registration/secret. Blind retries of a consumed
secret are unsupported. Heartbeat updates are atomic compare-and-set operations
on the sequence, unexpired lease, and absence of revoked state; they never
replace a session document or erase revocation.

Enrollment copies environment, namespace, capability, and the closed Stage 1
namespaced resource allowlist into the returned session. Observe clients must
bound discovery to that server grant; it is not expanded by local config.

Run the isolated Mongo durability/concurrent-sequence test with
`AGENT_TEST_MONGO_URI=mongodb://127.0.0.1:<disposable-port> go test ./repositories
-run TestAgentMongoDurabilityCASAndRevocation`. It creates and drops only a
uniquely named `kubeorch_agent_test_*` database.
