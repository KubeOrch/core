package applicationimage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Opt-in acceptance exercises the actual production image and persisted graph,
// rather than a source checkout whose template files accidentally mask packaging gaps.
func TestProductionImageExportsPersistedTemplatedApplication(t *testing.T) {
	image, containerMongo, hostMongo := os.Getenv("CORE_IMAGE_TEST_IMAGE"), os.Getenv("CORE_IMAGE_TEST_MONGO_URI"), os.Getenv("AGENT_TEST_MONGO_URI")
	if image == "" || containerMongo == "" || hostMongo == "" {
		t.Skip("set explicit local image, container Mongo URI and disposable AGENT_TEST_MONGO_URI")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	id := primitive.NewObjectID().Hex()
	name, dbName := "kubeorch-image-export-"+id, "kubeorch_image_export_"+id
	mongoURL, err := url.Parse(containerMongo)
	require.NoError(t, err)
	require.Equal(t, "mongodb", mongoURL.Scheme)
	mongoURL.Path = "/" + dbName
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		require.NoError(t, err, "Docker acceptance operation failed")
		return strings.TrimSpace(string(out))
	}
	docker("run", "--detach", "--rm", "--name", name, "-p", "127.0.0.1::3000", "--env", "KUBEORCH_MONGO_URI="+mongoURL.String(), "--env", "KUBEORCH_GIN_MODE=release", "--env", "KUBEORCH_JWT_SECRET="+id+primitive.NewObjectID().Hex(), "--env", "KUBEORCH_ENCRYPTION_KEY="+base64.StdEncoding.EncodeToString([]byte(id + id)[:32]), image)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		_ = exec.CommandContext(cleanup, "docker", "stop", name).Run()
		client, err := mongo.Connect(cleanup, options.Client().ApplyURI(hostMongo))
		if err == nil {
			defer func() { _ = client.Disconnect(cleanup) }()
			if err := client.Database(dbName).Drop(cleanup); err != nil {
				t.Errorf("isolated acceptance database cleanup failed: %v", err)
			}
		}
	})
	base := "http://" + docker("port", name, "3000/tcp")
	client := &http.Client{Timeout: 5 * time.Second}
	require.Eventually(t, func() bool {
		r, err := client.Get(base + "/v1")
		if err != nil {
			return false
		}
		_ = r.Body.Close()
		return r.StatusCode == http.StatusOK
	}, 45*time.Second, 250*time.Millisecond)
	token := ""
	request := func(method, path string, input, output any, status int) http.Header {
		t.Helper()
		var body []byte
		if input != nil {
			var err error
			body, err = json.Marshal(input)
			require.NoError(t, err)
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "image-"+primitive.NewObjectID().Hex())
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		r, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = r.Body.Close() }()
		require.Equal(t, status, r.StatusCode, "image API operation %s %s", method, path)
		if output != nil {
			require.NoError(t, json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(output))
		}
		return r.Header
	}
	var auth struct {
		Token string `json:"token"`
	}
	request(http.MethodPost, "/v1/api/auth/register", map[string]string{"email": id + "@example.test", "password": "disposable-" + id, "name": "Image export acceptance"}, &auth, http.StatusCreated)
	require.NotEmpty(t, auth.Token)
	token = auth.Token
	var workspace models.WorkspaceResponse
	request(http.MethodPost, "/v1/api/workspaces", map[string]string{"name": "Image acceptance"}, &workspace, http.StatusCreated)
	var environment models.EnvironmentResponse
	request(http.MethodPost, "/v1/api/workspaces/"+workspace.ID+"/environments", map[string]string{"name": "Acceptance"}, &environment, http.StatusCreated)
	var application models.ApplicationResponse
	request(http.MethodPost, "/v1/api/workspaces/"+workspace.ID+"/applications", map[string]any{
		"environmentId": environment.ID, "name": "API", "desiredState": map[string]any{"nodes": []any{
			map[string]any{"id": "api/node", "type": "deployment", "data": map[string]any{"templateValues": map[string]any{"Name": "api", "Namespace": "acceptance", "Image": "nginx:stable", "Port": 8080}}},
		}},
	}, &application, http.StatusCreated)
	var exported models.ApplicationManifestResponse
	headers := request(http.MethodGet, "/v1/api/workspaces/"+workspace.ID+"/applications/"+application.ID+"/manifests", nil, &exported, http.StatusOK)
	require.Equal(t, "no-store", headers.Get("Cache-Control"))
	require.Len(t, exported.Manifests, 1)
	require.Contains(t, exported.YAML, "kind: Deployment")
	metadata := exported.Manifests[0]["spec"].(map[string]any)["template"].(map[string]any)["metadata"].(map[string]any)
	labels := metadata["labels"].(map[string]any)
	require.Equal(t, workspace.ID, labels["kubeorch.io/workspace-id"])
	require.Equal(t, application.ID, labels["kubeorch.io/application-id"])
	require.Equal(t, environment.ID, labels["kubeorch.io/environment-id"])
	require.Equal(t, exported.Components[0].ComponentLabel, labels["kubeorch.io/component"])
	t.Log("Production image exported the Mongo-persisted template graph with canonical Pod labels and no-store")
}
