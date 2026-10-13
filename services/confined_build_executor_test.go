package services

import (
	"archive/tar"
	"bytes"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfinedBuildPathsAndPinnedApprovedSource(t *testing.T) {
	old := viper.Get("BUILD_SOURCE_ALLOWED_ORIGINS")
	viper.Set("BUILD_SOURCE_ALLOWED_ORIGINS", "https://source.example")
	defer viper.Set("BUILD_SOURCE_ALLOWED_ORIGINS", old)
	require.NoError(t, validateBuildSource("https://source.example/org/repo.git"))
	for _, source := range []string{"http://source.example/org/repo.git", "https://user:secret@source.example/org/repo.git", "https://source.example/org/repo.git?token=secret", "https://source.example/org/../repo.git", "https://source.example/org/%2e%2e/repo.git", "https://other.example/org/repo.git", "file:///etc/shadow", "https://source.example/org/repo.git#main"} {
		require.Error(t, validateBuildSource(source), source)
	}
	for _, path := range []string{"..", "../outside", "/absolute", "C:/absolute", "x\\y", "x/../y", "x//y", "x/./y", "x\x00y", "file:stream", "NUL", "com1.txt", "-option"} {
		require.False(t, safeBuildPath(path, false), path)
	}
	require.True(t, safeBuildPath(".", true))
	require.True(t, safeBuildPath("service/Dockerfile", false))
}
func TestConfinedArchiveRejectsTraversalLinksSpecialAndDuplicateFiles(t *testing.T) {
	for _, header := range []tar.Header{{Name: "../outside", Typeflag: tar.TypeReg}, {Name: "/outside", Typeflag: tar.TypeReg}, {Name: "x", Typeflag: tar.TypeSymlink, Linkname: "../../outside"}, {Name: "x", Typeflag: tar.TypeLink, Linkname: "outside"}, {Name: "x", Typeflag: tar.TypeChar}, {Name: ".git/config", Typeflag: tar.TypeReg}, {Name: "x", Typeflag: tar.TypeReg, Size: maxBuildSourceBytes + 1}} {
		t.Run(header.Name+string(header.Typeflag), func(t *testing.T) {
			var archive bytes.Buffer
			writer := tar.NewWriter(&archive)
			require.NoError(t, writer.WriteHeader(&header))
			_ = writer.Close()
			require.Error(t, extractBuildArchive(bytes.NewReader(archive.Bytes()), t.TempDir(), strings.Repeat("a", 40)))
		})
	}
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for i := 0; i < 2; i++ {
		require.NoError(t, writer.WriteHeader(&tar.Header{Name: "payload", Typeflag: tar.TypeReg, Size: 1, Mode: 0644}))
		_, err := writer.Write([]byte("x"))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	require.Error(t, extractBuildArchive(&archive, t.TempDir(), strings.Repeat("a", 40)))
}
func TestConfinedArchiveCreatesOnlyOwnedSnapshotAndChecksDockerfile(t *testing.T) {
	root := t.TempDir()
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for name, text := range map[string]string{"app/Dockerfile": "FROM scratch\nCOPY payload /payload\n", "app/payload": "fixture"} {
		require.NoError(t, writer.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Size: int64(len(text)), Mode: 0644}))
		_, err := writer.Write([]byte(text))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	require.NoError(t, extractBuildArchive(&archive, root, strings.Repeat("a", 40)))
	file, err := snapshotFile(root, "app/Dockerfile", false)
	require.NoError(t, err)
	require.NoError(t, validateBuildDockerfile(file))
	_, err = snapshotFile(root, "../outside", false)
	require.Error(t, err)
	_, err = snapshotFile(root, "app/payload", true)
	require.Error(t, err)
}
func TestDockerfileASTClosesRemoteInputsFrontendsFlagsAndCacheMounts(t *testing.T) {
	for _, source := range []string{"# syntax = evil.example/frontend\nFROM scratch\n", "// syntax=evil.example/frontend\nFROM scratch\n", "#escape=`\nFROM scratch\n", "FROM private-cached-image\n", "FROM scratch\nADD\thttps://internal.example/secret /secret\n", "FROM scratch\nARG TOKEN\n", "FROM scratch\nONBUILD RUN echo bad\n", "FROM scratch\nRUN --mount=type=cache,target=/cache echo bad\n", "FROM scratch\nRUN --mo\\\nunt=type=secret,id=token echo bad\n", "FROM scratch\nRUN --network=host echo bad\n", "FROM scratch\nCOPY --from=private-cached-image /secret /secret\n", "FROM scratch\nCOPY ../outside /outside\n", "FROM scratch\nRUN <<EOF\necho bad\nEOF\n"} {
		t.Run(strings.ReplaceAll(source, "\n", "_"), func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "Dockerfile")
			require.NoError(t, os.WriteFile(file, []byte(source), 0600))
			require.Error(t, validateBuildDockerfile(file))
		})
	}
	file := filepath.Join(t.TempDir(), "Dockerfile")
	require.NoError(t, os.WriteFile(file, []byte("FROM scratch AS first\nCOPY payload /payload\nFROM scratch\nCOPY --from=first /payload /payload\n"), 0600))
	require.NoError(t, validateBuildDockerfile(file))
}
func TestBuildChildEnvironmentsOmitHostSecretsCredentialsAndProxies(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "credential.helper")
	t.Setenv("GIT_CONFIG_VALUE_0", "malicious")
	t.Setenv("DOCKER_AUTH_CONFIG", "secret")
	t.Setenv("HTTP_PROXY", "http://secret.example")
	t.Setenv("GITHUB_TOKEN", "secret")
	combined := strings.Join(append(buildGitEnv("owned"), buildDockerEnv("owned", "build-config")...), "\n")
	for _, marker := range []string{"GIT_CONFIG_COUNT", "malicious", "DOCKER_AUTH_CONFIG", "HTTP_PROXY", "GITHUB_TOKEN"} {
		require.NotContains(t, combined, marker)
	}
}

func TestConfinedArchiveBudgetExhaustionAndMetadataFailClosed(t *testing.T) {
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for _, name := range []string{"one", "two", "three"} {
		require.NoError(t, writer.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0644}))
	}
	require.NoError(t, writer.Close())
	require.Error(t, extractBuildArchiveBudget(bytes.NewReader(archive.Bytes()), t.TempDir(), strings.Repeat("a", 40), 1024))
	var metadata bytes.Buffer
	writer = tar.NewWriter(&metadata)
	require.NoError(t, writer.WriteHeader(&tar.Header{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": strings.Repeat("b", 40)}}))
	require.NoError(t, writer.Close())
	require.Error(t, extractBuildArchive(&metadata, t.TempDir(), strings.Repeat("a", 40)))
}
