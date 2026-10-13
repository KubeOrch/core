package services

import (
	"context"
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// This opt-in proof uses a disposable operator-created HTTPS Git server and
// authenticated registry. It executes the actual native Docker driver; no fake
// command runner or caller-provided digest participates.
func TestLiveConfinedBuildExecutorClonesBuildsPushesAndReadsRegistryDigest(t *testing.T) {
	fixture := os.Getenv("BUILD_LIVE_FIXTURE_DIR")
	if fixture == "" {
		t.Skip("set BUILD_LIVE_FIXTURE_DIR to disposable controlled Git/registry fixtures")
	}
	t.Setenv("REGISTRY_ALLOWED_ORIGINS", "http://localhost:31250")
	sourceBytes, err := os.ReadFile(filepath.Join(fixture, "source.json"))
	require.NoError(t, err)
	var source struct {
		URL    string `json:"url"`
		Commit string `json:"commit"`
	}
	require.NoError(t, json.Unmarshal(sourceBytes, &source))
	credentialBytes, err := os.ReadFile(filepath.Join(fixture, "local-access.json"))
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(credentialBytes, &fields))
	var username, password string
	require.NoError(t, json.Unmarshal(fields["registry_username"], &username))
	require.NoError(t, json.Unmarshal(fields["registry_password"], &password))
	overrides := map[string]any{"BUILD_SOURCE_ALLOWED_ORIGINS": "https://localhost:31251", "BUILD_SOURCE_CA_FILE": filepath.Join(fixture, "ca.pem"), "BUILD_DOCKER_HOST": os.Getenv("BUILD_LIVE_DOCKER_HOST"), "REGISTRY_ALLOWED_ORIGINS": "http://localhost:31250"}
	for key, value := range overrides {
		old := viper.Get(key)
		viper.Set(key, value)
		t.Cleanup(func() { viper.Set(key, old) })
	}
	driver := NewConfinedBuildExecutor()
	driver.VerifyManifest = VerifyBuildManifest
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	require.True(t, driver.DriverAvailable(ctx))
	registryID := primitive.NewObjectID()
	job := &models.WorkspaceBuildJob{ID: primitive.NewObjectID(), SourceURL: source.URL, SourceCommit: source.Commit, ContextPath: ".", DockerfilePath: "Dockerfile", RegistryID: registryID, RegistryRevision: 1, ImageRepository: "proof/confined"}
	stages := []string{}
	image, digest, err := driver.Execute(ctx, job, RegistryBuildCredential{RegistryID: registryID, Revision: 1, Provider: models.RegistryTypeCustom, Origin: "http://localhost:31250", Username: username, Password: password}, func(stage string) error { stages = append(stages, stage); return nil })
	t.Logf("Structured stages reached: %v", stages)
	require.NoError(t, err)
	require.Regexp(t, `^sha256:[0-9a-f]{64}$`, digest)
	require.Equal(t, "localhost:31250/proof/confined@"+digest, image)
	require.Equal(t, []string{"clone", "build", "push"}, stages)
}
