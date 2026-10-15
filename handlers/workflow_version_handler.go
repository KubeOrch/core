package handlers

import "github.com/gin-gonic/gin"

// Personal versions cannot bypass current workspace definition authority.
func ListVersionsHandler(c *gin.Context)    { RetiredWorkflowHandler(c) }
func GetVersionHandler(c *gin.Context)      { RetiredWorkflowHandler(c) }
func CreateVersionHandler(c *gin.Context)   { RetiredWorkflowHandler(c) }
func UpdateVersionHandler(c *gin.Context)   { RetiredWorkflowHandler(c) }
func RestoreVersionHandler(c *gin.Context)  { RetiredWorkflowHandler(c) }
func CompareVersionsHandler(c *gin.Context) { RetiredWorkflowHandler(c) }
