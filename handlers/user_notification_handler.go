package handlers

import (
	"github.com/KubeOrch/core/pkg/api"
	"github.com/gin-gonic/gin"
)

func retiredPersonalInbox(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	api.WriteProblem(c, 410, "legacy_inbox_retired", "Global personal notification routes retired", "Use an explicit workspace personal inbox. Historical freeform rows have no trusted workspace attribution.")
}
func ListUserNotificationsHandler(c *gin.Context)        { retiredPersonalInbox(c) }
func UserNotificationUnreadCountHandler(c *gin.Context)  { retiredPersonalInbox(c) }
func MarkUserNotificationReadHandler(c *gin.Context)     { retiredPersonalInbox(c) }
func MarkAllUserNotificationsReadHandler(c *gin.Context) { retiredPersonalInbox(c) }
func StreamUserNotificationsHandler(c *gin.Context)      { retiredPersonalInbox(c) }
