package kubernetes

import (
	"context"
	"github.com/KubeOrch/core/models"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd/api"
)

type KubeConfigLoader struct{}

func NewKubeConfigLoader() *KubeConfigLoader                            { return &KubeConfigLoader{} }
func (k *KubeConfigLoader) WithKubeConfigPath(string) *KubeConfigLoader { return k }
func (k *KubeConfigLoader) WithContext(string) *KubeConfigLoader        { return k }
func (k *KubeConfigLoader) WithNamespace(string) *KubeConfigLoader      { return k }
func (k *KubeConfigLoader) Load() (*rest.Config, error) {
	return nil, models.ErrLegacyDirectUnavailable
}
func (k *KubeConfigLoader) LoadRawConfig() (*api.Config, error) {
	return nil, models.ErrLegacyDirectUnavailable
}
func ValidateClusterConnection(context.Context, *rest.Config) error {
	return models.ErrLegacyDirectUnavailable
}
func ValidateClusterConnectionWithRetry(context.Context, *rest.Config) error {
	return models.ErrLegacyDirectUnavailable
}

type ClusterInfo struct {
	Name      string
	Server    string
	AuthInfo  string
	Namespace string
	Current   bool
}

func ListAvailableClusters(string) ([]ClusterInfo, error) {
	return nil, models.ErrLegacyDirectUnavailable
}
func GetConfigForContext(string, string) (*rest.Config, error) {
	return nil, models.ErrLegacyDirectUnavailable
}
func IsInCluster() bool { return false }
