package kubernetes

import (
	"context"
	"github.com/KubeOrch/core/models"
	"k8s.io/client-go/rest"
)

// Legacy helpers are inert: no kubeconfig/provider execution, ambient files,
// in-cluster credentials, token previews, proxy hooks or transport construction.
type AuthConfig struct {
	Type models.ClusterAuthType

	KubeConfigPath    string
	KubeConfigContent string

	ServiceAccountToken string
	ServiceAccountPath  string

	BearerToken     string
	BearerTokenFile string

	ClientCertData string
	ClientKeyData  string
	ClientCertPath string
	ClientKeyPath  string
	CAData         string
	CAPath         string

	OIDCIssuerURL    string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCRefreshToken string
	OIDCScopes       []string

	ExecCommand string
	ExecArgs    []string
	ExecEnv     map[string]string

	ServerURL string
	Insecure  bool
}

func NewAuthConfig(authType models.ClusterAuthType) *AuthConfig { return &AuthConfig{Type: authType} }
func (a *AuthConfig) BuildRESTConfig() (*rest.Config, error) {
	return nil, models.ErrLegacyDirectUnavailable
}
func CreateServiceAccountConfig(string, string) *AuthConfig {
	return NewAuthConfig(models.ClusterAuthType("retired"))
}
func ValidateAuthConfig(context.Context, *AuthConfig) error { return models.ErrLegacyDirectUnavailable }
