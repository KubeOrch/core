package handlers

import (
	"io"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/sirupsen/logrus"
	"k8s.io/client-go/tools/remotecommand"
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

// StreamResourceStatus subscribes to resource status updates via unified SSE broadcaster
// This handler only subscribes to the broadcaster - watchers are started elsewhere when resources
// are created/updated via workflows
func (h *ResourcesHandler) StreamResourceStatus(c *gin.Context) {
	RetiredDirectHandler(c)
}
