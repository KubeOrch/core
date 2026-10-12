# Managed application manifests and observed costs

The saved Application remains an extensible desiredState object. Managed generation supports `desiredState.nodes` as an array of up to 200 existing WorkflowNode-shaped objects. Node IDs must be unique. Positions and edges are used by the read-only canvas. Each node has an allowlisted core type and exactly one `data.manifest` (a Kubernetes resource object) or `data.templateValues` (values for the existing Core template engine). Export rejects unsupported definitions rather than guessing how to deploy them.

```json
{
  "nodes": [{
    "id": "api-node",
    "type": "deployment",
    "position": {"x": 0, "y": 0},
    "data": {"templateValues": {
      "Name": "api", "Namespace": "checkout", "Image": "example/checkout:v1",
      "Port": 8080, "Replicas": 2
    }}
  }],
  "edges": []
}
```

Persist this as an application's desiredState through the existing application create/update API. Then use **Export managed YAML** in the application details page or GET `/v1/api/workspaces/{workspaceId}/applications/{applicationId}/manifests`. The response contains generated YAML, structured manifests, a deterministic server revision and explicit nodeId/componentLabel mappings. No apply operation occurs. Legacy workflow execution remains a separate unscoped path and is not migrated by this export feature.

Supported node types are deployment, statefulset, daemonset, job, cronjob, service, ingress, configmap, secret, persistentvolumeclaim, hpa and networkpolicy. `templateValues` use the case-sensitive value names documented by each existing `templates/core/<type>/template.yaml`. Raw manifests must match their node's Kubernetes kind. Resource names must be legal Kubernetes names. Empty/unsupported desired states can still be retrieved and queried for cost but cannot export managed YAML.

Generation stamps `kubeorch.io/workspace-id`, `kubeorch.io/application-id`, `kubeorch.io/environment-id`, `kubeorch.io/component`, and `kubeorch.io/release` on every resource's metadata, on workload Pod templates, on CronJob Job-template metadata and its Pod template, and on StatefulSet volume-claim templates. IDs and revision come from the stored, authorized application, never from query/body identity fields. Existing selectors are retained and checked against resulting Pod labels. Conflicting reserved labels/selector identities and saved workspace/application/environment contexts are rejected. Valid node IDs remain their own component label; other IDs use a legal prefix plus a stable digest within Kubernetes' 63-character limit. Mapping collisions are rejected. A copied manifest is stamped; saved desired state is never mutated.

GET `/v1/api/workspaces/{workspaceId}/applications/{applicationId}/costs?integrationId=<id>` queries a workspace-owned OpenCost IntegrationConnection. Optional RFC3339 `start`/`end` span at most seven days (default last 24 hours), `limit` is 1–1000 (default 500), and `sevenDay` defaults true. Canonical application and environment labels must match the stored identities in both the current and equal-length prior window seven days earlier. Filtering precedes aggregation, total/efficiency calculation, allocation limits and delta. Direct provider connections may contain multiple environments; agent provider connections must match their configured environment.

The application summary contains all exact application/environment allocations, including groups whose component does not match a saved node. `unmappedComponentCount` makes those groups explicit. Node amounts use the server-returned mapping only. Unknown node costs omit amount; observed zero is an available amount; empty data, missing canonical attribution, stale provider data, permission failure and provider authorization failure remain distinct. An `unknown` component means no exact allocation matches that node. USD and other currencies come from the configured provider currency, never from a guessed browser default. No estimate or forecast is manufactured.

UI selection only lists configured OpenCost allocation integrations from the active workspace and compatible environment. User/workspace/application/environment/integration/window keys prevent delayed results from repopulating a switched view. Exports also check server scope and active view before downloading. The generated YAML can contain values intentionally saved in desired state, including Secret manifests; the cost canvas displays only node identity/type and observed amounts.

Manifest export requires `applications:read`; application costs require `costs:read`. Existing viewer/operator/admin/owner role policies apply. Environment-restricted API tokens resolve the application environment through a workspace-scoped lookup for both paths. Integrations cannot be chosen from another workspace.

Acceptance includes unit/route/UI tests and an opt-in disposable Kubernetes API test (`KUBEORCH_MANIFEST_KUBECONFIG` plus `KUBEORCH_MANIFEST_CONTEXT`) that creates a random fixture namespace and server-dry-runs actual generated Deployment/Service/CronJob YAML. The tests never use a default Kubernetes context. Live OpenCost reconciliation, deployment execution, older Kubernetes/RBAC matrices and estimates remain separate work.
