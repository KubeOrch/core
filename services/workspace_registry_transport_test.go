package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestRegistryPinnedDialFallsBackFromUnreachableIPv6ToCheckedIPv4(t *testing.T) {
	var reached atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Add(1); w.WriteHeader(200) }))
	defer server.Close()
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1", host)
	checked := []net.IPAddr{{IP: net.ParseIP("::1")}, {IP: net.ParseIP("127.0.0.1")}}
	transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return dialCheckedRegistryAddresses(ctx, network, checked, port)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	response, err := client.Get("http://already-checked.example/v2/")
	require.NoError(t, err)
	_ = response.Body.Close()
	require.Equal(t, 200, response.StatusCode)
	require.EqualValues(t, 1, reached.Load())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = dialCheckedRegistryAddresses(ctx, "tcp", checked, port)
	require.Error(t, err)
	require.EqualValues(t, 1, reached.Load())
}

func TestWorkspaceRegistryActualCustomProbeRejectsAnonymousRedirectAndSecretBodies(t *testing.T) {
	var leaked atomic.Int64
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1); w.WriteHeader(200) }))
	defer destination.Close()
	mode := "valid"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v2/", r.URL.Path)
		if mode == "anonymous" {
			w.WriteHeader(200)
			return
		}
		user, password, ok := r.BasicAuth()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(401)
			return
		}
		require.Equal(t, "fixture-user", user)
		require.Equal(t, "fixture-password", password)
		switch mode {
		case "redirect":
			http.Redirect(w, r, destination.URL+"/credential-trap", http.StatusFound)
		case "error":
			w.WriteHeader(500)
			_, _ = w.Write([]byte("fixture-password"))
		case "oversized":
			w.WriteHeader(200)
			_, _ = w.Write([]byte(strings.Repeat("x", (64<<10)+1)))
		default:
			w.WriteHeader(200)
		}
	}))
	defer server.Close()
	t.Setenv("REGISTRY_ALLOWED_ORIGINS", server.URL+","+destination.URL)
	row := models.WorkspaceRegistry{RegistryType: models.RegistryTypeCustom, RegistryURL: server.URL}
	values := map[string]string{"username": "fixture-user", "password": "fixture-password"}
	require.NoError(t, probeWorkspaceRegistry(t.Context(), row, values))
	for _, variant := range []string{"anonymous", "redirect", "error", "oversized"} {
		mode = variant
		err := probeWorkspaceRegistry(t.Context(), row, values)
		require.ErrorIs(t, err, ErrRegistryAuthentication)
		require.NotContains(t, err.Error(), "fixture-password")
		require.NotContains(t, err.Error(), "credential-trap")
	}
	require.Zero(t, leaked.Load())
	t.Setenv("REGISTRY_ALLOWED_ORIGINS", "")
	require.ErrorIs(t, probeWorkspaceRegistry(t.Context(), row, values), ErrRegistryInvalid)
	for _, endpoint := range []string{"http://169.254.169.254", "http://127.0.0.1", "https://example.invalid"} {
		req := httptest.NewRequest(http.MethodGet, endpoint+"/v2/", nil)
		req = req.WithContext(t.Context())
		_, err := fixedRegistryClient{}.Do(req)
		require.ErrorIs(t, err, ErrRegistryAuthentication)
	}
}
func TestVerifyBuildManifestReadsActualBytesAndRejectsUntrustedDigest(t *testing.T) {
	body := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","size":2},"layers":[]}`
	hash := sha256.Sum256([]byte(body))
	digest := "sha256:" + hex.EncodeToString(hash[:])
	mode := "valid"
	var redirectCalls atomic.Int64
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirectCalls.Add(1) }))
	defer trap.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		require.True(t, ok)
		require.Equal(t, "fixture-user", user)
		require.Equal(t, "fixture-password", password)
		require.Equal(t, "/v2/fixture/image/manifests/build-fixture", r.URL.Path)
		switch mode {
		case "redirect":
			http.Redirect(w, r, trap.URL+"/secret", http.StatusFound)
			return
		case "auth":
			w.WriteHeader(401)
			_, _ = w.Write([]byte("fixture-password"))
			return
		case "oversized":
			w.Header().Set("Docker-Content-Digest", digest)
			_, _ = w.Write([]byte(strings.Repeat("x", (2<<20)+1)))
			return
		case "mismatch":
			w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("0", 64))
		default:
			w.Header().Set("Docker-Content-Digest", digest)
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	t.Setenv("REGISTRY_ALLOWED_ORIGINS", server.URL+","+trap.URL)
	credential := RegistryBuildCredential{RegistryID: primitive.NewObjectID(), Revision: 1, Provider: models.RegistryTypeCustom, Origin: server.URL, Username: "fixture-user", Password: "fixture-password"}
	actual, err := VerifyBuildManifest(t.Context(), credential, "fixture/image", "build-fixture")
	require.NoError(t, err)
	require.Equal(t, digest, actual)
	for _, variant := range []string{"mismatch", "redirect", "auth", "oversized"} {
		mode = variant
		_, err = VerifyBuildManifest(t.Context(), credential, "fixture/image", "build-fixture")
		require.ErrorIs(t, err, ErrRegistryAuthentication)
		require.NotContains(t, err.Error(), "fixture-password")
	}
	require.Zero(t, redirectCalls.Load())
	for _, repository := range []string{"../trap", "fixture/image?secret=token", "http://trap/image", "fixture/image\r\nHost: trap"} {
		_, err = VerifyBuildManifest(t.Context(), credential, repository, "build-fixture")
		require.ErrorIs(t, err, ErrRegistryInvalid)
	}
	for _, tag := range []string{"../latest", "latest?token=secret", "sha256:fake", ""} {
		_, err = VerifyBuildManifest(t.Context(), credential, "fixture/image", tag)
		require.ErrorIs(t, err, ErrRegistryInvalid)
	}
	t.Setenv("REGISTRY_ALLOWED_ORIGINS", "")
	_, err = VerifyBuildManifest(t.Context(), credential, "fixture/image", "build-fixture")
	require.ErrorIs(t, err, ErrRegistryInvalid)
}
