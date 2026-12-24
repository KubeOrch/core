package handlers

import (
	"github.com/gin-gonic/gin"
)

// CreateTerminalTicket exchanges the authenticated JWT for an opaque, single-use WebSocket credential.
func (h *ResourcesHandler) CreateTerminalTicket(c *gin.Context) {
	RetiredDirectHandler(c)
}
