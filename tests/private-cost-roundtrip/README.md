# Cross-repository private OpenCost acceptance

This test module uses the actual Agent worker/shared mTLS Client and Core router,
Mongo jobs, IntegrationConnection discovery and existing cost parser together.
It generates ephemeral TLS identities and exact private-service HTTP fixtures,
and uses a uniquely named disposable Mongo database (removed after the test).
No user's kubeconfig, TLS credentials, namespace or cluster is touched.

With Core and Agent checked out as sibling `core` and `Agent` directories:

```powershell
$env:AGENT_TEST_MONGO_URI='mongodb://127.0.0.1:27017'
go test -count=1 -v ./...
```

Run from this directory. Without the explicit Mongo URI it skips. For a different
checkout layout, use a temporary Go workspace containing this module and both
repositories or override the Agent replace path with `go mod edit -replace`.

The opt-in `TestProductionCorePrivateCostLifecycle` additionally targets the
actual compiled Core process and its separately composed HTTP/mTLS listeners.
Set `KUBEORCH_RUNTIME_FIXTURE` to an explicit local fixture JSON containing
`workspace_a`, `environment`, `application`, `admin.token`, and
`private_agent.registration.id`/`private_agent.enrollmentSecret` created via Core
HTTP. Its directory must contain `ca.pem`, `agent.pem` and `agent-key.pem` for
that registration's SPIFFE identity. The disposable Core instances listen on
loopback HTTP31013 and mTLS31018, use the same Mongo database and configured CA,
and must include `ENCRYPTION_KEY`. The private source alone is an injected HTTP
fixture; the real Agent worker/client and actual Core process serve connection
creation, revision-bound recheck, costs and revocation. No fixture bearer or
enrollment credential is checked into Git. This test skips without the explicit
fixture path and can resume its certificate identity on a repeat run.

`../terminalruntime` uses the same optional fixture JSON with
`terminal_resource` synchronized from a disposable kind Pod. Community Core
instances31013/31016 share Mongo, hosted instance31015 denies terminal issuance,
and `CORS_ALLOWED_ORIGINS` explicitly permits `http://localhost:31014`. It
executes a harmless marker command in the fixture Pod using a ticket issued by
one real Core instance and consumed by another, then verifies replay denial.
