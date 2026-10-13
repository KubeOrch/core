package config

import (
	"net/url"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"
)

// BuildDriverPrerequisites checks trusted operator configuration and installed
// executable paths without starting Git/Docker or reading user CLI credentials.
// The route's startup daemon/index preflight remains a separate required fence.
func BuildDriverPrerequisites() bool {
	approvedSource := false
	for _, entry := range strings.Split(viper.GetString("BUILD_SOURCE_ALLOWED_ORIGINS"), ",") {
		raw := strings.TrimSpace(entry)
		u, err := url.Parse(raw)
		if err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Path == "" && u.RawPath == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.Opaque == "" && !strings.ContainsAny(raw, "\\%\r\n\t") && raw == "https://"+u.Host {
			approvedSource = true
		}
	}
	if !approvedSource {
		return false
	}
	if !localBuildDriverHost(viper.GetString("BUILD_DOCKER_HOST")) {
		return false
	}
	for key, fallback := range map[string]string{"BUILD_GIT_BINARY": "git", "BUILD_DOCKER_BINARY": "docker"} {
		binary := viper.GetString(key)
		if binary == "" {
			binary = fallback
		}
		if strings.ContainsAny(binary, "/\\") && !filepath.IsAbs(binary) {
			return false
		}
		if _, err := exec.LookPath(binary); err != nil {
			return false
		}
	}
	return true
}

func CommunityBuildDriverConfigured() bool {
	return RequireCommunityExecution() == nil && viper.GetBool("BUILD_ENABLED") && BuildDriverPrerequisites()
}

func localBuildDriverHost(raw string) bool {
	if raw == "" {
		// With an empty isolated Docker client config and no inherited DOCKER_HOST,
		// Docker selects its platform's local default socket/pipe.
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Opaque != "" || strings.ContainsAny(raw, "\\%\r\n\t") {
		return false
	}
	switch u.Scheme {
	case "unix":
		return strings.HasPrefix(raw, "unix:///") && u.Path != "/" && path.Clean(u.Path) == u.Path
	case "npipe":
		return strings.HasPrefix(raw, "npipe:////./pipe/") && len(strings.TrimPrefix(raw, "npipe:////./pipe/")) > 0 && !strings.Contains(strings.TrimPrefix(raw, "npipe:////./pipe/"), "/")
	default:
		return false
	}
}
