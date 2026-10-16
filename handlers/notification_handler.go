package handlers

import (
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
)

// NotificationHandler retains historical callers without granting personal or
// old workspace channel authority. Current workspace destinations use a
// separately versioned handler.
type NotificationHandler struct {
	Service *services.NotificationChannelService
}

// Construction is inert even before database initialization.
func NewNotificationHandler() *NotificationHandler { return &NotificationHandler{} }

func (*NotificationHandler) ListChannels(c *gin.Context)   { RetiredCredentialHandler(c) }
func (*NotificationHandler) LegacyChannels(c *gin.Context) { RetiredCredentialHandler(c) }
func (*NotificationHandler) GetChannel(c *gin.Context)     { RetiredCredentialHandler(c) }
func (*NotificationHandler) CreateChannel(c *gin.Context)  { RetiredCredentialHandler(c) }
func (*NotificationHandler) UpdateChannel(c *gin.Context)  { RetiredCredentialHandler(c) }
func (*NotificationHandler) DeleteChannel(c *gin.Context)  { RetiredCredentialHandler(c) }
func (*NotificationHandler) TestChannel(c *gin.Context)    { RetiredCredentialHandler(c) }
func (*NotificationHandler) MigrateChannel(c *gin.Context) { RetiredCredentialHandler(c) }
