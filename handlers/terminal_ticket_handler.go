package handlers

import (
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
)

type terminalTicketRequest struct {
	Method string `json:"method"`
}

// CreateTerminalTicket exchanges the authenticated JWT for an opaque, single-use WebSocket credential.
func (h *ResourcesHandler) CreateTerminalTicket(c *gin.Context) {
	userID, err := middleware.GetUserID(c)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid resource ID"})
		return
	}
	var req terminalTicketRequest
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid terminal request"})
			return
		}
	}
	if req.Method == "" {
		req.Method = "exec"
	}
	if req.Method != "exec" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unsupported terminal method"})
		return
	}
	if _, err = h.resourceService.GetResourceByID(c.Request.Context(), id, userID); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Resource not found"})
		return
	}
	ticket, expires, err := services.GetTerminalTicketService().IssueContext(c.Request.Context(), userID, id, req.Method)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Terminal session storage is unavailable. Please retry later."})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, gin.H{"ticket": ticket, "expiresAt": expires})
}
