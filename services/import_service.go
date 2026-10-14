package services

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/utils/config"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var ErrLegacyImportRetired = errors.New("global import execution retired; use workspace import jobs")

// Direct legacy callers cannot bypass scoped ownership or invoke an executor.
type ImportService struct{}

func NewImportService() *ImportService { return &ImportService{} }
func GetImportService() *ImportService { return NewImportService() }
func SetImportService(*ImportService)  {}
func legacyImportError() error {
	if err := config.RequireCommunityExecution(); err != nil {
		return err
	}
	return ErrLegacyImportRetired
}
func (*ImportService) AnalyzeImport(context.Context, *models.ImportRequest) (*models.ImportAnalysis, error) {
	return nil, legacyImportError()
}
func (*ImportService) TryFastImport(context.Context, *models.ImportRequest) (*models.ImportAnalysis, error) {
	return nil, legacyImportError()
}
func (*ImportService) StartAsyncImport(context.Context, *models.ImportRequest, primitive.ObjectID) (*models.ImportSession, error) {
	return nil, legacyImportError()
}
func (*ImportService) ExecuteAsyncImport(primitive.ObjectID, *models.ImportRequest) {}
func (*ImportService) ApplyImport(context.Context, *models.ApplyImportRequest, primitive.ObjectID) (*models.Workflow, error) {
	return nil, legacyImportError()
}
func (*ImportService) CreateWorkflowFromImport(context.Context, string, *models.ImportAnalysis, primitive.ObjectID, string) (*models.Workflow, error) {
	return nil, legacyImportError()
}
func (*ImportService) GetImportSession(context.Context, primitive.ObjectID) (*models.ImportSession, error) {
	return nil, legacyImportError()
}
