package services

import (
	"context"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/utils/config"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestHostedInternalExecutionFailsBeforePersistenceOrCommands(t *testing.T) {
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "hosted")
	ctx := context.Background()
	// Nil collaborators prove these guards execute before DB, Git/Docker,
	// Kubernetes clients, persistence and goroutine startup.
	build := &BuildService{}
	_, err := build.StartBuild(ctx, models.StartBuildRequest{}, primitive.NewObjectID())
	require.ErrorIs(t, err, config.ErrHostedSurfaceUnavailable)
	build.ExecuteBuild(primitive.NewObjectID())
	executor := &WorkflowExecutor{}
	_, err = executor.ExecuteWorkflow(ctx, primitive.NewObjectID(), primitive.NewObjectID(), nil)
	require.ErrorIs(t, err, config.ErrHostedSurfaceUnavailable)
	imports := &ImportService{}
	require.ErrorIs(t, executor.CleanupWorkflowResources(ctx, nil, primitive.NewObjectID()), config.ErrHostedSurfaceUnavailable)
	require.ErrorIs(t, executor.CleanupDeletedNodes(ctx, nil, nil, primitive.NewObjectID()), config.ErrHostedSurfaceUnavailable)
	_, err = imports.AnalyzeImport(ctx, nil)
	require.ErrorIs(t, err, config.ErrHostedSurfaceUnavailable)
	_, err = imports.TryFastImport(ctx, nil)
	require.ErrorIs(t, err, config.ErrHostedSurfaceUnavailable)
	_, err = imports.StartAsyncImport(ctx, nil, primitive.NewObjectID())
	require.ErrorIs(t, err, config.ErrHostedSurfaceUnavailable)
	imports.ExecuteAsyncImport(primitive.NewObjectID(), nil)
}
