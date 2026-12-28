package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/managedmanifest"
	"github.com/KubeOrch/core/pkg/template"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"gopkg.in/yaml.v3"
)

func deliveryFixture(namespace string) (*ApplicationDeliveryService, *models.Application) {
	store := newMemoryEnvironmentApplicationStore()
	w, e, a := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	application := &models.Application{ID: a, WorkspaceID: w, EnvironmentID: e, DesiredState: map[string]any{"nodes": []any{
		map[string]any{"id": "api/node", "type": "deployment", "data": map[string]any{"templateValues": map[string]any{"Name": "api", "Namespace": namespace, "Image": "nginx:stable", "Port": 8080}}},
		map[string]any{"id": "api-service", "type": "service", "data": map[string]any{"templateValues": map[string]any{"Name": "api", "Namespace": namespace, "TargetApp": "api", "Port": 80, "TargetPort": 8080}}},
		map[string]any{"id": "daily-task", "type": "cronjob", "data": map[string]any{"templateValues": map[string]any{"Name": "daily-task", "Namespace": namespace, "Schedule": "0 * * * *", "Image": "busybox:stable"}}},
	}}}
	store.applications[a] = application
	store.environments[e] = &models.Environment{ID: e, WorkspaceID: w}
	return NewApplicationDeliveryService(store, template.NewEngine(filepath.Join("..", "templates")), nil), application
}
func TestApplicationManifestsGenerateRealTemplatesAndNodeLabelMapping(t *testing.T) {
	s, app := deliveryFixture("test")
	before, _ := json.Marshal(app.DesiredState)
	result, err := s.Manifests(context.Background(), app.WorkspaceID, app.ID)
	require.NoError(t, err)
	require.Len(t, result.Manifests, 3)
	require.Len(t, result.Components, 3)
	assert.Equal(t, app.WorkspaceID.Hex(), result.WorkspaceID)
	for _, component := range result.Components {
		if component.NodeID == "api/node" {
			assert.Equal(t, managedmanifest.ComponentLabel("api/node"), component.ComponentLabel)
		}
	}
	decoder := yaml.NewDecoder(strings.NewReader(result.YAML))
	for _, manifest := range result.Manifests {
		var decoded map[string]any
		require.NoError(t, decoder.Decode(&decoded))
		assert.Equal(t, manifest["kind"], decoded["kind"])
		labels := decoded["metadata"].(map[string]any)["labels"].(map[string]any)
		assert.Equal(t, app.WorkspaceID.Hex(), labels[managedmanifest.Prefix+"workspace-id"])
		assert.Equal(t, app.ID.Hex(), labels[managedmanifest.Prefix+"application-id"])
		assert.Equal(t, app.EnvironmentID.Hex(), labels[managedmanifest.Prefix+"environment-id"])
		assert.Equal(t, result.Revision, labels[managedmanifest.Prefix+"release"])
	}
	after, _ := json.Marshal(app.DesiredState)
	assert.Equal(t, string(before), string(after))
	again, err := s.Manifests(context.Background(), app.WorkspaceID, app.ID)
	require.NoError(t, err)
	assert.Equal(t, result.YAML, again.YAML)
	deployment := result.Manifests[0]["spec"].(map[string]any)
	assert.Equal(t, map[string]any{"matchLabels": map[string]any{"app": "api"}}, deployment["selector"])
}
func TestApplicationExportRejectsSpoofedScopeAndAmbiguousGraph(t *testing.T) {
	for _, key := range []string{"workspaceId", "applicationId", "environmentId"} {
		s, app := deliveryFixture("test")
		app.DesiredState[key] = primitive.NewObjectID().Hex()
		_, err := s.Manifests(context.Background(), app.WorkspaceID, app.ID)
		require.ErrorIs(t, err, ErrInvalidApplicationData)
	}
	s, app := deliveryFixture("test")
	nodes := app.DesiredState["nodes"].([]any)
	first := nodes[0].(map[string]any)
	first["data"].(map[string]any)["templateValues"].(map[string]any)["Labels"] = map[string]any{managedmanifest.Prefix + "application-id": "another-app"}
	_, err := s.Manifests(context.Background(), app.WorkspaceID, app.ID)
	require.ErrorIs(t, err, ErrInvalidApplicationData)
	s, app = deliveryFixture("test")
	app.DesiredState["nodes"].([]any)[1].(map[string]any)["id"] = "api/node"
	_, err = s.Manifests(context.Background(), app.WorkspaceID, app.ID)
	require.ErrorIs(t, err, ErrInvalidApplicationData)
	s, app = deliveryFixture("test")
	app.DesiredState["nodes"].([]any)[1].(map[string]any)["id"] = managedmanifest.ComponentLabel("api/node")
	_, err = s.Manifests(context.Background(), app.WorkspaceID, app.ID)
	require.ErrorContains(t, err, "collide")
	s, app = deliveryFixture("test")
	_, err = s.Manifests(context.Background(), primitive.NewObjectID(), app.ID)
	require.ErrorIs(t, err, ErrApplicationNotFound)
}
func TestApplicationExportConsumesRawManagedObjects(t *testing.T) {
	s, app := deliveryFixture("test")
	app.DesiredState["nodes"] = []any{map[string]any{"id": "volume", "type": "persistentvolumeclaim", "data": map[string]any{"manifest": map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": "data"}, "spec": map[string]any{"accessModes": []any{"ReadWriteOnce"}, "resources": map[string]any{"requests": map[string]any{"storage": "1Gi"}}}}}}}
	result, err := s.Manifests(context.Background(), app.WorkspaceID, app.ID)
	require.NoError(t, err)
	assert.Equal(t, "volume", result.Manifests[0]["metadata"].(map[string]any)["labels"].(map[string]any)[managedmanifest.Prefix+"component"])
}

func rawDeployment() map[string]any {
	return map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "api"}, "spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "api"}}, "template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": "api"}}, "spec": map[string]any{"containers": []any{map[string]any{"name": "api", "image": "nginx:stable"}}}}}}
}
func TestApplicationExportRejectsMalformedAPIVersionNamespaceAndVersionAliases(t *testing.T) {
	for _, value := range []any{nil, 123, map[string]any{"bad": "version"}, "", "apps/", "Apps/v1", "apps/invalid", "apps/v1/extra", "batch/v1"} {
		s, app := deliveryFixture("test")
		manifest := rawDeployment()
		manifest["apiVersion"] = value
		app.DesiredState["nodes"] = []any{map[string]any{"id": "api", "type": "deployment", "data": map[string]any{"manifest": manifest}}}
		_, err := s.Manifests(context.Background(), app.WorkspaceID, app.ID)
		require.ErrorIs(t, err, ErrInvalidApplicationData)
	}
	for _, value := range []any{nil, 123, map[string]any{"bad": "namespace"}, "", "Uppercase", "namespace/another", strings.Repeat("n", 64)} {
		s, app := deliveryFixture("test")
		manifest := rawDeployment()
		manifest["metadata"].(map[string]any)["namespace"] = value
		app.DesiredState["nodes"] = []any{map[string]any{"id": "api", "type": "deployment", "data": map[string]any{"manifest": manifest}}}
		_, err := s.Manifests(context.Background(), app.WorkspaceID, app.ID)
		require.ErrorIs(t, err, ErrInvalidApplicationData)
	}
	s, app := deliveryFixture("test")
	one, two := rawDeployment(), rawDeployment()
	two["apiVersion"] = "apps/v1beta1"
	two["metadata"].(map[string]any)["namespace"] = "default"
	app.DesiredState["nodes"] = []any{map[string]any{"id": "first", "type": "deployment", "data": map[string]any{"manifest": one}}, map[string]any{"id": "second", "type": "deployment", "data": map[string]any{"manifest": two}}}
	_, err := s.Manifests(context.Background(), app.WorkspaceID, app.ID)
	require.ErrorContains(t, err, "duplicate generated resource")
}

type captureApplicationCost struct {
	query  OpenCostQuery
	result models.OpenCostCostResponse
}

func (f *captureApplicationCost) Query(_ context.Context, _, _ primitive.ObjectID, q OpenCostQuery) (models.OpenCostCostResponse, error) {
	f.query = q
	return f.result, nil
}
func TestApplicationCostsDeriveAuthorityAndMapZeroUnknownUnmappedComponents(t *testing.T) {
	s, app := deliveryFixture("test")
	f := &captureApplicationCost{result: models.OpenCostCostResponse{Status: models.CostAvailable, Currency: "USD", Items: []models.CostAllocation{{Attribution: models.CostAttribution{Component: managedmanifest.ComponentLabel("api/node")}, Cost: 0}, {Attribution: models.CostAttribution{Component: "not-a-canvas-node"}, Cost: 12}}}}
	s.costs = f
	result, err := s.Costs(context.Background(), app.WorkspaceID, app.ID, primitive.NewObjectID(), OpenCostQuery{ApplicationID: "spoofed", EnvironmentID: "spoofed", GroupBy: []string{"release"}})
	require.NoError(t, err)
	assert.Equal(t, app.ID.Hex(), f.query.ApplicationID)
	assert.Equal(t, app.EnvironmentID.Hex(), f.query.EnvironmentID)
	assert.Equal(t, app.WorkspaceID.Hex(), f.query.WorkspaceID)
	assert.Equal(t, []string{"workspace", "application", "environment", "component"}, f.query.GroupBy)
	assert.Equal(t, 1, result.UnmappedComponentCount)
	for _, row := range result.Components {
		if row.NodeID == "api/node" {
			require.NotNil(t, row.Cost)
			assert.Zero(t, *row.Cost)
			assert.Equal(t, models.CostAvailable, row.Status)
		} else {
			assert.Nil(t, row.Cost)
			assert.Equal(t, models.CostUnknown, row.Status)
		}
	}
	f.result.Status = models.CostStale
	result, err = s.Costs(context.Background(), app.WorkspaceID, app.ID, primitive.NewObjectID(), OpenCostQuery{})
	require.NoError(t, err)
	for _, component := range result.Components {
		if component.NodeID == "api/node" {
			assert.Equal(t, models.CostStale, component.Status)
		}
	}
}
func allocationFor(app, env, component string, cost any, end time.Time) map[string]any {
	return map[string]any{"totalCost": cost, "end": end.Format(time.RFC3339), "properties": map[string]any{"labels": map[string]string{"kubeorch.io/workspace-id": "workspace", "kubeorch.io/application-id": app, "kubeorch.io/environment-id": env, "kubeorch.io/component": component}}}
}
func TestApplicationCurrentAndPriorFilterBeforeTotalsAndComparison(t *testing.T) {
	a, credentials := fixtureOpenCost(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == openCostHealthPath {
			_, _ = fmt.Fprint(w, `{"version":"v1.119.0"}`)
			return
		}
		cost := 20.
		if strings.Contains(r.URL.Query().Get("window"), costFixtureNow.Add(-7*24*time.Hour).Add(-time.Hour).Format(time.RFC3339)) {
			cost = 5.
		}
		allocations := map[string]any{"target": allocationFor("app", "env", "api", cost, costFixtureNow), "other-app": allocationFor("other", "env", "api", 900, costFixtureNow), "other-env": allocationFor("app", "other", "api", 700, costFixtureNow.Add(-24*time.Hour)), "invalid-other": allocationFor("other", "env", "api", nil, costFixtureNow)}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": []any{allocations}}))
	})
	result, err := a.Query(context.Background(), credentials, OpenCostQuery{WorkspaceID: "workspace", ApplicationID: "app", EnvironmentID: "env", Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow, IncludeSevenDay: true})
	require.NoError(t, err)
	assert.Equal(t, models.CostAvailable, result.Status)
	assert.Equal(t, 20., result.Summary.TotalCost)
	require.Len(t, result.Items, 1)
	require.NotNil(t, result.SevenDay)
	require.NotNil(t, result.SevenDay.PreviousCost)
	assert.Equal(t, 5., *result.SevenDay.PreviousCost)
	assert.Equal(t, 15., *result.SevenDay.Change)
	assert.Equal(t, 300., *result.SevenDay.ChangePercent)
}
func TestScopedAllocationQualityAndCanonicalEnvironmentOnlyFilter(t *testing.T) {
	window := OpenCostQueryWindow{Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow}
	for _, tc := range []struct {
		name    string
		records map[string]any
		status  models.CostDataStatus
		count   int
	}{
		{"empty", map[string]any{}, models.CostUnavailable, 0},
		{"zero", map[string]any{"target": allocationFor("app", "env", "api", 0, costFixtureNow)}, models.CostAvailable, 1},
		{"stale", map[string]any{"target": allocationFor("app", "env", "api", 3, costFixtureNow.Add(-time.Hour))}, models.CostStale, 1},
		{"missing-canonical", map[string]any{"unknown": map[string]any{"totalCost": 9, "properties": map[string]any{"labels": map[string]string{"kubeorch.io/workspace-id": "workspace", "app": "app", "namespace": "env"}}}}, models.CostUnmapped, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"data": []any{tc.records}})
			result, err := parseScopedAllocationResponse(body, OpenCostQuery{WorkspaceID: "workspace", ApplicationID: "app", EnvironmentID: "env"}, "USD", window, costFixtureNow)
			require.NoError(t, err)
			assert.Equal(t, tc.status, result.Status)
			assert.Len(t, result.Items, tc.count)
		})
	}
	body, _ := json.Marshal(map[string]any{"data": []any{map[string]any{"a": allocationFor("app", "env", "api", 2, costFixtureNow), "b": allocationFor("other", "env", "api", 4, costFixtureNow), "c": allocationFor("app", "elsewhere", "api", 100, costFixtureNow)}}})
	result, err := parseScopedAllocationResponse(body, OpenCostQuery{WorkspaceID: "workspace", EnvironmentID: "env"}, "USD", window, costFixtureNow)
	require.NoError(t, err)
	assert.Equal(t, 6., result.Summary.TotalCost)
}

func TestScopedAllocationsUseSanitizedCanonicalLabelsAndRejectConflicts(t *testing.T) {
	window := OpenCostQueryWindow{Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow}
	labels := map[string]string{"kubeorch_io_workspace_id": "workspace", "kubeorch_io_application_id": "app", "kubeorch_io_environment_id": "env", "kubeorch_io_component": "api", "kubeorch_io_release": "r-123"}
	encode := func(labels map[string]string) []byte {
		body, _ := json.Marshal(map[string]any{"data": []any{map[string]any{"record": map[string]any{"totalCost": 2, "properties": map[string]any{"labels": labels}}}}})
		return body
	}
	query := OpenCostQuery{WorkspaceID: "workspace", ApplicationID: "app", EnvironmentID: "env"}
	result, err := parseScopedAllocationResponse(encode(labels), query, "USD", window, costFixtureNow)
	require.NoError(t, err)
	require.Len(t, result.Items, 1)
	assert.Equal(t, "api", result.Items[0].Attribution.Component)
	assert.Equal(t, "r-123", result.Items[0].Attribution.Release)
	for _, suffix := range []string{"workspace-id", "application-id", "environment-id", "component", "release"} {
		conflict := map[string]string{}
		for key, value := range labels {
			conflict[key] = value
		}
		conflict["kubeorch.io/"+suffix] = "conflicting"
		result, err := parseScopedAllocationResponse(encode(conflict), query, "USD", window, costFixtureNow)
		require.ErrorIs(t, err, ErrOpenCostUnavailable)
		assert.Empty(t, result.Items)
		assert.Zero(t, result.Summary.TotalCost)
	}
	delete(labels, "kubeorch_io_workspace_id")
	labels["workspace"] = "workspace"
	result, err = parseScopedAllocationResponse(encode(labels), query, "USD", window, costFixtureNow)
	require.NoError(t, err)
	assert.Equal(t, models.CostUnmapped, result.Status)
	assert.Empty(t, result.Items)
	assert.Zero(t, result.Summary.TotalCost)
}

func TestSanitizedApplicationCostCurrentPriorAndCanvasNodeMapping(t *testing.T) {
	s, app := deliveryFixture("test")
	a, credentials := fixtureOpenCost(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == openCostHealthPath {
			_, _ = fmt.Fprint(w, `{"version":"v1.119.0"}`)
			return
		}
		cost := 6.
		if strings.Contains(r.URL.Query().Get("window"), costFixtureNow.Add(-7*24*time.Hour).Add(-time.Hour).Format(time.RFC3339)) {
			cost = 3.
		}
		labels := map[string]string{"kubeorch_io_workspace_id": app.WorkspaceID.Hex(), "kubeorch_io_application_id": app.ID.Hex(), "kubeorch_io_environment_id": app.EnvironmentID.Hex(), "kubeorch_io_component": managedmanifest.ComponentLabel("api/node"), "kubeorch_io_release": "r-123"}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"record": map[string]any{"totalCost": cost, "properties": map[string]any{"labels": labels}}}}}))
	})
	s.costs = &boundFixtureCost{adapter: a, credentials: credentials}
	result, err := s.Costs(context.Background(), app.WorkspaceID, app.ID, primitive.NewObjectID(), OpenCostQuery{Start: costFixtureNow.Add(-time.Hour), End: costFixtureNow, IncludeSevenDay: true})
	require.NoError(t, err)
	assert.Equal(t, 6., result.Costs.Summary.TotalCost)
	require.NotNil(t, result.Costs.SevenDay)
	assert.Equal(t, 3., *result.Costs.SevenDay.PreviousCost)
	for _, component := range result.Components {
		if component.NodeID == "api/node" {
			require.NotNil(t, component.Cost)
			assert.Equal(t, 6., *component.Cost)
			assert.Equal(t, managedmanifest.ComponentLabel("api/node"), component.ComponentLabel)
		}
	}
}

type boundFixtureCost struct {
	adapter     *OpenCostAdapter
	credentials map[string]string
}

func (f *boundFixtureCost) Query(ctx context.Context, _, _ primitive.ObjectID, query OpenCostQuery) (models.OpenCostCostResponse, error) {
	return f.adapter.Query(ctx, f.credentials, query)
}

// Real server validation is opt-in and can only use the caller's explicit disposable context.
func TestApplicationManifestsKubernetesServerDryRun(t *testing.T) {
	kubeconfig, contextName := os.Getenv("KUBEORCH_MANIFEST_KUBECONFIG"), os.Getenv("KUBEORCH_MANIFEST_CONTEXT")
	if kubeconfig == "" || contextName == "" {
		t.Skip("requires an explicit disposable Kubernetes kubeconfig and context")
	}
	namespace := "kubeorch-manifest-" + primitive.NewObjectID().Hex()
	base := []string{"--kubeconfig", kubeconfig, "--context", contextName, "--request-timeout=20s"}
	run := func(args ...string) ([]byte, error) {
		return exec.Command("kubectl", append(append([]string{}, base...), args...)...).CombinedOutput()
	}
	output, err := run("create", "namespace", namespace)
	require.NoError(t, err, string(output))
	t.Cleanup(func() {
		output, err := run("delete", "namespace", namespace, "--wait=false")
		assert.NoError(t, err, string(output))
	})
	s, app := deliveryFixture(namespace)
	statefulSet := rawDeployment()
	statefulSet["kind"] = "StatefulSet"
	statefulSet["metadata"].(map[string]any)["name"] = "ledger"
	statefulSet["metadata"].(map[string]any)["namespace"] = namespace
	statefulSet["spec"].(map[string]any)["serviceName"] = "ledger"
	app.DesiredState["nodes"] = append(app.DesiredState["nodes"].([]any), map[string]any{"id": "ledger", "type": "statefulset", "data": map[string]any{"manifest": statefulSet}})
	result, err := s.Manifests(context.Background(), app.WorkspaceID, app.ID)
	require.NoError(t, err)
	filename := filepath.Join(t.TempDir(), "managed.yaml")
	require.NoError(t, os.WriteFile(filename, []byte(result.YAML), 0600))
	output, err = run("apply", "--dry-run=server", "--namespace", namespace, "-f", filename, "-o", "json")
	require.NoError(t, err, string(output))
	var list struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(output, &list))
	require.Len(t, list.Items, 4)
	for _, object := range list.Items {
		assert.Equal(t, app.ID.Hex(), object["metadata"].(map[string]any)["labels"].(map[string]any)["kubeorch.io/application-id"])
	}
}
