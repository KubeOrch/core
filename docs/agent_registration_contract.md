# Agent registration contract

The Core API creates a pending registration scoped to one workspace, optional environment, and namespace. It returns a random enrollment secret once; only its SHA-256 hash is stored. `POST /agent-registrations/{registrationId}/enroll` exchanges that secret for a short-lived session. Sessions carry a copied capability allow-list and are renewed by strictly increasing heartbeat sequence numbers.

Revoking a registration invalidates every session. Heartbeats and command validation fail closed after revocation or expiry. Command envelopes must include a session ID, capability, issued/expiry timestamps, and a strictly increasing sequence. Unknown capabilities, expired envelopes, and replayed sequences are rejected.

The current contract package provides the service and `RegisterAgentRegistrationRoutes` route registration hook; it is intentionally not wired into `SetupRouter` yet. A production deployment must put lifecycle routes behind workspace authorization and agent session routes behind the authenticated outbound transport. Kubernetes operations, an agent binary, and production mTLS CA issuance are separate stages.
