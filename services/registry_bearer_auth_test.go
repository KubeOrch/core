package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
)

func TestRegistryBearerAuthenticationRequiresSuccessfulTokenAndRetry(t *testing.T) {
	for _, provider := range []registryBearerProvider{
		{name: "GHCR", probe: "https://ghcr.io/v2/", realm: "https://ghcr.io/token", service: "ghcr.io"},
		{name: "Docker Hub", probe: "https://registry-1.docker.io/v2/", realm: "https://auth.docker.io/token", service: "registry.docker.io"},
	} {
		for _, test := range []struct {
			name, tokenBody                 string
			tokenStatus, retryStatus, calls int
			wantError                       bool
		}{
			{name: "token accepted", tokenBody: `{"token":"opaque-valid-token"}`, tokenStatus: 200, retryStatus: 200, calls: 3},
			{name: "access token accepted", tokenBody: `{"access_token":"opaque-valid-token"}`, tokenStatus: 200, retryStatus: 200, calls: 3},
			{name: "invalid credentials", tokenBody: `{"error":"private-provider-response"}`, tokenStatus: 401, retryStatus: 200, calls: 2, wantError: true},
			{name: "token forbidden", tokenBody: `{}`, tokenStatus: 403, retryStatus: 200, calls: 2, wantError: true},
			{name: "empty token", tokenBody: `{"token":""}`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "conflicting fields", tokenBody: `{"token":"first","access_token":"second"}`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "duplicate token", tokenBody: `{"token":"first","token":"second"}`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "case variant token", tokenBody: `{"token":"first","Token":"second"}`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "null known token", tokenBody: `{"token":null,"access_token":"opaque-valid-token"}`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "empty known token with alias", tokenBody: `{"token":"","access_token":"opaque-valid-token"}`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "invalid bearer alphabet", tokenBody: `{"token":"unsafe,quoted:token"}`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "misplaced padding", tokenBody: `{"token":"opaque=token"}`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "invalid JSON", tokenBody: `not-json-private-provider-response`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "trailing JSON", tokenBody: `{"token":"opaque-valid-token"}{}`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "newline token", tokenBody: `{"token":"unsafe\r\nvalue"}`, tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "oversized body", tokenBody: strings.Repeat("x", (64<<10)+1), tokenStatus: 200, retryStatus: 200, calls: 2, wantError: true},
			{name: "bearer rejected", tokenBody: `{"token":"opaque-valid-token"}`, tokenStatus: 200, retryStatus: 401, calls: 3, wantError: true},
		} {
			t.Run(provider.name+"/"+test.name, func(t *testing.T) {
				client := newFakeHTTPClient(nil)
				client.handler = func(request *http.Request) (*http.Response, error) {
					switch client.callCount {
					case 1:
						require.Equal(t, provider.probe, request.URL.String())
						user, password, ok := request.BasicAuth()
						require.True(t, ok)
						require.Equal(t, "fixture-user", user)
						require.Equal(t, "fixture-password", password)
						response := httpResponse(401, "private-provider-response")
						response.Header.Set("WWW-Authenticate", `Bearer realm="`+provider.realm+`",service="`+provider.service+`",scope="repository:fixture/image:pull,push"`)
						return response, nil
					case 2:
						require.True(t, strings.HasPrefix(request.URL.String(), provider.realm+"?"))
						require.Equal(t, provider.service, request.URL.Query().Get("service"))
						require.Equal(t, "repository:fixture/image:pull,push", request.URL.Query().Get("scope"))
						require.Empty(t, request.URL.Query().Get("offline_token"))
						_, password, ok := request.BasicAuth()
						require.True(t, ok)
						require.Equal(t, "fixture-password", password)
						return httpResponse(test.tokenStatus, test.tokenBody), nil
					case 3:
						require.Equal(t, provider.probe, request.URL.String())
						require.Equal(t, "Bearer opaque-valid-token", request.Header.Get("Authorization"))
						return httpResponse(test.retryStatus, "private-provider-response"), nil
					default:
						t.Fatal("unexpected extra HTTP request")
						return nil, errors.New("unexpected request")
					}
				}
				err := newTestRegistryService(client).testRegistryBearerConnection(t.Context(), &models.Registry{Credentials: models.RegistryCredentials{Username: "fixture-user", Password: "fixture-password"}}, provider)
				require.Equal(t, test.calls, client.callCount)
				if test.wantError {
					require.Error(t, err)
					for _, secret := range []string{"private-provider-response", "fixture-password", "opaque-valid-token"} {
						require.NotContains(t, err.Error(), secret)
					}
				} else {
					require.NoError(t, err)
				}
			})
		}
	}
}

func TestRegistryBearerRejectsUntrustedChallengesBeforeSendingCredentials(t *testing.T) {
	for _, challenge := range []string{
		``, `Basic realm="ghcr"`,
		`Bearer realm="http://ghcr.io/token",service="ghcr.io"`,
		`Bearer realm="https://evil.example/token",service="ghcr.io"`,
		`Bearer realm="https://ghcr.io.evil.example/token",service="ghcr.io"`,
		`Bearer realm="https://user@ghcr.io/token",service="ghcr.io"`,
		`Bearer realm="https://ghcr.io/token?receiver=evil",service="ghcr.io"`,
		`Bearer realm="https://ghcr.io/token",service="other"`,
		`Bearer realm="https://ghcr.io/token",realm="https://evil.example/token",service="ghcr.io"`,
		`Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="unterminated`,
	} {
		t.Run(challenge, func(t *testing.T) {
			client := newFakeHTTPClient(func(*http.Request) (*http.Response, error) {
				response := httpResponse(401, "")
				response.Header.Set("WWW-Authenticate", challenge)
				return response, nil
			})
			err := newTestRegistryService(client).testGHCRConnection(t.Context(), &models.Registry{Credentials: models.RegistryCredentials{Username: "fixture", Password: "secret"}})
			require.Error(t, err)
			require.Equal(t, 1, client.callCount)
			require.NotContains(t, err.Error(), "secret")
		})
	}
}

type registryTLSFixtureTransport struct {
	destination *url.URL
	base        http.RoundTripper
}

func (transport registryTLSFixtureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme != "https" || request.URL.Host != "ghcr.io" {
		return nil, errors.New("fixture rejected untrusted destination")
	}
	cloned := request.Clone(request.Context())
	endpoint := *request.URL
	endpoint.Host = transport.destination.Host
	cloned.URL = &endpoint
	cloned.Host = request.URL.Host
	return transport.base.RoundTrip(cloned)
}
func TestRegistryBearerActualTLSExchangeAndRedirectDenial(t *testing.T) {
	for _, redirect := range []bool{false, true} {
		t.Run(map[bool]string{false: "real token exchange", true: "credential redirect blocked"}[redirect], func(t *testing.T) {
			var calls []string
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.URL.Path)
				require.Equal(t, "ghcr.io", r.Host)
				if r.URL.Path == "/v2/" {
					if r.Header.Get("Authorization") == "Bearer real-fixture-token" {
						w.WriteHeader(200)
						return
					}
					w.Header().Set("WWW-Authenticate", `Bearer realm="https://ghcr.io/token",service="ghcr.io"`)
					w.WriteHeader(401)
					return
				}
				if r.URL.Path == "/token" {
					user, password, ok := r.BasicAuth()
					require.True(t, ok)
					require.Equal(t, "fixture", user)
					require.Equal(t, "fixture-secret", password)
					if redirect {
						http.Redirect(w, r, "https://ghcr.io/credential-leak", http.StatusTemporaryRedirect)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "real-fixture-token"})
					return
				}
				t.Error("redirect exposed credentials")
				w.WriteHeader(500)
			}))
			defer server.Close()
			endpoint, err := url.Parse(server.URL)
			require.NoError(t, err)
			client := server.Client()
			client.Transport = registryTLSFixtureTransport{destination: endpoint, base: client.Transport}
			err = newTestRegistryService(client).testGHCRConnection(t.Context(), &models.Registry{Credentials: models.RegistryCredentials{Username: "fixture", Password: "fixture-secret"}})
			if redirect {
				require.Error(t, err)
				require.Equal(t, []string{"/v2/", "/token"}, calls)
			} else {
				require.NoError(t, err)
				require.Equal(t, []string{"/v2/", "/token", "/v2/"}, calls)
			}
		})
	}
}

func TestRegistryBearerCancellationDoesNotExposeTransportDetails(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	client := newFakeHTTPClient(func(r *http.Request) (*http.Response, error) { return nil, r.Context().Err() })
	err := newTestRegistryService(client).testGHCRConnection(ctx, &models.Registry{Credentials: models.RegistryCredentials{Username: "fixture", Password: "fixture-secret"}})
	require.ErrorIs(t, err, context.Canceled)
	require.NotContains(t, err.Error(), "fixture-secret")
}

func TestRegistryBearerChallengeUsesHTTPQuotedPairs(t *testing.T) {
	parameters, err := parseRegistryBearerChallenge(`Bearer realm="https:\/\/ghcr.io\/token",service="ghcr.io",scope="repository:fixture/image:pull,push"`)
	require.NoError(t, err)
	require.Equal(t, "https://ghcr.io/token", parameters["realm"])
	require.Equal(t, "repository:fixture/image:pull,push", parameters["scope"])
	parameters, err = parseRegistryBearerChallenge(`Bearer realm="https:\x2f\x2fghcr.io/token",service="ghcr.io"`)
	require.NoError(t, err)
	require.NotEqual(t, "https://ghcr.io/token", parameters["realm"], "HTTP quoted-pair does not decode Go hexadecimal escapes")
}
