package handlers

import (
	"encoding/json"
	"fmt"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/sirupsen/logrus"
	"github.com/spf13/viper"
	"io"
	"k8s.io/client-go/tools/remotecommand"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type ResourcesHandler struct {
	resourceService *services.ResourceService
	clusterService  *services.KubernetesClusterService
	logger          *logrus.Logger
}

// ResourceSummaryResponse represents the minimal resource data for list views
type ResourceSummaryResponse struct {
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	Namespace   string                 `json:"namespace"`
	Type        string                 `json:"type"`
	ClusterName string                 `json:"clusterName"`
	Status      string                 `json:"status"`
	CreatedAt   time.Time              `json:"createdAt"`
	IsFavorite  bool                   `json:"isFavorite"`
	Summary     map[string]interface{} `json:"summary"`
}

func NewResourcesHandler() *ResourcesHandler {
	return &ResourcesHandler{
		resourceService: services.GetResourceService(),
		clusterService:  services.GetKubernetesClusterService(),
		logger:          logrus.New(),
	}
}

// GetResources retrieves resources from database (with optional sync)
func (h *ResourcesHandler) GetResources(c *gin.Context) {
	RetiredDirectHandler(c)
}

// GetResourceByID retrieves a single resource
func (h *ResourcesHandler) GetResourceByID(c *gin.Context) {
	RetiredDirectHandler(c)
}

// UpdateResourceUserFields updates user-specific fields (tags, notes, favorites)
func (h *ResourcesHandler) UpdateResourceUserFields(c *gin.Context) {
	RetiredDirectHandler(c)
}

// SyncResources triggers a manual sync of all clusters
func (h *ResourcesHandler) SyncResources(c *gin.Context) {
	RetiredDirectHandler(c)
}

// GetDeploymentPods gets all pods belonging to a deployment
func (h *ResourcesHandler) GetDeploymentPods(c *gin.Context) {
	RetiredDirectHandler(c)
}

// StreamPodLogs streams pod logs via Server-Sent Events (SSE)
// First sends historical logs, then streams live logs
func (h *ResourcesHandler) StreamPodLogs(c *gin.Context) {
	RetiredDirectHandler(c)
}

// WebSocket upgrader configuration
var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		// In debug mode, allow any origin for development
		if gin.Mode() == gin.DebugMode {
			return true
		}
		origins := r.Header.Values("Origin")
		return len(origins) == 1 && terminalOriginAllowed(origins[0], viper.GetString("CORS_ALLOWED_ORIGINS"))
	},
}

// Browser origins contain only scheme and authority. Exact configured matches
// keep Community release terminals usable without accepting wildcard, opaque,
// credential-bearing or lookalike origins.
func terminalOriginAllowed(origin, configured string) bool {
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	if configured == "" {
		configured = "http://localhost:3001"
	}
	for _, allowed := range strings.Split(configured, ",") {
		if strings.TrimSpace(allowed) == origin {
			return true
		}
	}
	return false
}

// TerminalMessage represents WebSocket messages for terminal communication
type TerminalMessage struct {
	Type string `json:"type"` // "input", "output", "resize", "error", "close"
	Data string `json:"data"`
	Rows uint16 `json:"rows,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
}

// TerminalSession handles the bidirectional terminal stream
type TerminalSession struct {
	ws        *websocket.Conn
	sizeChan  chan remotecommand.TerminalSize
	inputChan chan []byte
	logger    *logrus.Logger
	mu        sync.Mutex
}

// Read reads from WebSocket and writes to stdin
func (t *TerminalSession) Read(p []byte) (int, error) {
	// Read from the input channel instead of directly from WebSocket
	// This prevents race conditions with the WebSocket reader goroutine
	data, ok := <-t.inputChan
	if !ok {
		// Channel closed, WebSocket connection ended
		return 0, io.EOF
	}

	// Copy data to the provided buffer
	n := copy(p, data)

	// Log the input for debugging
	t.logger.WithFields(map[string]interface{}{
		"data_len": len(data),
		"copied":   n,
	}).Debug("Read input from channel")

	return n, nil
}

// Write writes output from stdout/stderr to WebSocket
func (t *TerminalSession) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	msg := TerminalMessage{
		Type: "output",
		Data: string(p),
	}

	if err := t.ws.WriteJSON(msg); err != nil {
		return 0, err
	}

	return len(p), nil
}

// Next handles terminal resize events
func (t *TerminalSession) Next() *remotecommand.TerminalSize {
	size := <-t.sizeChan
	return &size
}

// HandleTerminalSession manages the WebSocket terminal connection
func (h *ResourcesHandler) HandleTerminalSession(c *gin.Context) {
	RetiredDirectHandler(c)
}

// buildResourceSummary creates a summary object for a resource
func buildResourceSummary(r *models.Resource) map[string]interface{} {
	summary := make(map[string]interface{})

	switch r.Type {
	case models.ResourceTypeDeployment, models.ResourceTypeStatefulSet:
		if r.Spec.Replicas != nil && r.Spec.ReadyReplicas != nil {
			summary["replicas"] = fmt.Sprintf("%d/%d", *r.Spec.ReadyReplicas, *r.Spec.Replicas)
		}
		if r.Spec.AvailableReplicas != nil {
			summary["available"] = *r.Spec.AvailableReplicas
		}

	case models.ResourceTypePod:
		if len(r.Spec.Containers) > 0 {
			summary["containers"] = len(r.Spec.Containers)
			// Count restarts
			totalRestarts := int32(0)
			for _, c := range r.Spec.Containers {
				totalRestarts += c.RestartCount
			}
			summary["restarts"] = totalRestarts
		}
		summary["nodeName"] = r.Spec.NodeName
		summary["podIP"] = r.Spec.PodIP

	case models.ResourceTypeService:
		summary["type"] = r.Spec.ServiceType
		summary["clusterIP"] = r.Spec.ClusterIP
		if len(r.Spec.Ports) > 0 {
			summary["ports"] = len(r.Spec.Ports)
		}

	case models.ResourceTypeIngress:
		summary["class"] = r.Spec.IngressClass
		if len(r.Spec.IngressHosts) > 0 {
			summary["hosts"] = r.Spec.IngressHosts
		}
		summary["rules"] = r.Spec.IngressRules
		summary["paths"] = r.Spec.IngressPaths
		if r.Spec.LoadBalancerIP != "" {
			summary["loadBalancerIP"] = r.Spec.LoadBalancerIP
		}

	case models.ResourceTypeNode:
		summary["cpu"] = r.Spec.NodeCapacity.CPU
		summary["memory"] = r.Spec.NodeCapacity.Memory
	}

	// Calculate age
	age := time.Since(r.CreatedAt)
	if age.Hours() < 1 {
		summary["age"] = fmt.Sprintf("%dm", int(age.Minutes()))
	} else if age.Hours() < 24 {
		summary["age"] = fmt.Sprintf("%dh", int(age.Hours()))
	} else {
		summary["age"] = fmt.Sprintf("%dd", int(age.Hours()/24))
	}

	return summary
}

// sendSSEComplete sends a complete event to gracefully close the SSE stream
func (h *ResourcesHandler) sendSSEComplete(c *gin.Context, message string) {
	c.SSEvent("complete", message)
	c.Writer.Flush()
}

// sendSSEInitialState sends the initial resource state to the SSE client
func (h *ResourcesHandler) sendSSEInitialState(c *gin.Context, resource *models.Resource) error {
	initialData := map[string]interface{}{
		"id":        resource.ID.Hex(),
		"name":      resource.Name,
		"namespace": resource.Namespace,
		"type":      resource.Type,
		"status":    resource.Status,
		"spec":      resource.Spec,
	}
	initialJSON, err := json.Marshal(initialData)
	if err != nil {
		return err
	}
	c.SSEvent("metadata", string(initialJSON))
	c.Writer.Flush()
	return nil
}

// relaySSEEvents relays events from the broadcaster channel to the SSE client
func (h *ResourcesHandler) relaySSEEvents(c *gin.Context, resourceID string, eventChan <-chan services.StreamEvent) {
	for {
		select {
		case <-c.Request.Context().Done():
			h.logger.WithField("resource_id", resourceID).Info("Client disconnected from resource status stream")
			return

		case event, ok := <-eventChan:
			if !ok {
				h.sendSSEComplete(c, "Stream closed")
				return
			}

			eventJSON, err := json.Marshal(event.Data)
			if err != nil {
				h.logger.WithError(err).Error("Failed to marshal event data")
				continue
			}
			c.SSEvent(event.EventType, string(eventJSON))
			c.Writer.Flush()

			// Check for write errors
			if c.Errors.Last() != nil {
				h.logger.WithError(c.Errors.Last()).Warn("Error writing SSE event")
				return
			}
		}
	}
}

// StreamResourceStatus subscribes to resource status updates via unified SSE broadcaster
// This handler only subscribes to the broadcaster - watchers are started elsewhere when resources
// are created/updated via workflows
func (h *ResourcesHandler) StreamResourceStatus(c *gin.Context) {
	RetiredDirectHandler(c)
}
