package handlers

import (
	"github.com/KubeOrch/core/pkg/api"
	"github.com/gin-gonic/gin"
)

type AlertHandler struct{}

func NewAlertHandler() *AlertHandler { return &AlertHandler{} }
func retiredAlert(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	api.WriteProblem(c, 410, "legacy_alert_retired", "Global alert routes retired", "Use workspace Observe alert rules. Historical user-only events are unavailable.")
}
func (*AlertHandler) GetOverview(c *gin.Context)      { retiredAlert(c) }
func (*AlertHandler) ListRules(c *gin.Context)        { retiredAlert(c) }
func (*AlertHandler) CreateRule(c *gin.Context)       { retiredAlert(c) }
func (*AlertHandler) GetRule(c *gin.Context)          { retiredAlert(c) }
func (*AlertHandler) UpdateRule(c *gin.Context)       { retiredAlert(c) }
func (*AlertHandler) DeleteRule(c *gin.Context)       { retiredAlert(c) }
func (*AlertHandler) ToggleRule(c *gin.Context)       { retiredAlert(c) }
func (*AlertHandler) ListTemplates(c *gin.Context)    { retiredAlert(c) }
func (*AlertHandler) EnableTemplate(c *gin.Context)   { retiredAlert(c) }
func (*AlertHandler) ListEvents(c *gin.Context)       { retiredAlert(c) }
func (*AlertHandler) AcknowledgeEvent(c *gin.Context) { retiredAlert(c) }
func (*AlertHandler) ResolveEvent(c *gin.Context)     { retiredAlert(c) }
func (*AlertHandler) FireTestAlert(c *gin.Context)    { retiredAlert(c) }
func (*AlertHandler) StreamAlerts(c *gin.Context)     { retiredAlert(c) }
