package handlers

import (
	"github.com/KubeOrch/core/pkg/api"
	"github.com/gin-gonic/gin"
)

type ImportHandler struct{}

func NewImportHandler() *ImportHandler { return &ImportHandler{} }
func retiredImport(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	api.WriteProblem(c, 410, "legacy_import_retired", "Global import routes retired", "Use workspace import jobs with fresh Compose input.")
}
func (*ImportHandler) AnalyzeImportHandler(c *gin.Context)            { retiredImport(c) }
func (*ImportHandler) ApplyImportHandler(c *gin.Context)              { retiredImport(c) }
func (*ImportHandler) UploadComposeHandler(c *gin.Context)            { retiredImport(c) }
func (*ImportHandler) CreateWorkflowFromImportHandler(c *gin.Context) { retiredImport(c) }
func (*ImportHandler) GetImportSessionHandler(c *gin.Context)         { retiredImport(c) }
func (*ImportHandler) StreamImportLogsHandler(c *gin.Context)         { retiredImport(c) }
