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
