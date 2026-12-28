package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var costFixtureNow = time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)

func fixtureOpenCost(t *testing.T, handler http.HandlerFunc) (*OpenCostAdapter, map[string]string) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	a := NewOpenCostAdapter(OpenCostAdapterConfig{Client: server.Client(), AllowedHosts: []string{u.Host}, Timeout: time.Second, MaxRetries: 0, RetryBackoff: time.Millisecond, Now: func() time.Time { return costFixtureNow }})
	return a, map[string]string{"baseUrl": server.URL, "token": "private-fixture-token", "currency": "USD"}
}

func fixtureProvider(t *testing.T, allocation string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer private-fixture-token", r.Header.Get("Authorization"))
		assert.NotContains(t, r.URL.String(), "private-fixture-token")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case openCostHealthPath:
			_, _ = fmt.Fprint(w, `{"version":"v1.119.0","containers":[]}`)
		case openCostAllocationPath:
			_, _ = fmt.Fprint(w, allocation)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func TestOpenCostDiscoveryNegotiatesAllocationAndVersion(t *testing.T) {
	a, credentials := fixtureOpenCost(t, fixtureProvider(t, `{"code":200,"data":[]}`))
	discovery, err := a.Detect(context.Background(), credentials)
	require.NoError(t, err)
	assert.Equal(t, "v1.119.0", discovery.Version)
	assert.Equal(t, models.IntegrationHealthy, discovery.Status)
	assert.Contains(t, discovery.Capabilities, "cost.allocation")
	assert.NotContains(t, discovery.Source, "private-fixture-token")
}

func TestOpenCostDiscoveryStableStates(t *testing.T) {
	for _, tc := range []struct {
		name       string
		httpStatus int
		body       string
		expected   models.IntegrationStatus
	}{
		{"unauthorized", 401, "SECRET error body", models.IntegrationUnauthorized},
		{"forbidden", 403, "SECRET error body", models.IntegrationUnauthorized},
		{"down", 503, "SECRET error body", models.IntegrationDisconnected},
		{"not-opencost", 404, "SECRET error body", models.IntegrationUnsupported},
		{"incompatible-major", 200, `{"version":"v2.0.0"}`, models.IntegrationUnsupported},
		{"unknown-version", 200, `{}`, models.IntegrationDegraded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, credentials := fixtureOpenCost(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == openCostAllocationPath {
					_, _ = fmt.Fprint(w, `{"data":[]}`)
					return
				}
				w.WriteHeader(tc.httpStatus)
				_, _ = fmt.Fprint(w, tc.body)
			})
			result, err := a.Check(context.Background(), credentials)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, result.Status)
		})
	}
}

func TestOpenCostConfigurationIsHTTPSAndEgressAllowlisted(t *testing.T) {
	a := NewOpenCostAdapter()
	for _, endpoint := range []string{"", "http://example.com", "https://example.com?token=secret", "https://user:password@example.com", "https://example.com#secret", "file:///tmp/file"} {
		_, err := a.Detect(context.Background(), map[string]string{"baseUrl": endpoint})
		assert.ErrorIs(t, err, ErrOpenCostInvalidConfig)
		assert.NotContains(t, err.Error(), "password")
	}
	_, err := a.Detect(context.Background(), map[string]string{"baseUrl": "https://example.com"})
	assert.ErrorIs(t, err, ErrOpenCostInvalidConfig)
}

func TestOpenCostNeverFollowsRedirectOrForwardsCredentials(t *testing.T) {
	var targetRequests atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetRequests.Add(1); w.WriteHeader(200) }))
	defer target.Close()
	a, credentials := fixtureOpenCost(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) })
	_, err := a.Detect(context.Background(), credentials)
	assert.ErrorIs(t, err, ErrOpenCostUnavailable)
	assert.Zero(t, targetRequests.Load())
}

func TestOpenCostAllocationAggregatesLabelsAndPreservesTrace(t *testing.T) {
	workspaceID := primitive.NewObjectID().Hex()
	payload := fmt.Sprintf(`{"code":200,"data":[{
	 "one":{"totalCost":4.5,"requestCost":4,"usageCost":2,"properties":{"namespace":"prod","controller":"web","labels":{"kubeorch.io/workspace-id":"%s","kubeorch.io/application-id":"checkout","kubeorch.io/component":"api","kubeorch.io/release":"r2"}}},
	 "two":{"totalCost":3.5,"requestCost":6,"usageCost":3,"properties":{"namespace":"prod","controller":"web","labels":{"kubeorch_io_workspace_id":"%s","kubeorch_io_application_id":"checkout","kubeorch_io_component":"api","kubeorch_io_release":"r2"}}},
	 "foreign":{"totalCost":9000,"properties":{"labels":{"kubeorch.io/workspace-id":"another-workspace","kubeorch.io/application-id":"secret-app","kubeorch.io/environment-id":"secret-env"}}}
	}]}`, workspaceID, workspaceID)
	a, credentials := fixtureOpenCost(t, fixtureProvider(t, payload))
	query := OpenCostQuery{Start: costFixtureNow.Add(-24 * time.Hour), End: costFixtureNow, WorkspaceID: workspaceID, Limit: 500}
	response, err := a.Query(context.Background(), credentials, query)
	require.NoError(t, err)
	assert.Equal(t, 8.0, response.Summary.TotalCost)
	require.Len(t, response.Items, 1)
	assert.Equal(t, "checkout", response.Items[0].Attribution.Application)
	assert.Equal(t, "prod", response.Items[0].Attribution.Environment)
	assert.Equal(t, "api", response.Items[0].Attribution.Component)
	assert.Equal(t, "r2", response.Items[0].Attribution.Release)
	require.NotNil(t, response.Summary.Efficiency.TotalEfficiency)
	assert.Equal(t, 0.5, *response.Summary.Efficiency.TotalEfficiency)
	assert.Equal(t, query.Start, response.Source.QueryWindow.Start)
	assert.Equal(t, query.End, response.Source.QueryWindow.End)
	assert.Equal(t, openCostAllocationPath, response.Source.QueryPath)
	assert.Equal(t, "v1.119.0", response.Source.Version)
	serialized, err := json.Marshal(response)
	require.NoError(t, err)
	assert.NotContains(t, string(serialized), "private-fixture-token")
	assert.NotContains(t, string(serialized), "secret-app")
}

func TestOpenCostAllocationUnavailableUnmappedAndStale(t *testing.T) {
	workspaceID := primitive.NewObjectID().Hex()
	for _, tc := range []struct {
		name, payload string
		status        models.CostDataStatus
	}{
		{"empty", `{"data":[]}`, models.CostUnavailable},
		{"missing-workspace", `{"data":[{"one":{"totalCost":2,"properties":{"namespace":"prod"}}}]}`, models.CostUnmapped},
		{"stale", fmt.Sprintf(`{"data":[{"one":{"totalCost":2,"end":"2026-10-10T12:00:00Z","properties":{"labels":{"kubeorch.io/workspace-id":"%s","kubeorch.io/application-id":"a","kubeorch.io/environment-id":"e"}}}}]}`, workspaceID), models.CostStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, credentials := fixtureOpenCost(t, fixtureProvider(t, tc.payload))
			response, err := a.Query(context.Background(), credentials, OpenCostQuery{Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow, WorkspaceID: workspaceID})
			require.NoError(t, err)
			assert.Equal(t, tc.status, response.Status)
			if tc.status == models.CostUnmapped {
				assert.Zero(t, response.Summary.TotalCost)
			}
		})
	}
}

func TestOpenCostQueryWindowAndResponseBounds(t *testing.T) {
	a, credentials := fixtureOpenCost(t, fixtureProvider(t, `{"data":[]}`))
	for _, query := range []OpenCostQuery{
		{}, {Start: costFixtureNow, End: costFixtureNow}, {Start: costFixtureNow.Add(-8 * 24 * time.Hour), End: costFixtureNow},
		{Start: costFixtureNow, End: costFixtureNow.Add(2 * time.Hour)}, {Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow, Limit: 1001},
		{Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow, WorkspaceID: "w", GroupBy: []string{"invalid"}},
	} {
		_, err := a.Query(context.Background(), credentials, query)
		assert.ErrorIs(t, err, ErrOpenCostInvalidWindow)
	}
	a.maxBodySize = 20
	_, err := a.Detect(context.Background(), credentials)
	assert.ErrorIs(t, err, ErrOpenCostUnavailable)
}

func TestOpenCostSevenDayComparisonHasEqualSourceWindows(t *testing.T) {
	workspaceID := primitive.NewObjectID().Hex()
	var windows []string
	a, credentials := fixtureOpenCost(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == openCostHealthPath {
			_, _ = fmt.Fprint(w, `{"version":"1.119.0"}`)
			return
		}
		window := r.URL.Query().Get("window")
		assert.Equal(t, "true", r.URL.Query().Get("accumulate"))
		windows = append(windows, window)
		cost := 20
		if strings.HasPrefix(window, "2026-10-04") {
			cost = 10
		}
		_, _ = fmt.Fprintf(w, `{"data":[{"a":{"totalCost":%d,"properties":{"labels":{"kubeorch.io/workspace-id":"%s","kubeorch.io/application-id":"a","kubeorch.io/environment-id":"e"}}}}]}`, cost, workspaceID)
	})
	response, err := a.Query(context.Background(), credentials, OpenCostQuery{Start: costFixtureNow.Add(-24 * time.Hour), End: costFixtureNow, WorkspaceID: workspaceID, IncludeSevenDay: true})
	require.NoError(t, err)
	require.NotNil(t, response.SevenDay)
	require.NotNil(t, response.SevenDay.Change)
	assert.Equal(t, 10.0, *response.SevenDay.Change)
	require.NotNil(t, response.SevenDay.ChangePercent)
	assert.Equal(t, 100.0, *response.SevenDay.ChangePercent)
	assert.Equal(t, 24*time.Hour, response.SevenDay.CurrentWindow.End.Sub(response.SevenDay.CurrentWindow.Start))
	assert.Equal(t, 24*time.Hour, response.SevenDay.PreviousWindow.End.Sub(response.SevenDay.PreviousWindow.Start))
	assert.Contains(t, windows, "2026-10-04T12:00:00Z,2026-10-05T12:00:00Z")
}

func TestOpenCostRetriesOnlyTransientResponsesAndHasDeadline(t *testing.T) {
	var calls atomic.Int32
	a, credentials := fixtureOpenCost(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			_, _ = fmt.Fprint(w, "SECRET")
			return
		}
		if r.URL.Path == openCostHealthPath {
			_, _ = fmt.Fprint(w, `{"version":"1.119.0"}`)
		} else {
			_, _ = fmt.Fprint(w, `{"data":[]}`)
		}
	})
	a.maxRetries = 1
	_, err := a.Detect(context.Background(), credentials)
	require.NoError(t, err)
	assert.Equal(t, int32(3), calls.Load())
	unauthorizedCalls := atomic.Int32{}
	a, credentials = fixtureOpenCost(t, func(w http.ResponseWriter, r *http.Request) { unauthorizedCalls.Add(1); w.WriteHeader(401) })
	a.maxRetries = 2
	_, err = a.Detect(context.Background(), credentials)
	assert.ErrorIs(t, err, ErrOpenCostUnauthorized)
	assert.Equal(t, int32(1), unauthorizedCalls.Load())
	a, credentials = fixtureOpenCost(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	a.timeout = 10 * time.Millisecond
	_, err = a.Detect(context.Background(), credentials)
	assert.ErrorIs(t, err, ErrOpenCostDisconnected)
}

func TestOpenCostServiceUsesEncryptedConnectionAndCanonicalWorkspace(t *testing.T) {
	workspaceID := primitive.NewObjectID()
	a, credentials := fixtureOpenCost(t, fixtureProvider(t, fmt.Sprintf(`{"data":[{"a":{"totalCost":3,"properties":{"labels":{"kubeorch.io/workspace-id":"%s","kubeorch.io/application-id":"a","kubeorch.io/environment-id":"e"}}}}]}`, workspaceID.Hex())))
	cipher, err := NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
	require.NoError(t, err)
	store := repositories.NewIntegrationConnectionMemoryStore()
	connections := NewIntegrationConnectionService(store, cipher, a)
	connection, err := connections.Create(context.Background(), workspaceID, primitive.NewObjectID(), "cost-fixture", models.CreateIntegrationConnectionRequest{Provider: OpenCostProvider, Name: "Costs", Credentials: credentials})
	require.NoError(t, err)
	id, err := primitive.ObjectIDFromHex(connection.ID)
	require.NoError(t, err)
	service := NewOpenCostCostService(store, cipher, a)
	response, err := service.Query(context.Background(), workspaceID, id, OpenCostQuery{Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow, WorkspaceID: "attacker-override"})
	require.NoError(t, err)
	assert.Equal(t, 3.0, response.Summary.TotalCost)
	_, err = service.Query(context.Background(), primitive.NewObjectID(), id, OpenCostQuery{})
	assert.ErrorIs(t, err, ErrIntegrationNotFound)
	unconfigured := NewOpenCostCostService(store, nil, a)
	_, err = unconfigured.Query(context.Background(), workspaceID, id, OpenCostQuery{})
	assert.ErrorIs(t, err, ErrOpenCostCredentialStore)
	_, err = NewIntegrationConnectionService(store, UnconfiguredCredentialCipher{}, a).Create(context.Background(), workspaceID, primitive.NewObjectID(), "no-key", models.CreateIntegrationConnectionRequest{Provider: OpenCostProvider, Name: "Costs", Credentials: credentials})
	assert.Error(t, err)
}

func TestAESCredentialRoundTripAndTamperRejection(t *testing.T) {
	cipher, err := NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
	require.NoError(t, err)
	values := map[string]string{"token": "first=line\nsecond=line", "baseUrl": "https://allowed.example"}
	encrypted, err := cipher.Encrypt(values)
	require.NoError(t, err)
	decrypted, err := cipher.Decrypt(encrypted)
	require.NoError(t, err)
	assert.Equal(t, values, decrypted)
	_, err = cipher.Decrypt(encrypted[:len(encrypted)-2] + "AA")
	assert.Error(t, err)
	assert.False(t, errors.Is(err, ErrOpenCostDisconnected))
}

func TestOpenCostComparisonPreservesPriorQualityAndZeroSemantics(t *testing.T) {
	workspaceID := primitive.NewObjectID().Hex()
	for _, tc := range []struct {
		name, prior string
		status      models.CostDataStatus
		delta       bool
	}{
		{"no-records", `{"data":[]}`, models.CostUnavailable, false},
		{"unmapped", `{"data":[{"a":{"totalCost":8,"properties":{"namespace":"prod"}}}]}`, models.CostUnmapped, false},
		{"stale", fmt.Sprintf(`{"data":[{"a":{"totalCost":8,"end":"2026-10-02T12:00:00Z","properties":{"labels":{"kubeorch.io/workspace-id":"%s"}}}}]}`, workspaceID), models.CostStale, false},
		{"observed-zero", fmt.Sprintf(`{"data":[{"a":{"totalCost":0,"properties":{"labels":{"kubeorch.io/workspace-id":"%s"}}}}]}`, workspaceID), models.CostAvailable, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, credentials := fixtureOpenCost(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == openCostHealthPath {
					_, _ = fmt.Fprint(w, `{"version":"1.119.0"}`)
					return
				}
				if strings.HasPrefix(r.URL.Query().Get("window"), "2026-10-04") {
					_, _ = fmt.Fprint(w, tc.prior)
					return
				}
				_, _ = fmt.Fprintf(w, `{"data":[{"a":{"totalCost":5,"properties":{"labels":{"kubeorch.io/workspace-id":"%s"}}}}]}`, workspaceID)
			})
			response, err := a.Query(context.Background(), credentials, OpenCostQuery{Start: costFixtureNow.Add(-24 * time.Hour), End: costFixtureNow, WorkspaceID: workspaceID, IncludeSevenDay: true})
			require.NoError(t, err)
			require.NotNil(t, response.SevenDay)
			assert.Equal(t, tc.status, response.SevenDay.Status)
			assert.Nil(t, response.SevenDay.ChangePercent)
			if tc.delta {
				require.NotNil(t, response.SevenDay.Change)
				assert.Equal(t, 5.0, *response.SevenDay.Change)
			} else {
				assert.Nil(t, response.SevenDay.Change)
			}
		})
	}
}

func TestOpenCostSelectedDimensionsAndResourceEfficiencyAggregate(t *testing.T) {
	workspaceID := primitive.NewObjectID().Hex()
	payload := fmt.Sprintf(`{"data":[{
	"a":{"totalCost":7,"cpuCost":2,"ramCost":4,"cpuCoreRequestAverage":4,"cpuCoreUsageAverage":2,"ramByteRequestAverage":100,"ramByteUsageAverage":25,"properties":{"labels":{"kubeorch.io/workspace-id":"%s","kubeorch.io/application-id":"checkout","kubeorch.io/environment-id":"prod","kubeorch.io/component":"api"}}},
	"b":{"totalCost":7,"cpuCost":2,"ramCost":4,"cpuCoreRequestAverage":2,"cpuCoreUsageAverage":2,"ramByteRequestAverage":100,"ramByteUsageAverage":50,"properties":{"labels":{"kubeorch.io/workspace-id":"%s","kubeorch.io/application-id":"checkout","kubeorch.io/environment-id":"prod","kubeorch.io/component":"worker"}}}
	}]}`, workspaceID, workspaceID)
	a, credentials := fixtureOpenCost(t, fixtureProvider(t, payload))
	response, err := a.Query(context.Background(), credentials, OpenCostQuery{Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow, WorkspaceID: workspaceID, GroupBy: []string{"application"}, Limit: 1})
	require.NoError(t, err)
	require.Len(t, response.Items, 1)
	assert.Equal(t, 14.0, response.Items[0].Cost)
	assert.Empty(t, response.Items[0].Attribution.Component)
	assert.Equal(t, []string{"application"}, response.Source.AttributionDimensions)
	require.NotNil(t, response.Summary.Efficiency.TotalEfficiency)
	assert.InDelta(t, 0.5, *response.Summary.Efficiency.TotalEfficiency, 0.00001)
	assert.Equal(t, "container", response.Source.QueryParameters["aggregate"])
}

func TestOpenCostMatchingWorkspaceMissingCostNeverBecomesZero(t *testing.T) {
	workspaceID := primitive.NewObjectID().Hex()
	payload := fmt.Sprintf(`{"data":[{"a":{"properties":{"labels":{"kubeorch.io/workspace-id":"%s"}}}}]}`, workspaceID)
	a, credentials := fixtureOpenCost(t, fixtureProvider(t, payload))
	_, err := a.Query(context.Background(), credentials, OpenCostQuery{Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow, WorkspaceID: workspaceID})
	assert.ErrorIs(t, err, ErrOpenCostUnavailable)
}

func TestOpenCostNullAndNonNumericCostsRemainUnavailable(t *testing.T) {
	workspaceID := primitive.NewObjectID().Hex()
	for _, rawCost := range []string{"null", `"0"`, "false", "{}", "[]"} {
		t.Run(rawCost, func(t *testing.T) {
			payload := fmt.Sprintf(`{"data":[{"a":{"totalCost":%s,"properties":{"labels":{"kubeorch.io/workspace-id":"%s"}}}}]}`, rawCost, workspaceID)
			a, credentials := fixtureOpenCost(t, fixtureProvider(t, payload))
			_, err := a.Query(context.Background(), credentials, OpenCostQuery{Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow, WorkspaceID: workspaceID})
			assert.ErrorIs(t, err, ErrOpenCostUnavailable)
		})
	}
}

func TestOpenCostNullEfficiencyIsUnavailableAndOmitted(t *testing.T) {
	workspaceID := primitive.NewObjectID().Hex()
	payload := fmt.Sprintf(`{"data":[{"a":{"totalCost":5,"totalEfficiency":null,"cpuEfficiency":null,"ramEfficiency":null,"requestCost":null,"usageCost":null,"cpuCost":2,"ramCost":3,"cpuCoreRequestAverage":2,"cpuCoreUsageAverage":null,"ramByteRequestAverage":100,"ramByteUsageAverage":null,"properties":{"labels":{"kubeorch.io/workspace-id":"%s"}}}}]}`, workspaceID)
	a, credentials := fixtureOpenCost(t, fixtureProvider(t, payload))
	response, err := a.Query(context.Background(), credentials, OpenCostQuery{Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow, WorkspaceID: workspaceID})
	require.NoError(t, err)
	require.Len(t, response.Items, 1)
	assert.Equal(t, models.CostAvailable, response.Status)
	assert.Equal(t, 5.0, response.Summary.TotalCost)
	assert.Equal(t, models.CostUnavailable, response.Items[0].Efficiency.Status)
	assert.Equal(t, models.CostUnavailable, response.Summary.Efficiency.Status)
	serialized, err := json.Marshal(response)
	require.NoError(t, err)
	for _, field := range []string{`"totalEfficiency"`, `"cpuEfficiency"`, `"ramEfficiency"`, `"requestCost"`, `"usageCost"`} {
		assert.NotContains(t, string(serialized), field)
	}
}
