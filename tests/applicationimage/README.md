# Production image application export acceptance

Build the local production Dockerfile, then opt in using a disposable Mongo:

```powershell
docker build --platform linux/amd64 -t kubeorch-core-export-test:local .
$env:CORE_IMAGE_TEST_IMAGE='kubeorch-core-export-test:local'
$env:CORE_IMAGE_TEST_MONGO_URI='mongodb://host.docker.internal:27017'
$env:AGENT_TEST_MONGO_URI='mongodb://127.0.0.1:27017'
go test -v -count=1 ./tests/applicationimage
```

The two Mongo URIs must address the same disposable server from the container
and test host. The test creates a random isolated database and container, then
registers a fixture user and creates an actual workspace/environment/application
over HTTP. It exports the Mongo-persisted template graph from the production
image and checks canonical Pod labels and `Cache-Control: no-store`.
It removes its own container and database afterward. No Kubernetes apply occurs.
