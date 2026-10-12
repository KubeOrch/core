# Agent Observe projections

Observe is read-only Kubernetes list/watch. Core stores normalized source
projections separately from applications, releases and plans. Projections never
become desired state and cannot trigger apply, patch, delete, logs or exec.

The dedicated agent mTLS listener accepts
`POST /v1/api/agent-sessions/{sessionId}/observations`. Its verified client
certificate identity must match the session's registration and the current
session bearer credential must authenticate. Revoked/expired registrations and
sessions fail closed. Workspace/environment must match persisted registration;
objects must match the registration's explicit namespace. Empty/wildcard
namespace grants are not accepted by Observe.

Stage 1 permits only core/v1 pods, services, configmaps, secrets,
persistentvolumeclaims, endpoints and events; apps/v1 deployments, replicasets,
statefulsets and daemonsets; batch/v1 jobs and cronjobs; and
networking.k8s.io/v1 ingresses. Cluster-scoped objects, RBAC, CRDs and unknown
resources are denied. Kubernetes discovery must confirm the granted types are
namespaced and support list/watch before observation starts.

Each observation batch has a strictly increasing source-session sequence and
at most 1024 events. An authoritative `snapshot: true` replaces the source
projection, including an empty snapshot. Incremental batches can add/modify or
delete safe summaries. The Mongo store uses revision compare-and-swap and the
unique registration `_id` to reject concurrent sequence replay and avoid
overwriting another writer. Object projections and payloads are bounded.

Raw specs, Secret/ConfigMap values, environment variables, arbitrary annotations
and free-form status/error messages are excluded at both Agent and Core trust
boundaries. Only whitelisted status phase/count fields and attribution labels
survive. Supported labels include `kubeorch.io/workspace-id`,
`kubeorch.io/application-id`, `kubeorch.io/environment-id`,
`kubeorch.io/component`, `kubeorch.io/release`, their underscore forms, and the
standard `app`/`app.kubernetes.io/*` attribution labels. Core assigns receipt
timestamps rather than trusting Agent freshness timestamps.

Watch closure/error causes relist and capped reconnect backoff; relist removes
objects missing from the authoritative list. Cancellation/revocation stops
active watches. Source reads mark data disconnected/stale after two minutes,
session expiry or revocation. A quiet Kubernetes watch receives bookmarks and
periodic watch timeouts so its next successful relist refreshes source health.

Automated tests include fake Kubernetes clients/watches, real verified mTLS
enrollment/observation exchange, and an opt-in real Mongo test using two
repository instances for concurrent replay/CAS, scoped reads and snapshot
reconciliation. Live Kubernetes RBAC, deployed TLS trust-root handling,
hosted multi-instance/load acceptance and restart/restore durability remain
release gates.
