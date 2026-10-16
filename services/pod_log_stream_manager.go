package services

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"time"
)

// PodLogStreamManager is an inert source-compatibility shell. A future bounded
// Agent log-tail capability needs separate current workspace/source authority.
type PodLogStreamManager struct{}

func GetPodLogStreamManager() *PodLogStreamManager { return &PodLogStreamManager{} }
func (*PodLogStreamManager) StartLogStream(string, *kubernetes.Clientset, string, string, string, *corev1.PodLogOptions) (bool, error) {
	return false, ErrLegacyWorkflowRetired
}
func (*PodLogStreamManager) StopLogStream(string)           {}
func (*PodLogStreamManager) IsStreaming(string) bool        { return false }
func (*PodLogStreamManager) CheckAndCleanupIdleStreams()    {}
func (*PodLogStreamManager) StartCleanupTask(time.Duration) {}
