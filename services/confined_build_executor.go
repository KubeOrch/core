package services

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	dockerparser "github.com/moby/buildkit/frontend/dockerfile/parser"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/utils/config"
	"github.com/spf13/viper"
)

const maxBuildSourceBytes int64 = 64 << 20
const maxBuildGitBytes int64 = 128 << 20
const maxBuildFiles = 10000

var errConfinedBuild = errors.New("confined build stage failed")
var buildDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func safeBuildPath(value string, root bool) bool {
	if value == "." {
		return root
	}
	if value == "" || len(value) > 512 || strings.ContainsAny(value, "\\:\x00\r\n\t") || strings.HasPrefix(value, "/") || path.Clean(value) != value {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == ".." || part == "." || part == "" || strings.HasPrefix(part, "-") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
		upper := strings.ToUpper(strings.SplitN(part, ".", 2)[0])
		if upper == "CON" || upper == "PRN" || upper == "AUX" || upper == "NUL" || regexp.MustCompile(`^(COM|LPT)[1-9]$`).MatchString(upper) {
			return false
		}
	}
	return true
}
func validateBuildSource(value string) error {
	if len(value) > 2048 || strings.ContainsAny(value, "\\\x00\r\n\t") || strings.Contains(value, "%") {
		return ErrInvalidBuildRequest
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || !strings.HasSuffix(u.Path, ".git") || !safeBuildPath(strings.TrimPrefix(u.Path, "/"), false) {
		return ErrInvalidBuildRequest
	}
	origin := u.Scheme + "://" + u.Host
	for _, allowed := range strings.Split(viper.GetString("BUILD_SOURCE_ALLOWED_ORIGINS"), ",") {
		if origin == strings.TrimSpace(allowed) {
			return nil
		}
	}
	return ErrBuildUnavailable
}

type ConfinedBuildExecutor struct {
	GitBinary      string
	DockerBinary   string
	VerifyManifest func(context.Context, RegistryBuildCredential, string, string) (string, error)
}

func NewConfinedBuildExecutor() *ConfinedBuildExecutor {
	gitBinary, dockerBinary := viper.GetString("BUILD_GIT_BINARY"), viper.GetString("BUILD_DOCKER_BINARY")
	if gitBinary == "" {
		gitBinary = "git"
	}
	if dockerBinary == "" {
		dockerBinary = "docker"
	}
	return &ConfinedBuildExecutor{GitBinary: gitBinary, DockerBinary: dockerBinary}
}

// The stock Core image deliberately has no Docker socket/CLI. Execution must
// be explicitly enabled on a Community host with an operator-provided driver.
func (e *ConfinedBuildExecutor) DriverAvailable(ctx context.Context) bool {
	if viper.GetString("BUILD_SOURCE_ALLOWED_ORIGINS") == "" {
		return false
	}
	host := viper.GetString("BUILD_DOCKER_HOST")
	if host != "" && !strings.HasPrefix(host, "unix://") && !strings.HasPrefix(host, "npipe://") {
		return false
	}
	home, err := os.MkdirTemp("", "kubeorch-driver-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(home)
	return runBuildCommand(ctx, e.GitBinary, []string{"--version"}, buildGitEnv(home), home, nil) == nil && runBuildCommand(ctx, e.DockerBinary, []string{"version", "--format={{.Server.Version}}"}, buildDockerEnv(home, home), home, nil) == nil
}

// Retain only trusted operating-system executable lookup state. User Git/Docker
// configuration, credentials, proxy variables and process-wide source secrets
// never reach child processes.
func buildSystemEnv() []string {
	env := []string{}
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "COMSPEC", "PATHEXT", "ProgramFiles", "ProgramData"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}
func buildGitEnv(home string) []string {
	env := append(buildSystemEnv(), "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(home, "empty-gitconfig"), "GIT_TERMINAL_PROMPT=0", "GIT_PROTOCOL_FROM_USER=0", "GIT_ALLOW_PROTOCOL=https")
	return env
}
func buildDockerEnv(home, configDir string) []string {
	env := append(buildSystemEnv(), "HOME="+home, "USERPROFILE="+home, "DOCKER_CONFIG="+configDir, "DOCKER_BUILDKIT=1")
	host := viper.GetString("BUILD_DOCKER_HOST")
	if host != "" {
		env = append(env, "DOCKER_HOST="+host)
	}
	return env
}

type discardBounded struct {
	mu     sync.Mutex
	n      int64
	limit  int64
	cancel context.CancelFunc
}

func (w *discardBounded) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.n += int64(len(p))
	if w.n > w.limit {
		w.cancel()
		return 0, errConfinedBuild
	}
	return len(p), nil
}
func runBuildCommand(ctx context.Context, binary string, args, env []string, dir string, output io.Writer) error {
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(work, binary, args...)
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = env
	cmd.Dir = dir
	bounded := &discardBounded{limit: 8 << 20, cancel: cancel}
	cmd.Stdout = bounded
	cmd.Stderr = bounded
	if output != nil {
		cmd.Stdout = output
	}
	if cmd.Run() != nil || work.Err() != nil {
		return errConfinedBuild
	}
	return nil
}
func limitedBuildOutput(ctx context.Context, binary string, args, env []string, dir string, max int64) ([]byte, error) {
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &boundedBuildBuffer{max: max, cancel: cancel}
	err := runBuildCommand(work, binary, args, env, dir, out)
	return out.data, err
}

type boundedBuildBuffer struct {
	data   []byte
	max    int64
	cancel context.CancelFunc
}

func (b *boundedBuildBuffer) Write(p []byte) (int, error) {
	if int64(len(b.data)+len(p)) > b.max {
		b.cancel()
		return 0, errConfinedBuild
	}
	b.data = append(b.data, p...)
	return len(p), nil
}
func buildGitArgs(ca string) []string {
	args := []string{"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "http.followRedirects=false", "-c", "http.proxy=", "-c", "credential.helper=", "-c", "core.hooksPath=none", "-c", "init.templateDir=", "-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true", "-c", "http.sslVerify=true"}
	if ca != "" {
		args = append(args, "-c", "http.sslCAInfo="+ca, "-c", "http.schannelUseSSLCAInfo=true")
		if runtime.GOOS == "windows" {
			args = append(args, "-c", "http.sslBackend=openssl")
		}
	}
	return args
}
func ownedBuildPath(root, relative string) (string, error) {
	if !safeBuildPath(relative, true) {
		return "", errConfinedBuild
	}
	target := filepath.Join(root, filepath.FromSlash(relative))
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errConfinedBuild
	}
	return target, nil
}
func extractBuildArchive(reader io.Reader, snapshot, expectedCommit string) error {
	return extractBuildArchiveBudget(reader, snapshot, expectedCommit, maxBuildSourceBytes+(16<<20))
}
func extractBuildArchiveBudget(reader io.Reader, snapshot, expectedCommit string, maxArchiveBytes int64) error {
	bounded := &io.LimitedReader{R: reader, N: maxArchiveBytes}
	tr := tar.NewReader(bounded)
	var bytes int64
	files := 0
	seen := map[string]bool{}
	globalSeen := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			if bounded.N <= 0 {
				return errConfinedBuild
			}
			return nil
		}
		if err != nil {
			return errConfinedBuild
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			if globalSeen || files != 0 || h.Name != "pax_global_header" || len(h.PAXRecords) != 1 || h.PAXRecords["comment"] != expectedCommit || !buildCommit.MatchString(expectedCommit) {
				return errConfinedBuild
			}
			globalSeen = true
			continue
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !safeBuildPath(name, false) || strings.EqualFold(strings.Split(name, "/")[0], ".git") || h.Linkname != "" {
			return errConfinedBuild
		}
		if runtime.GOOS == "windows" {
			name = strings.ToLower(name)
		}
		if seen[name] {
			return errConfinedBuild
		}
		seen[name] = true
		files++
		if files > maxBuildFiles || h.Size < 0 {
			return errConfinedBuild
		}
		bytes += h.Size
		if bytes > maxBuildSourceBytes {
			return errConfinedBuild
		}
		target, err := ownedBuildPath(snapshot, strings.TrimSuffix(h.Name, "/"))
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if h.Size != 0 || os.MkdirAll(target, 0700) != nil {
				return errConfinedBuild
			}
		case tar.TypeReg, tar.TypeRegA:
			if os.MkdirAll(filepath.Dir(target), 0700) != nil {
				return errConfinedBuild
			}
			mode := os.FileMode(0644)
			if h.Mode&0111 != 0 {
				mode = 0755
			}
			f, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if e != nil {
				return errConfinedBuild
			}
			n, e := io.CopyN(f, tr, h.Size)
			closeErr := f.Close()
			if e != nil || closeErr != nil || n != h.Size {
				return errConfinedBuild
			}
		default:
			return errConfinedBuild
		}
	}
}
func snapshotFile(root, relative string, directory bool) (string, error) {
	target, err := ownedBuildPath(root, relative)
	if err != nil {
		return "", err
	}
	rel, _ := filepath.Rel(root, target)
	current := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, e := os.Lstat(current)
		if e != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() && !info.IsDir() {
			return "", errConfinedBuild
		}
	}
	info, err := os.Stat(target)
	if err != nil || info.IsDir() != directory {
		return "", errConfinedBuild
	}
	return target, nil
}
func validateBuildDockerfile(filename string) error {
	f, err := os.Open(filename)
	if err != nil {
		return errConfinedBuild
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(raw) > 65536 {
		return errConfinedBuild
	}
	if _, _, _, ok := dockerparser.DetectSyntax(raw); ok {
		return errConfinedBuild
	}
	directives, err := new(dockerparser.DirectiveParser).ParseAll(raw)
	if err != nil || len(directives) > 0 {
		return errConfinedBuild
	}
	parsed, err := dockerparser.Parse(bytes.NewReader(raw))
	if err != nil || len(parsed.AST.Children) == 0 || len(parsed.AST.Children) > 200 {
		return errConfinedBuild
	}
	stages := map[string]bool{}
	stageCount := 0
	for _, node := range parsed.AST.Children {
		if len(node.Heredocs) > 0 {
			return errConfinedBuild
		}
		instruction := strings.ToLower(node.Value)
		values := []string{}
		for next := node.Next; next != nil; next = next.Next {
			values = append(values, next.Value)
		}
		switch instruction {
		case "from":
			if len(node.Flags) > 0 || (len(values) != 1 && len(values) != 3) {
				return errConfinedBuild
			}
			base := values[0]
			allowed := base == "scratch"
			if !allowed && strings.Contains(base, "@sha256:") {
				host, rest, found := strings.Cut(base, "/")
				_, digest, pinned := strings.Cut(rest, "@")
				if found && pinned && buildDigest.MatchString(digest) {
					for _, origin := range strings.Split(viper.GetString("BUILD_BASE_IMAGE_ALLOWED_ORIGINS"), ",") {
						if host == strings.TrimSpace(origin) {
							allowed = true
						}
					}
				}
			}
			if !allowed {
				return errConfinedBuild
			}
			if len(values) == 3 {
				if !strings.EqualFold(values[1], "as") || !buildRepository.MatchString(values[2]) || strings.Contains(values[2], "/") || stages[values[2]] {
					return errConfinedBuild
				}
				stages[values[2]] = true
			}
			stages[strconv.Itoa(stageCount)] = true
			stageCount++
		case "copy":
			if stageCount == 0 || len(values) < 2 {
				return errConfinedBuild
			}
			fromStage := false
			for _, flag := range node.Flags {
				if flag == "--chmod=0755" || flag == "--chmod=755" || flag == "--chmod=0644" || flag == "--chmod=644" {
					continue
				}
				if !strings.HasPrefix(flag, "--from=") || !stages[strings.TrimPrefix(flag, "--from=")] || fromStage {
					return errConfinedBuild
				}
				fromStage = true
			}
			if !fromStage {
				for _, source := range values[:len(values)-1] {
					if source != "." && !safeBuildPath(source, false) {
						return errConfinedBuild
					}
				}
			}
		case "run", "cmd", "entrypoint", "env", "label", "workdir", "user", "expose", "volume", "stopsignal", "healthcheck", "shell":
			if stageCount == 0 || len(node.Flags) > 0 {
				return errConfinedBuild
			}
		default:
			return errConfinedBuild
		}
	}
	return nil
}
func checkBuildDisk(root string, max int64) error {
	var total int64
	files := 0
	return filepath.WalkDir(root, func(_ string, e os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if e.Type()&os.ModeSymlink != 0 {
			return errConfinedBuild
		}
		if !e.IsDir() {
			info, err := e.Info()
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
			total += info.Size()
			files++
			if total > max || files > maxBuildFiles {
				return errConfinedBuild
			}
		}
		return nil
	})
}
func (e *ConfinedBuildExecutor) Execute(ctx context.Context, j *models.WorkspaceBuildJob, cred RegistryBuildCredential, stage func(string) error) (string, string, error) {
	if config.RequireCommunityExecution() != nil {
		return "", "", ErrBuildUnavailable
	}
	if validateBuildSource(j.SourceURL) != nil || !buildCommit.MatchString(j.SourceCommit) || !buildRepository.MatchString(j.ImageRepository) || cred.RegistryID != j.RegistryID || cred.Revision != j.RegistryRevision {
		return "", "", errConfinedBuild
	}
	origin, err := url.Parse(cred.Origin)
	if err != nil || origin.User != nil || origin.Host == "" || origin.RawQuery != "" || origin.Fragment != "" || origin.Path != "" && origin.Path != "/" {
		return "", "", errConfinedBuild
	}
	root, err := os.MkdirTemp("", "kubeorch-build-"+j.ID.Hex()+"-")
	if err != nil {
		return "", "", errConfinedBuild
	}
	defer os.RemoveAll(root)
	home := filepath.Join(root, "home")
	bare := filepath.Join(root, "source.git")
	snapshot := filepath.Join(root, "snapshot")
	buildConfig := filepath.Join(root, "build-config")
	pushConfig := filepath.Join(root, "push-config")
	for _, dir := range []string{home, snapshot, buildConfig, pushConfig} {
		if os.Mkdir(dir, 0700) != nil {
			return "", "", errConfinedBuild
		}
	}
	if os.WriteFile(filepath.Join(home, "empty-gitconfig"), nil, 0600) != nil {
		return "", "", errConfinedBuild
	}
	gitEnv := buildGitEnv(home)
	dockerEnv := buildDockerEnv(home, buildConfig)
	gitArgs := buildGitArgs(viper.GetString("BUILD_SOURCE_CA_FILE"))
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-work.Done():
				return
			case <-ticker.C:
				if checkBuildDisk(bare, maxBuildGitBytes) != nil || checkBuildDisk(root, maxBuildGitBytes+maxBuildSourceBytes) != nil {
					cancel()
					return
				}
			}
		}
	}()
	initArgs := append(append([]string{}, gitArgs...), "init", "--bare")
	if len(j.SourceCommit) == 64 {
		initArgs = append(initArgs, "--object-format=sha256")
	}
	initArgs = append(initArgs, bare)
	if stage("clone") != nil || runBuildCommand(work, e.GitBinary, initArgs, gitEnv, root, nil) != nil {
		return "", "", fmt.Errorf("%w: clone_init", errConfinedBuild)
	}
	args := append(append([]string{}, gitArgs...), "-C", bare, "fetch", "--depth=1", "--no-tags", "--no-recurse-submodules", "--", j.SourceURL, j.SourceCommit)
	if runBuildCommand(work, e.GitBinary, args, gitEnv, root, nil) != nil || checkBuildDisk(bare, maxBuildGitBytes) != nil {
		return "", "", fmt.Errorf("%w: clone_fetch", errConfinedBuild)
	}
	commit, err := limitedBuildOutput(work, e.GitBinary, append(append([]string{}, gitArgs...), "-C", bare, "rev-parse", "FETCH_HEAD^{commit}"), gitEnv, root, 256)
	if err != nil || strings.TrimSpace(string(commit)) != j.SourceCommit {
		return "", "", fmt.Errorf("%w: clone_commit", errConfinedBuild)
	}
	tree, err := limitedBuildOutput(work, e.GitBinary, append(append([]string{}, gitArgs...), "-C", bare, "ls-tree", "-r", j.SourceCommit), gitEnv, root, 4<<20)
	if err != nil {
		return "", "", errConfinedBuild
	}
	for _, line := range strings.Split(string(tree), "\n") {
		if strings.HasPrefix(line, "160000 ") {
			return "", "", errConfinedBuild
		}
	}
	archiveCtx, archiveCancel := context.WithCancel(work)
	defer archiveCancel()
	cmd := exec.CommandContext(archiveCtx, e.GitBinary, append(append([]string{}, gitArgs...), "-C", bare, "archive", "--format=tar", j.SourceCommit)...)
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = gitEnv
	cmd.Dir = root
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", "", errConfinedBuild
	}
	cmd.Stderr = &discardBounded{limit: 64 << 10, cancel: archiveCancel}
	if cmd.Start() != nil {
		archiveCancel()
		return "", "", errConfinedBuild
	}
	err = extractBuildArchive(pipe, snapshot, j.SourceCommit)
	if err != nil {
		archiveCancel()
	}
	waitErr := cmd.Wait()
	archiveCancel()
	if err != nil || waitErr != nil {
		return "", "", fmt.Errorf("%w: clone_archive", errConfinedBuild)
	}
	buildContext, err := snapshotFile(snapshot, j.ContextPath, true)
	if err != nil {
		return "", "", err
	}
	dockerfile, err := snapshotFile(snapshot, j.DockerfilePath, false)
	if err != nil || validateBuildDockerfile(dockerfile) != nil {
		return "", "", fmt.Errorf("%w: clone_dockerfile", errConfinedBuild)
	}
	if stage("build") != nil {
		return "", "", errConfinedBuild
	}
	tag := "build-" + j.ID.Hex()
	image := origin.Host + "/" + j.ImageRepository + ":" + tag
	defer func() {
		cleanup, c := context.WithTimeout(context.Background(), 15*time.Second)
		defer c()
		_ = runBuildCommand(cleanup, e.DockerBinary, []string{"image", "rm", "--", image}, dockerEnv, root, nil)
	}()
	if runBuildCommand(work, e.DockerBinary, []string{"build", "--network=none", "--no-cache", "--pull=false", "--progress=plain", "--tag", image, "--file", dockerfile, "--", buildContext}, dockerEnv, root, nil) != nil {
		return "", "", errConfinedBuild
	}
	size, err := limitedBuildOutput(work, e.DockerBinary, []string{"image", "inspect", "--format={{.Size}}", "--", image}, dockerEnv, root, 128)
	if err != nil {
		return "", "", errConfinedBuild
	}
	var imageBytes int64
	if json.Unmarshal([]byte(strings.TrimSpace(string(size))), &imageBytes) != nil || imageBytes < 0 || imageBytes > 256<<20 {
		return "", "", errConfinedBuild
	}
	if stage("push") != nil || e.VerifyManifest == nil {
		return "", "", errConfinedBuild
	}
	auth := base64.StdEncoding.EncodeToString([]byte(cred.Username + ":" + cred.Password))
	configJSON, _ := json.Marshal(map[string]any{"auths": map[string]any{origin.Host: map[string]string{"auth": auth}}})
	if os.WriteFile(filepath.Join(pushConfig, "config.json"), configJSON, 0600) != nil {
		return "", "", errConfinedBuild
	}
	if runBuildCommand(work, e.DockerBinary, []string{"push", "--", image}, buildDockerEnv(home, pushConfig), root, nil) != nil {
		return "", "", fmt.Errorf("%w: registry_push", errConfinedBuild)
	}
	digest, err := e.VerifyManifest(work, cred, j.ImageRepository, tag)
	if err != nil || !buildDigest.MatchString(digest) {
		return "", "", fmt.Errorf("%w: registry_verify", errConfinedBuild)
	}
	return origin.Host + "/" + j.ImageRepository + "@" + digest, digest, nil
}
