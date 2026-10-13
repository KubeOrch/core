# GHCR and Docker Hub credential checks

The Community registry test follows Registryv2 authentication for GHCR and
DockerHub. An initial401 is a challenge, never successful credential validation.
The check accepts exactly the provider's HTTPS token realm/service, authenticates
with the supplied username/password or token, parses a bounded token response,
then retries the original `/v2/` request with Bearer and requires200. A direct200
response to the initial Basic-auth probe is also accepted.

GHCR trusts only `https://ghcr.io/token` for service `ghcr.io`; DockerHub trusts
only `https://auth.docker.io/token` for service `registry.docker.io`. Challenge
URLs cannot choose another receiver, query, service, port, HTTP downgrade or
redirect. Requests use a single ten-second budget. Token JSON is bounded to64KiB
and the opaque token to32KiB; missing, conflicting, whitespace-bearing or invalid
token responses fail. Provider bodies, bearer tokens and raw transport errors
are excluded from returned errors. Tokens stay in memory for this test only.

The check proves acceptance of the registry-wide authentication handshake. It
does not prove permission for every private image, repository pull/push, future
build operation or signed release. Hosted global registry routes remain closed;
workspace registry ownership and other provider verification remain separate.

Protocol references: [Docker Registry authentication](https://docs.docker.com/reference/api/registry/auth/)
and [GitHub Container registry](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry).

Run `go test -count=1 ./services -run RegistryBearer`. The actual TLS fixture
performs initial challenge, Basic-auth token exchange and Bearer retry, and
proves redirects never reach a credential receiver. It uses only generated local
fixture credentials and injected transport, never a user's GHCR/Docker token.
