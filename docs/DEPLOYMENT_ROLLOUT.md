# Current Deployment controller rollout evidence

GET /v1/api/workspaces/:w/agent-registrations/:r/rollouts/deployments/:resourceId
requires environmentId/namespace/resourceUid and current agents:rollouts:read.
Registration/session require observe+rollouts.read plus explicit Deployment/RS
grants and current environment/namespace. Agent producer defaults off. Evidence
is one <=64KiB current snapshot with <=32 UID-owned ReplicaSets, complete watch
coverage and <=2minute receipt freshness; missing facts remain unavailable.

Typed conditions have fixed code/status, no freeform messages, specs, images,
template/env/annotation data. Ownership uses controller UID, and current revision
must match uniquely. Complete joins current generations, controller conditions,
coherent desired/updated/ready/available counts and zero old replicas. Scalezero
is qualified; this proves no application health or release/image equivalence.
Held workspace/token/source claims and durable audit fence response disclosure.
Generic Observe inventory/context continue omitting the internal rollout fields.

/v1/ready is a separate public no-store dependency probe, with <=500ms MongoPing
and required startup index gates. Only {status:ready|unavailable} is returned;
failure503 carries no database/customer/settings identity. /v1/ stays liveness.
Neither endpoint is recovery, cluster, provider or CNI acceptance.
