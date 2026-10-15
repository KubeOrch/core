package kubernetes

import (
	"github.com/KubeOrch/core/models"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func CreateClientFromConfig(*rest.Config) (*kubernetes.Clientset, error) {
	return nil, models.ErrLegacyDirectUnavailable
}
func CreateClientFromAuth(*AuthConfig) (*kubernetes.Clientset, error) {
	return nil, models.ErrLegacyDirectUnavailable
}
