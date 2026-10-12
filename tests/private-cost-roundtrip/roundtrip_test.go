package costintegration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/agent/internal/costs"
	"github.com/KubeOrch/agent/internal/transport"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/managedmanifest"
	"github.com/KubeOrch/core/pkg/template"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/routes"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func certificates(t *testing.T, id primitive.ObjectID) (*x509.CertPool, tls.Certificate, tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fixture-root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	raw, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	require.NoError(t, err)
	root, err := x509.ParseCertificate(raw)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(root)
	issue := func(serial int64, client bool) tls.Certificate {
		leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
		if client {
			uri, _ := url.Parse("spiffe://kubeorch/agent/" + id.Hex())
			cert.URIs = []*url.URL{uri}
			cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		} else {
			cert.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
			cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, cert, root, &leafKey.PublicKey, key)
		require.NoError(t, err)
		pk, err := x509.MarshalPKCS8PrivateKey(leafKey)
		require.NoError(t, err)
		result, err := tls.X509KeyPair(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk}))
		require.NoError(t, err)
		return result
	}
	return pool, issue(2, false), issue(3, true)
}

type applicationFixture struct {
	application models.Application
	environment models.Environment
}

func (s applicationFixture) GetApplication(_ context.Context, w, a primitive.ObjectID) (*models.Application, error) {
	if s.application.WorkspaceID != w || s.application.ID != a {
		return nil, services.ErrApplicationNotFound
	}
	return &s.application, nil
}

func (s applicationFixture) GetEnvironment(_ context.Context, w, e primitive.ObjectID) (*models.Environment, error) {
	if s.environment.WorkspaceID != w || s.environment.ID != e {
		return nil, services.ErrEnvironmentNotFound
	}
	return &s.environment, nil
}

func TestRealAgentWorkerMongoMTLSPrivateOpenCostExistingAPIs(t *testing.T) {
	uri := os.Getenv("AGENT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set AGENT_TEST_MONGO_URI to disposable Mongo")
	}
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer client.Disconnect(context.Background())
	db := client.Database("kubeorch_private_cost_e2e_" + primitive.NewObjectID().Hex())
	defer db.Drop(context.Background())
	agents := repositories.NewAgentRegistrationRepositoryWithDatabase(db)
	registrationService := services.NewAgentRegistrationService(agents)
	reg, secret, err := registrationService.CreateContext(ctx, primitive.NewObjectID(), primitive.NewObjectID(), "team-a", "private-cost", []string{"observe", models.AgentCostCapability})
	require.NoError(t, err)
	tasks := repositories.NewAgentCostTaskRepository(db)
	require.NoError(t, tasks.EnsureIndexes(ctx))
	costService := services.NewAgentCostService(agents, tasks)
	roots, serverCertificate, agentCertificate := certificates(t, reg.ID)
	router := routes.NewAgentMTLSRouter(registrationService, services.NewAgentObservationService(agents, repositories.NewMemoryAgentObservationStore()), costService)
	server := httptest.NewUnstartedServer(router)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCertificate}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	server.StartTLS()
	defer server.Close()
	agent := transport.New(transport.ClientOptions{Endpoint: server.URL, AgentID: reg.ID.Hex(), EnrollmentSecret: secret, RootCAs: roots, Certificates: []tls.Certificate{agentCertificate}})
	require.NoError(t, agent.Enroll(ctx))
	require.NoError(t, agent.Heartbeat(ctx))
	app := primitive.NewObjectID()
	const nodeID = "api/component"
	componentLabel := managedmanifest.ComponentLabel(nodeID)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "opencost.monitoring.svc:9003", r.Host)
		if r.URL.Path == "/installInfo" {
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "1.120.0", "secret": "provider-secret"})
			return
		}
		require.Equal(t, "/allocation/compute", r.URL.Path)
		require.Equal(t, `namespace:"team-a"`, r.URL.Query().Get("filter"))
		allocation := func(ns, workspace, env, application string, cost float64) any {
			return map[string]any{"properties": map[string]any{"namespace": ns, "labels": map[string]string{"kubeorch_io_workspace_id": workspace, "kubeorch_io_environment_id": env, "kubeorch_io_application_id": application, "kubeorch_io_component": componentLabel, "credential": "provider-secret"}}, "totalCost": cost, "cpuCost": 2, "cpuCoreRequestAverage": 2, "cpuCoreUsageAverage": 1}
		}
		conflicting := allocation("team-a", reg.WorkspaceID.Hex(), reg.EnvironmentID.Hex(), app.Hex(), 666).(map[string]any)
		conflicting["properties"].(map[string]any)["labels"].(map[string]string)["kubeorch.io/workspace-id"] = primitive.NewObjectID().Hex()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"allowed": allocation("team-a", reg.WorkspaceID.Hex(), reg.EnvironmentID.Hex(), app.Hex(), 12), "conflicting": conflicting, "foreign": allocation("team-b", reg.WorkspaceID.Hex(), reg.EnvironmentID.Hex(), app.Hex(), 999), "foreign-workspace": allocation("team-a", primitive.NewObjectID().Hex(), reg.EnvironmentID.Hex(), app.Hex(), 888), "unmapped": allocation("team-a", "", "", "", 777)}}, "secret": "provider-secret"})
	}))
	defer provider.Close()
	privateHTTP := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, strings.TrimPrefix(provider.URL, "http://"))
	}}}
	worker, err := costs.NewWorker(agent, costs.Options{Service: "opencost", Namespace: "monitoring", Port: 9003, HTTPClient: privateHTTP, PollInterval: 5 * time.Millisecond})
	require.NoError(t, err)
	workerCtx, workerCancel := context.WithCancel(ctx)
	defer workerCancel()
	workerDone := make(chan error, 1)
	go func() { workerDone <- worker.Run(workerCtx) }()
	connections := repositories.NewIntegrationConnectionMemoryStore()
	cipher, err := services.NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
	require.NoError(t, err)
	adapter := services.NewOpenCostAdapter(services.OpenCostAdapterConfig{AgentCosts: costService, MaxRetries: 0})
	integration := services.NewIntegrationConnectionService(connections, cipher, adapter).WithAgentCosts(costService)
	connection, err := integration.Create(ctx, reg.WorkspaceID, primitive.NewObjectID(), "private", models.CreateIntegrationConnectionRequest{Provider: "opencost", Name: "Private", Transport: "agent", AgentRegistrationID: reg.ID.Hex(), EnvironmentID: reg.EnvironmentID.Hex(), Credentials: map[string]string{"currency": "USD"}})
	require.NoError(t, err)
	require.Equal(t, models.IntegrationHealthy, connection.Status)
	connectionID, err := primitive.ObjectIDFromHex(connection.ID)
	require.NoError(t, err)
	application := services.NewOpenCostCostService(connections, cipher, adapter)
	end := time.Now().UTC().Truncate(time.Second)
	_, err = application.Query(ctx, reg.WorkspaceID, connectionID, services.OpenCostQuery{Start: end.Add(-time.Hour), End: end, EnvironmentID: primitive.NewObjectID().Hex()})
	require.ErrorIs(t, err, services.ErrOpenCostInvalidConfig)
	fixture := applicationFixture{
		application: models.Application{ID: app, WorkspaceID: reg.WorkspaceID, EnvironmentID: reg.EnvironmentID, DesiredState: map[string]any{"nodes": []any{
			map[string]any{"id": nodeID, "type": "deployment", "data": map[string]any{"templateValues": map[string]any{"Name": "api", "Namespace": reg.Namespace, "Image": "nginx:stable", "Port": 8080}}},
		}}},
		environment: models.Environment{ID: reg.EnvironmentID, WorkspaceID: reg.WorkspaceID},
	}
	delivery := services.NewApplicationDeliveryService(fixture, template.NewEngine("../../templates"), application)
	manifests, err := delivery.Manifests(ctx, reg.WorkspaceID, app)
	require.NoError(t, err)
	require.Equal(t, componentLabel, manifests.Components[0].ComponentLabel)
	labels := manifests.Manifests[0]["spec"].(map[string]any)["template"].(map[string]any)["metadata"].(map[string]any)["labels"].(map[string]any)
	require.Equal(t, componentLabel, labels["kubeorch.io/component"])
	applicationResult, err := delivery.Costs(ctx, reg.WorkspaceID, app, connectionID, services.OpenCostQuery{Start: end.Add(-time.Hour), End: end, IncludeSevenDay: true})
	require.NoError(t, err)
	require.Len(t, applicationResult.Components, 1)
	require.Equal(t, nodeID, applicationResult.Components[0].NodeID)
	require.NotNil(t, applicationResult.Components[0].Cost)
	require.Equal(t, 12.0, *applicationResult.Components[0].Cost)
	result := applicationResult.Costs
	require.Equal(t, models.CostAvailable, result.Status)
	require.Equal(t, 12.0, result.Summary.TotalCost)
	require.Len(t, result.Items, 1)
	require.Equal(t, app.Hex(), result.Items[0].Attribution.Application)
	require.NotNil(t, result.SevenDay)
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "provider-secret")
	// Installation discovery plus immediate current/prior refreshes exceed the
	// eight-lease cap in total, while only unfinished work occupies capacity.
	for refresh := 0; refresh < 3; refresh++ {
		refreshed, err := delivery.Costs(ctx, reg.WorkspaceID, app, connectionID, services.OpenCostQuery{Start: end.Add(-time.Hour), End: end, IncludeSevenDay: true})
		require.NoError(t, err, "immediate refresh %d failed despite an idle Agent", refresh)
		require.Equal(t, 12.0, refreshed.Costs.Summary.TotalCost)
		require.Len(t, refreshed.Components, 1)
		require.Equal(t, nodeID, refreshed.Components[0].NodeID)
	}
	cursor, err := db.Collection("agent_cost_tasks").Find(ctx, bson.M{})
	require.NoError(t, err)
	var rows []models.AgentCostTask
	require.NoError(t, cursor.All(ctx, &rows))
	require.Len(t, rows, 18)
	leases, err := db.Collection("agent_cost_slots").CountDocuments(ctx, bson.M{"expires_at": bson.M{"$gt": time.Now()}})
	require.NoError(t, err)
	require.Zero(t, leases, "finished requests retain in-flight capacity")
	for _, row := range rows {
		encoded := row.Result.Body
		require.NotContains(t, string(encoded), "provider-secret")
		require.NotContains(t, string(encoded), "team-b")
		for _, cost := range []string{`"totalCost":999`, `"totalCost":888`, `"totalCost":777`, `"totalCost":666`} {
			require.NotContains(t, string(encoded), cost)
		}
	}
	// Exercise the actual session-bound result routes, including deterministic
	// duplicate replay and strict persistence-boundary schema rejection.
	var completed models.AgentCostTask
	require.NoError(t, db.Collection("agent_cost_tasks").FindOne(ctx, bson.M{"request.operation": "installInfo"}).Decode(&completed))
	agentTask := transport.CostTask{ID: completed.ID.Hex(), SessionID: completed.SessionID.Hex(), WorkspaceID: completed.WorkspaceID.Hex(), EnvironmentID: completed.EnvironmentID.Hex(), Namespace: completed.Namespace, ExpiresAt: completed.ExpiresAt, Request: transport.CostRequest{Operation: "installInfo"}}
	good := transport.CostResult{StatusCode: 200, Body: json.RawMessage(`{"version":"1.120.0"}`)}
	require.NoError(t, agent.CompleteCostTask(ctx, agentTask, good))
	conflict := good
	conflict.Body = json.RawMessage(`{"version":"1.119.0"}`)
	require.True(t, errors.Is(agent.CompleteCostTask(ctx, agentTask, conflict), transport.ErrRequestRejected))
	unsafe := good
	unsafe.Body = json.RawMessage(`{"version":"1.120.0","credential":"secret"}`)
	require.True(t, errors.Is(agent.CompleteCostTask(ctx, agentTask, unsafe), transport.ErrRequestRejected))
	_, err = application.Query(ctx, primitive.NewObjectID(), connectionID, services.OpenCostQuery{Start: end.Add(-time.Hour), End: end})
	require.Error(t, err)
	workerCancel()
	select {
	case <-workerDone:
	case <-time.After(time.Second):
		t.Fatal("worker failed to cancel")
	}
	require.NoError(t, registrationService.RevokeScopedContext(ctx, reg.WorkspaceID, reg.ID))
	_, err = application.Detect(ctx, reg.WorkspaceID, connectionID)
	require.ErrorIs(t, err, services.ErrOpenCostDisconnected)
	require.ErrorIs(t, agent.CompleteCostTask(ctx, agentTask, good), transport.ErrRevoked, "revoked session replayed a retained completed receipt")
}
