package handlers

import (
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
)

type MetricsHandler struct {
	clusterService *services.KubernetesClusterService
	logger         *logrus.Logger
}

func NewMetricsHandler() *MetricsHandler {
	return &MetricsHandler{
		clusterService: services.GetKubernetesClusterService(),
		logger:         logrus.New(),
	}
}

// GetMetricsOverview returns aggregated metrics across all user clusters
func (h *MetricsHandler) GetMetricsOverview(c *gin.Context) {
	RetiredDirectHandler(c)
}

// GetResourceMetrics returns per-resource metrics with filtering
func (h *MetricsHandler) GetResourceMetrics(c *gin.Context) {
	RetiredDirectHandler(c)
}
