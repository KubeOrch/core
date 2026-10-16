package handlers

import "github.com/gin-gonic/gin"

// Global personal workflow projections are retired in every deployment mode.
func DashboardStatsHandler(c *gin.Context) { RetiredWorkflowHandler(c) }
