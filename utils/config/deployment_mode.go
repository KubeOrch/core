package config

import (
	"errors"
	"os"
	"strings"

	"github.com/spf13/viper"
)

type DeploymentMode string

const (
	DeploymentCommunity DeploymentMode = "community"
	DeploymentHosted    DeploymentMode = "hosted"
)

var ErrHostedSurfaceUnavailable = errors.New("This feature is unavailable in hosted mode until its workspace and execution boundaries are supported.") //nolint:staticcheck // ST1005: shown to users as a full sentence.

func ValidateDeploymentMode(raw string) (DeploymentMode, error) {
	switch DeploymentMode(strings.TrimSpace(raw)) {
	case DeploymentCommunity:
		return DeploymentCommunity, nil
	case DeploymentHosted:
		return DeploymentHosted, nil
	default:
		return "", errors.New("DEPLOYMENT_MODE must be community or hosted")
	}
}

func GetDeploymentMode() (DeploymentMode, error) {
	// Honor this exact override even when a router is embedded without Load.
	if raw, ok := os.LookupEnv("KUBEORCH_DEPLOYMENT_MODE"); ok {
		return ValidateDeploymentMode(raw)
	}
	if !viper.IsSet("DEPLOYMENT_MODE") {
		return DeploymentCommunity, nil
	}
	return ValidateDeploymentMode(viper.GetString("DEPLOYMENT_MODE"))
}

// RequireCommunityExecution also fences internal/background callers. A request
// gate alone must not authorize a future job or service entry point.
func RequireCommunityExecution() error {
	mode, err := GetDeploymentMode()
	if err != nil {
		return err
	}
	if mode != DeploymentCommunity {
		return ErrHostedSurfaceUnavailable
	}
	return nil
}
