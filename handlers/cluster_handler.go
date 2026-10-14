package handlers

import (
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
)

type ClusterHandler struct {
	service *services.KubernetesClusterService
	logger  *logrus.Logger
}

func NewClusterHandler() *ClusterHandler {
	return &ClusterHandler{
		service: services.GetKubernetesClusterService(),
		logger:  logrus.New(),
	}
}

type AddClusterRequest struct {
	Name        string                    `json:"name" binding:"required"`
	DisplayName string                    `json:"displayName"`
	Description string                    `json:"description"`
	Server      string                    `json:"server" binding:"required"`
	AuthType    models.ClusterAuthType    `json:"authType" binding:"required"`
	Credentials models.ClusterCredentials `json:"credentials" binding:"required"`
	SingleNode  bool                      `json:"singleNode"`
	Labels      map[string]string         `json:"labels,omitempty"`
}

type ClusterResponse struct {
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	DisplayName string                 `json:"displayName"`
	Description string                 `json:"description"`
	Server      string                 `json:"server"`
	AuthType    models.ClusterAuthType `json:"authType"`
	Status      models.ClusterStatus   `json:"status"`
	Default     bool                   `json:"default"`
	SingleNode  bool                   `json:"singleNode"`
	Labels      map[string]string      `json:"labels,omitempty"`
	Metadata    models.ClusterMetadata `json:"metadata,omitempty"`
}

func (h *ClusterHandler) AddCluster(c *gin.Context) {
	RetiredDirectHandler(c)
}

func (h *ClusterHandler) ListClusters(c *gin.Context) {
	RetiredDirectHandler(c)
}

func (h *ClusterHandler) GetCluster(c *gin.Context) {
	RetiredDirectHandler(c)
}

func (h *ClusterHandler) RemoveCluster(c *gin.Context) {
	RetiredDirectHandler(c)
}

func (h *ClusterHandler) SetDefaultCluster(c *gin.Context) {
	RetiredDirectHandler(c)
}

func (h *ClusterHandler) GetDefaultCluster(c *gin.Context) {
	RetiredDirectHandler(c)
}

func (h *ClusterHandler) TestConnection(c *gin.Context) {
	RetiredDirectHandler(c)
}

func (h *ClusterHandler) RefreshMetadata(c *gin.Context) {
	RetiredDirectHandler(c)
}

func (h *ClusterHandler) GetClusterStatus(c *gin.Context) {
	RetiredDirectHandler(c)
}

func (h *ClusterHandler) GetClusterLogs(c *gin.Context) {
	RetiredDirectHandler(c)
}

type UpdateClusterRequest struct {
	DisplayName string                     `json:"displayName"`
	Description string                     `json:"description"`
	Server      string                     `json:"server"`
	AuthType    models.ClusterAuthType     `json:"authType"`
	Credentials *models.ClusterCredentials `json:"credentials,omitempty"` // Optional - only if updating token
	SingleNode  *bool                      `json:"singleNode,omitempty"`
	Insecure    *bool                      `json:"insecure,omitempty"`
	Labels      map[string]string          `json:"labels,omitempty"`
}

func (h *ClusterHandler) UpdateCluster(c *gin.Context) {
	RetiredDirectHandler(c)
}

type UpdateCredentialsRequest struct {
	Credentials models.ClusterCredentials `json:"credentials" binding:"required"`
}

func (h *ClusterHandler) UpdateCredentials(c *gin.Context) {
	RetiredDirectHandler(c)
}

type ShareClusterRequest struct {
	TargetUserID string   `json:"targetUserId" binding:"required"`
	Role         string   `json:"role" binding:"required"`
	Namespaces   []string `json:"namespaces,omitempty"`
}

func (h *ClusterHandler) ShareCluster(c *gin.Context) {
	RetiredDirectHandler(c)
}

func (h *ClusterHandler) GetClusterMetrics(c *gin.Context) {
	RetiredDirectHandler(c)
}

// Helper function to convert cluster model to response
func clusterToResponse(cluster *models.Cluster) ClusterResponse {
	return ClusterResponse{
		ID:          cluster.ID.Hex(),
		Name:        cluster.Name,
		DisplayName: cluster.DisplayName,
		Description: cluster.Description,
		Server:      cluster.Server,
		AuthType:    cluster.AuthType,
		Status:      cluster.Status,
		Default:     cluster.Default,
		SingleNode:  cluster.SingleNode,
		Labels:      cluster.Labels,
		Metadata:    cluster.Metadata,
	}
}
