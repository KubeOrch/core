# OpenCost integration and bounded observed costs

Core's `opencost` IntegrationConnection adapter uses the OpenCost
`GET /installInfo` version response and probes the documented allocation
response shape on `GET /allocation/compute`. This slice supports OpenCost 1.x
with an allocation capability probe; a different major version fails closed.
The API shape is based on the upstream [allocation API](https://opencost.io/docs/integrations/api/),
[installation verification endpoint](https://opencost.io/docs/installation/install/),
and [OpenCost router](https://github.com/opencost/opencost/blob/develop/pkg/costmodel/router.go).
Tests use local TLS HTTP fixtures and do not claim live compatibility acceptance.

Set `ENCRYPTION_KEY` and `OPENCOST_ALLOWED_HOSTS` on Core before creating a
connection. The allowlist is a comma-separated list of exact hostnames or
host:port pairs controlled by the deployment operator. HTTPS is mandatory,
embedded URL credentials and query strings are rejected, and redirects are never
followed. No allowlist means no provider HTTP requests. This is a direct
self-hosted Core provider path. Hosted private-cluster OpenCost requests still
require the planned Agent-mediated query transport and must not expose an
otherwise private OpenCost service just to use this endpoint.

Create an IntegrationConnection with `provider: opencost` and credentials:

```json
{
  "provider": "opencost",
  "name": "Production OpenCost",
  "credentials": {
    "baseUrl": "https://opencost.example.com",
    "token": "PROVIDER_BEARER_CREDENTIAL",
    "currency": "USD"
  }
}
```

`token` is optional for deployments that do not require upstream bearer auth.
`currency` is an explicit three-letter configured currency because the standard
allocation API frequently omits a currency field. A provider-returned currency
takes precedence. Credentials are AES-GCM encrypted before persistence and are
never included in connection metadata, cost source references, or HTTP error
bodies. The new JSON plaintext encoding preserves values containing newlines;
the decryptor remains compatible with existing line-encoded encrypted records.

`GET /v1/api/workspaces/{workspaceId}/integrations/{integrationId}/opencost`
returns discovery metadata and requires `integrations:read`.
`GET /v1/api/workspaces/{workspaceId}/integrations/{integrationId}/costs` requires
`costs:read` and returns observed cost, request/usage efficiency, and an optional
equal-length-window comparison seven days earlier. The default window is the
last 24 hours. Optional `start` and `end` are RFC3339 timestamps; explicit windows
must be positive, end no later than now plus a minute, and span at most seven
days. `sevenDay=false` disables comparison, and `limit` is 1–1000 (default 500).
Requests have a 5-second attempt timeout, a 15-second overall query deadline,
up to two transient retries, and a 4 MiB response body cap. There is no cache or
background polling in this slice, so no cached result can silently become stale.

The adapter requests accumulated container allocations and locally groups them
by the stable workspace/application/environment/component/release tuple. Source
metadata contains the provider version, exact source path, query parameters,
UTC window, attribution dimensions, and retrieval time. Comparison metadata also
contains both exact windows. A previous cost of zero gives a numeric absolute
change and omits percentage change. Empty data returns `unavailable`, and an
observed zero-cost allocation remains `available`.

Canonical attribution labels are `kubeorch.io/workspace-id`,
`kubeorch.io/application-id`, `kubeorch.io/environment-id`,
`kubeorch.io/component`, and `kubeorch.io/release`. Prometheus-sanitized underscore
variants are accepted. The adapter also recognizes standard application/component
labels, namespace, controller, and version fallbacks. The workspace label is
mandatory for amounts: foreign and workspace-unattributed allocations never
contribute to a workspace's response. If all records lack workspace attribution,
the response is `unmapped` with no amount. Matching-workspace allocations missing
application/environment attribution explicitly carry `unmapped`.

CPU and RAM efficiencies use request/usage averages and resource costs when
available; aggregate total efficiency follows OpenCost's cost-weighted CPU/RAM
formula. Provider ratios without their weights are retained on individual
allocations and are not falsely averaged for summaries. Missing usage/request
data produces `unavailable`, and allocation end times more than ten minutes
behind the requested end produce `stale`. Upstream 401/403 produces the stable
`opencost_unauthorized` provider error. Other provider/transport failures have
stable error codes and never forward provider bodies.

This completes the Core API/parser foundation for attribution, not F03's managed
resource-label generation. The existing application APIs store draft desired
state and currently have no canonical application-scoped apply path in which to
stamp those labels. Label stamping must be implemented when that managed apply
path lands. Environment-restricted tokens remain fail-closed for these
workspace-wide integration queries until a canonical environment-specific cost
route and trusted resource attribution can be proved. Frontend cost UI, Agent
query transport, managed-resource label stamping, and live-cluster reconciliation
remain follow-up work.

