# Community and hosted availability

Core defaults to `DEPLOYMENT_MODE: community`. Set
`KUBEORCH_DEPLOYMENT_MODE=hosted` to close Community-only infrastructure surfaces.
The environment value overrides YAML, including when `SetupRouter` is embedded
without `main`. Only `community` and `hosted` are accepted; empty or misspelled
explicit values reject startup. Restart to change the deployment mode. The HTTP
router captures it at construction, so config-file hot reload cannot reopen routes.
There is no hosted unsafe-execution opt-in switch.

Authenticated session clients can GET `/v1/api/runtime-capabilities` to read
`deploymentMode` and `unavailableLegacySurfaces`; responses are `no-store`.
Session JWTs are required; API tokens and terminal tickets cannot authenticate this
endpoint. The UI verifies availability before allowing source builds, Run and
terminal connection, disables them while verification is pending or unavailable,
and displays a retry or hosted explanation using the existing UI patterns.

## Closed legacy contracts

Hosted middleware runs before authentication, handlers and WebSocket upgrade. It
matches Gin's registered route, so every method within these families returns
403 with `code: hosted_surface_unavailable` and a public, nonsecret explanation.
Queries, API tokens, session admin privileges and WebSocket headers cannot bypass
the gate. Newly added routes within a closed family inherit it.

| Route family under `/v1/api/` | Closed operations and reason |
| --- | --- |
| `workflows` | All unscoped CRUD, clone/status/save/run/history, versions/restore, diagnostics/fix-template/fix and SSE. Saved definitions move through the separate workspace contract; direct execution/fix may mutate Kubernetes. |
| `clusters` | All read/create/update/delete/default/status/metrics/logs/test/refresh/credentials/share operations. Legacy direct credentials and Kubernetes access have no approved hosted boundary. |
| `resources` | List (including `sync=true`), sync, detail/user-field update, pods, status/log SSE, terminal ticket and terminal WebSocket. Includes legacy data reads and watcher startup. |
| `builds` | Start/list/detail/log SSE/cancel. Git/Nixpacks/Docker source processing and artifact mutation stay Community-only. |
| `import` | Analyze/upload/apply/create-workflow, async session reads/log SSE. Includes Git fetch/clone and Nixpacks process paths; import apply edits definitions, not Kubernetes. |
| `dashboard`, `search` | Global/legacy data projections awaiting migration. |
| `registries`, `admin/registries` | Global registry metadata/credentials and external credentialed probes. |
| `alerts`, `notifications` | Legacy rules/events/SSE, notification channel secrets and external delivery/test. |
| `user-notifications` | Legacy event metadata and links persisted before workspace migration or membership revocation; all read/update/SSE routes remain closed. |
| `metrics` | Legacy direct cluster metrics. Public `/metrics` Prometheus is separate. |

Workspace, environment, application, artifact/release/plan, integration, cost,
audit and Observe management APIs keep their existing tenant authorization.
Profiles, auth and plugin/template catalog remain
available. Scoped workflow execution has a separate gate until cluster/environment/
namespace ownership exists. Creating a desired definition/release/plan is not apply.
Legacy cluster health monitoring and alert delivery background loops do not start
in hosted mode. Internal build/import/workflow execution entry points reject hosted
mode before persistence, processes or Kubernetes access.

This increment closes unsafe surfaces. It does not establish readiness for hosted
deployment, quotas, provider reconciliation, restore operations or mutation support.

## Shared terminal tickets

Community terminals exchange a session JWT in an authenticated HTTP header for a
32-byte opaque ticket. Tickets expire after two minutes. Only the SHA-256 digest,
user/resource/audience/exec bindings, expiry and consumed timestamp enter the
`terminal_tickets` collection. The digest uses Mongo's unique `_id`; startup creates
the expiry TTL index and fails if that index cannot be created. Insert and consume
use majority acknowledgement. Consumption uses one atomic `FindOneAndUpdate` with
all resource/audience/method/optional-user, unconsumed and expiry predicates. Replicas
share the same Mongo database; restarting a process neither loses nor re-enables a
ticket. Expiry checks do not wait for TTL deletion. Failed Mongo writes/consume never
fall back to local credentials; outcomes are redacted and issuance returns 503.

Tickets are accepted only by the exact GET terminal route with WebSocket upgrade
headers. They cannot authenticate arbitrary `:id` routes, POST, SSE, profiles or
runtime-capabilities. Query JWTs, duplicate tickets and ticket/header combinations
are rejected before consumption. The terminal handler rechecks existing user and
cluster resource access before upgrade. Tickets currently bind legacy Community
resource access; hosted execution remains disabled until workspace/environment/
namespace execution authorization is designed and verified.

## Validation

`go test ./...`, `go vet ./...` and the OpenAPI validator cover normal verification.
`routes/hosted_safety_test.go` enumerates every actual registered route in the closed
families with anonymous/admin/API-token requests and WebSocket/query bypass attempts.
The auth middleware tests perform a real WebSocket upgrade and deny replay/path
confusion. Run actual cross-client Mongo expiry/binding/32-way exactly-once/outage
verification against a disposable server:

```powershell
$env:TERMINAL_TEST_MONGO_URI='mongodb://127.0.0.1:27113'
go test -count=1 -v ./repositories -run TestTerminalMongo
```

The test uses a random database and removes it. It never accesses user clusters or
default kubeconfigs. A real Community Core-to-Kubernetes terminal session and hosted
runtime/UI acceptance belong to the final coordinated environment verification.
