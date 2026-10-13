package services

import (
	"context"
	"errors"
	"fmt"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/utils/config"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var ErrLegacyBuildRetired = errors.New("use workspace application builds with pinned source and stored registry references")

type BuildService struct{}

func GetBuildService() *BuildService                 { return &BuildService{} }
func GetBuildStreamKey(id primitive.ObjectID) string { return fmt.Sprintf("build:%s", id.Hex()) }

// Legacy records lack canonical workspace/application/revision authority. Even
// direct calls and old queued records cannot enter the former host executor.
func (*BuildService) StartBuild(context.Context, models.StartBuildRequest, primitive.ObjectID) (*models.Build, error) {
	if err := config.RequireCommunityExecution(); err != nil {
		return nil, err
	}
	return nil, ErrLegacyBuildRetired
}
func (*BuildService) ExecuteBuild(primitive.ObjectID) {}
func (*BuildService) GetBuild(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Build, error) {
	if err := config.RequireCommunityExecution(); err != nil {
		return nil, err
	}
	return nil, ErrLegacyBuildRetired
}
func (*BuildService) ListBuilds(context.Context, primitive.ObjectID, int, int) ([]*models.Build, int64, error) {
	return nil, 0, ErrLegacyBuildRetired
}
func (*BuildService) CancelBuild(context.Context, primitive.ObjectID, primitive.ObjectID) error {
	return ErrLegacyBuildRetired
}
