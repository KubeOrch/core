package services

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestManifestVerificationRequiresUsableOCIAndDockerDescriptors(t *testing.T) {
	ociImage := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","size":2},"layers":[]}`
	ociIndex := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","size":123,"platform":{"architecture":"amd64","os":"linux"}}]}`
	dockerImage := `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.v2+json","config":{"mediaType":"application/vnd.docker.container.image.v1+json","digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","size":2},"layers":[{"mediaType":"application/vnd.docker.image.rootfs.diff.tar.gzip","digest":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","size":42}]}`
	cases := []struct {
		name, body, contentType string
		valid                   bool
	}{
		{"OCI scratch image", ociImage, "application/vnd.oci.image.manifest.v1+json", true},
		{"OCI multi-platform image index", ociIndex, "application/vnd.oci.image.index.v1+json", true},
		{"Docker schema2 image with layer", dockerImage, "application/vnd.docker.distribution.manifest.v2+json", true},
		{"empty OCI image", `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`, "application/vnd.oci.image.manifest.v1+json", false},
		{"empty OCI index", `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`, "application/vnd.oci.image.index.v1+json", false},
		{"null descriptor", strings.Replace(ociImage, `{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","size":2}`, `null`, 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"untyped descriptor", strings.Replace(ociImage, `"mediaType":"application/vnd.oci.image.config.v1+json",`, "", 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"config with layer media type", strings.Replace(ociImage, "application/vnd.oci.image.config.v1+json", "application/vnd.oci.image.layer.v1.tar", 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"invalid descriptor digest", strings.Replace(ociImage, "sha256:"+strings.Repeat("a", 64), "unverified:tag", 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"negative descriptor size", strings.Replace(ociImage, `"size":2`, `"size":-2`, 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"fractional descriptor size", strings.Replace(ociImage, `"size":2`, `"size":2.5`, 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"string descriptor size", strings.Replace(ociImage, `"size":2`, `"size":"2"`, 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"overflow descriptor size", strings.Replace(ociImage, `"size":2`, `"size":9223372036854775808`, 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"null layers", strings.Replace(ociImage, `"layers":[]`, `"layers":null`, 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"malformed layer", strings.Replace(ociImage, `"layers":[]`, `"layers":[{}]`, 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"index with invalid child digest", strings.Replace(ociIndex, "sha256:"+strings.Repeat("b", 64), "latest", 1), "application/vnd.oci.image.index.v1+json", false},
		{"index with null manifests", strings.Replace(ociIndex, `[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","size":123,"platform":{"architecture":"amd64","os":"linux"}}]`, `null`, 1), "application/vnd.oci.image.index.v1+json", false},
		{"mismatched response type", ociImage, "application/vnd.oci.image.index.v1+json", false},
		{"missing response type", ociImage, "", false},
		{"duplicate root identity", strings.Replace(ociImage, `"schemaVersion":2`, `"schemaVersion":2,"schemaVersion":2`, 1), "application/vnd.oci.image.manifest.v1+json", false},
		{"duplicate descriptor size", strings.Replace(ociImage, `"size":2`, `"size":2,"size":2`, 1), "application/vnd.oci.image.manifest.v1+json", false},
	}
	for _, fixture := range cases {
		t.Run(fixture.name, func(t *testing.T) {
			// Every malformed document has a correct hash/header. Shape validation
			// must independently reject it, rather than relying on digest mismatch.
			hash := sha256.Sum256([]byte(fixture.body))
			digest := "sha256:" + hex.EncodeToString(hash[:])
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Docker-Content-Digest", digest)
				if fixture.contentType != "" {
					w.Header().Set("Content-Type", fixture.contentType)
				}
				_, _ = w.Write([]byte(fixture.body))
			}))
			defer server.Close()
			t.Setenv("REGISTRY_ALLOWED_ORIGINS", server.URL)
			credential := RegistryBuildCredential{RegistryID: primitive.NewObjectID(), Revision: 1, Provider: models.RegistryTypeCustom, Origin: server.URL, Username: "fixture-user", Password: "fixture-password"}
			actual, err := VerifyBuildManifest(t.Context(), credential, "fixture/image", "build-fixture")
			if fixture.valid {
				require.NoError(t, err)
				require.Equal(t, digest, actual)
			} else {
				require.ErrorIs(t, err, ErrRegistryAuthentication)
				require.NotContains(t, err.Error(), "fixture-password")
			}
		})
	}
}
