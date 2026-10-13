package costintegration

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/agent/internal/costs"
	"github.com/KubeOrch/agent/internal/transport"
	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
)

// This opt-in test targets the actual running Core executable, including its
// separate management HTTP and mTLS service composition. A private HTTP source
// fixture substitutes only OpenCost; the real Agent transport and worker run.
func TestProductionCorePrivateCostLifecycle(t *testing.T) {
	fixturePath := os.Getenv("KUBEORCH_RUNTIME_FIXTURE")
	if fixturePath == "" {
		t.Skip("set KUBEORCH_RUNTIME_FIXTURE for explicit disposable running Core acceptance")
	}
	var fixture struct {
		Workspace   string `json:"workspace_a"`
		Environment string `json:"environment"`
		Application string `json:"application"`
		Admin       struct {
			Token string `json:"token"`
		} `json:"admin"`
		Agent struct {
			Registration struct {
				ID string `json:"id"`
			} `json:"registration"`
			Secret string `json:"enrollmentSecret"`
		} `json:"private_agent"`
	}
	raw, err := os.ReadFile(fixturePath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.NotEmpty(t, fixture.Agent.Registration.ID)
	directory := filepath.Dir(fixturePath)
	ca, err := os.ReadFile(filepath.Join(directory, "ca.pem"))
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(ca))
	certificate, err := tls.LoadX509KeyPair(filepath.Join(directory, "agent.pem"), filepath.Join(directory, "agent-key.pem"))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	agent := transport.New(transport.ClientOptions{Endpoint: "https://127.0.0.1:31018", AgentID: fixture.Agent.Registration.ID, EnrollmentSecret: fixture.Agent.Secret, RootCAs: roots, Certificates: []tls.Certificate{certificate}})
	if err := agent.Enroll(ctx); err != nil {
		require.NoError(t, agent.Resume(ctx))
	}
	require.NoError(t, agent.Heartbeat(ctx))
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "opencost.monitoring.svc:9003", r.Host)
		if r.URL.Path == "/installInfo" {
			json.NewEncoder(w).Encode(map[string]any{"version": "1.120.0"})
			return
		}
		require.Equal(t, "/allocation/compute", r.URL.Path)
		allocation := map[string]any{"properties": map[string]any{"namespace": "kubeorch-acceptance", "labels": map[string]string{"kubeorch_io_workspace_id": fixture.Workspace, "kubeorch_io_environment_id": fixture.Environment, "kubeorch_io_application_id": fixture.Application, "kubeorch_io_component": "acceptance-config"}}, "totalCost": 12.0}
		json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"allowed": allocation}}})
	}))
	defer provider.Close()
	privateHTTP := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, strings.TrimPrefix(provider.URL, "http://"))
	}}}
	worker, err := costs.NewWorker(agent, costs.Options{Service: "opencost", Namespace: "monitoring", Port: 9003, HTTPClient: privateHTTP, PollInterval: 5 * time.Millisecond})
	require.NoError(t, err)
	workerCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- worker.Run(workerCtx) }()
	client := &http.Client{Timeout: 20 * time.Second}
	call := func(method, path string, body any, key string, revision int64, status int, output any) {
		t.Helper()
		encoded, err := json.Marshal(body)
		require.NoError(t, err)
		request, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:31013/v1/api"+path, bytes.NewReader(encoded))
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+fixture.Admin.Token)
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		if revision > 0 {
			request.Header.Set("If-Match", strconv.FormatInt(revision, 10))
		}
		response, err := client.Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		contents, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.Equal(t, status, response.StatusCode, "method=%s path=%s response=%s", method, path, contents)
		if output != nil {
			require.NoError(t, json.Unmarshal(contents, output))
		}
	}
	root := "/workspaces/" + fixture.Workspace + "/integrations"
	key := "runtime-" + time.Now().UTC().Format("20060102150405.000000000")
	var connection models.IntegrationConnectionResponse
	call("POST", root, models.CreateIntegrationConnectionRequest{Provider: "opencost", Name: "Production listener fixture", Transport: "agent", AgentRegistrationID: fixture.Agent.Registration.ID, EnvironmentID: fixture.Environment, Credentials: map[string]string{"currency": "USD"}}, key, 0, 201, &connection)
	require.Equal(t, models.IntegrationHealthy, connection.Status)
	path := root + "/" + connection.ID
	var checked models.IntegrationConnectionResponse
	call("POST", path+"/test", nil, key+"-check", connection.Revision, 200, &checked)
	require.Equal(t, models.IntegrationHealthy, checked.Status)
	end := time.Now().UTC().Truncate(time.Second)
	query := url.Values{"start": {end.Add(-time.Hour).Format(time.RFC3339)}, "end": {end.Format(time.RFC3339)}, "sevenDay": {"false"}}
	var result models.OpenCostCostResponse
	call("GET", path+"/costs?"+query.Encode(), nil, "", 0, 200, &result)
	require.Equal(t, models.CostAvailable, result.Status)
	require.Len(t, result.Items, 1)
	require.Equal(t, 12.0, result.Items[0].Cost)
	call("DELETE", path, nil, key+"-remove", checked.Revision, 200, nil)
	call("GET", path+"/costs?"+query.Encode(), nil, "", 0, 410, nil)
	stop()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("real Agent worker did not stop")
	}
	t.Log("Actual Core executable HTTP/mTLS listeners served private Agent creation, revision-bound recheck, costs and revocation")
}
