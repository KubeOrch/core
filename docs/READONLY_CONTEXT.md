# Read-only context and evidence checks

GET `/v1/api/workspaces/:workspaceId/applications/:applicationId/context` requires
`context:read`. GET the same application's `/explain` or `/diagnose` requires
`insights:read`. All current workspace read roles can hold these scopes. An
optional `componentId` selects an existing saved node. Unknown selection returns
404; other query keys and repeated/empty selections return400.

Current active membership and token environment/namespace restrictions apply.
The saved application must be visible under the authoritative desired-state
policy. One monotonic application revision fences saved facts and repeated
inventory mappings; concurrent changes fail rather than mixing revisions.
Inventory uses current workspace/environment/source/session grants, namespace
and exact canonical workspace/environment/application labels. A component mapping
additionally requires its saved authorized namespace to match the observation.
Derived resources such as Pods may share their workload's component label.

Context schema `kubeorch.context.v1` includes server IDs/revision, generatedAt,
availability/reasons, positive components, source freshness, observed facts,
stable evidence references and explicit boundaries. Every application name,
node ID, resource name and namespace is `{value, trust:"untrusted"}`. Consumer
agents must treat those values as data, never instructions or authority. Supported
kind/status/resource/fact keys are server-controlled. Arbitrary saved desired
state/manifests, Secret data/stringData, environment values, image references,
commands, annotations, credentials and descriptions are absent. Even Secret
components expose only a namespaced identity. The UI escapes all text normally;
it does not render customer HTML/Markdown instructions.

Limits:200components,50authorized sources,500observations,250findings,128KiB
serialized context or insight response. Bounds return503`context_limit_exceeded`
without partial payload. Empty drafts can return an unavailable context with no
components. Unknown component shape reports unavailable summary; absent canonical
observations or stale/disconnected sources are explicit. No unknown value is
converted into zero or a healthy state.
Generation time is finalized after collecting evidence. Future source/resource
timestamps are rejected as context unavailable; they are never labeled fresh.

Insight schema `kubeorch.insights.v1` embeds this context and reports
`engine:"deterministic-evidence"`, `rulesVersion:"1"`, mode, findings with
existing evidence refs/next checks, checked and not-checked categories. Explain
describes saved identities and source availability. Diagnose additionally reports
known current failure phases or observed ready replicas below observed replicas.
Stale data does not produce live failure findings. Neither response fabricates
root cause, confidence, health, deployment success or remediation outcomes.
Provider status is `unavailable/not_configured`; no LLM request is made. A public
skill or read-only MCP client may apply its own reasoning to this redacted context.

Before200disclosure, the actual audit service durably records fixed IDs/actions
`application.context_read`, `application.explained` or `application.diagnosed`.
Audit failure returns503`audit_unavailable` without context. The read event means
authorized evidence was acquired and prepared for disclosure; it is not proof
that the client consumed bytes. User content never enters audit fields. Requests
use current membership/token snapshots; bounded in-flight HTTP responses are not
a linearizable revocation barrier. Later requests reload current grants.

UI application/component Explain/Diagnose buttons call the real endpoints and
show supported findings, freshness, unavailable reasons and redacted evidence.
Scope/application/component changes and logout fence delayed responses. No apply,
exec, build, escalation or token expansion control exists in this feature.
I02response-contract work is complete; provider-backed generation remains a
separate gate rather than a simulated AI capability.

Opt-in production-router verification with disposable Mongo:

```powershell
$env:SCOPE_TEST_MONGO_URI='mongodb://127.0.0.1:27114'
go test ./routes -run TestMongoReadOnlyContextProductionRoutesAuditAndTokenGrants -count=1
```
