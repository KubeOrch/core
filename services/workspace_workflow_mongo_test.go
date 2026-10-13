package services

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestWorkspaceWorkflowMongoIsolationMigrationAndLimits(t *testing.T) {
	uri := os.Getenv("WORKFLOW_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set WORKFLOW_TEST_MONGO_URI for disposable Mongo acceptance")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(ctx, nil))
	db := client.Database("workflow_acceptance_" + primitive.NewObjectID().Hex())
	defer client.Disconnect(context.Background())
	defer db.Drop(context.Background())
	oldW, oldV, oldR := database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl
	database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl = db.Collection("workflows"), db.Collection("workflow_versions"), db.Collection("workflow_runs")
	defer func() {
		database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl = oldW, oldV, oldR
	}()
	s := NewWorkspaceWorkflowService()
	a, b, owner, stranger := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	w := &models.Workflow{Name: "workspace A", Nodes: []models.WorkflowNode{{ID: "node", Type: "deployment", Data: map[string]interface{}{"image": "example:v1"}}}}
	require.NoError(t, s.Create(ctx, a, owner, w))
	_, err = s.Get(ctx, b, w.ID)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	_, err = s.Update(ctx, b, w.ID, bson.M{"name": "attack"})
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	_, err = s.RunsFor(ctx, b, w.ID, 10)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	_, _, err = s.Snapshot(ctx, b, w.ID, owner, models.WorkflowVersionDoc{}, nil)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	_, err = GetWorkflowByID(w.ID)
	require.Error(t, err)
	_, err = UpdateWorkflow(w.ID, bson.M{"name": "legacy attack"})
	require.Error(t, err)
	_, err = CreateVersion(CreateVersionInput{WorkflowID: w.ID, UserID: owner})
	require.Error(t, err)
	_, err = CloneWorkflow(w.ID, "legacy clone", owner)
	require.Error(t, err)
	require.Error(t, UpdateWorkflowDeploymentImage(w.ID, "attacker:image"))
	_, err = (&ImportService{}).ApplyImport(ctx, &models.ApplyImportRequest{WorkflowID: w.ID.Hex()}, owner)
	require.Error(t, err)
	_, err = (&BuildService{}).StartBuild(ctx, models.StartBuildRequest{WorkflowID: w.ID.Hex()}, owner)
	require.ErrorContains(t, err, "workflow not found")
	search, err := searchWorkflows(ctx, owner, "workspace A")
	require.NoError(t, err)
	require.Empty(t, search)
	stats, err := computeStats()
	require.NoError(t, err)
	require.Zero(t, stats.TotalWorkflows)
	require.Error(t, GetResourceWatcherManager().StartWatcher(w.ID, "node", "resource", "default", "deployment", nil))
	_, err = s.Update(ctx, a, w.ID, bson.M{"name": "updated"})
	require.NoError(t, err)
	// Preserve the identical BSON millisecond timestamp across a successful
	// write: revision CAS must still reject a stale concurrent read.
	stale, err := s.Get(ctx, a, w.ID)
	require.NoError(t, err)
	_, err = s.Update(ctx, a, w.ID, bson.M{"name": "new concurrent state"})
	require.NoError(t, err)
	_, err = s.Workflows.UpdateOne(ctx, bson.M{"_id": w.ID}, bson.M{"$set": bson.M{"updated_at": stale.UpdatedAt}})
	require.NoError(t, err)
	staleWrite, err := s.Workflows.UpdateOne(ctx, workflowRevisionFilter(a, w.ID, stale), bson.M{"$set": bson.M{"description": "stale state"}, "$inc": bson.M{"storage_revision": 1}})
	require.NoError(t, err)
	require.Zero(t, staleWrite.MatchedCount)
	v, _, err := s.Snapshot(ctx, a, w.ID, owner, models.WorkflowVersionDoc{Name: "release"}, nil)
	require.NoError(t, err)
	require.Equal(t, 2, v.Version)
	_, err = s.VersionMetadata(ctx, b, w.ID, 2, bson.M{"name": "attack"})
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	_, err = s.VersionMetadata(ctx, a, w.ID, 2, bson.M{"name": "renamed"})
	require.NoError(t, err)
	restore := 1
	_, restored, err := s.Snapshot(ctx, a, w.ID, owner, models.WorkflowVersionDoc{}, &restore)
	require.NoError(t, err)
	require.Equal(t, 3, restored.CurrentVersion)
	_, err = s.Runs.InsertOne(ctx, models.WorkflowRun{ID: primitive.NewObjectID(), WorkspaceID: b, WorkflowID: w.ID, Logs: []string{"foreign"}})
	require.NoError(t, err)
	runs, err := s.RunsFor(ctx, a, w.ID, 10)
	require.NoError(t, err)
	require.Empty(t, runs)

	legacy := &models.Workflow{Name: "legacy", OwnerID: owner, ClusterID: "private-cluster"}
	require.NoError(t, CreateWorkflow(legacy))
	_, err = CloneWorkflow(legacy.ID, "foreign", stranger)
	require.Error(t, err)
	_, err = s.Migrate(ctx, a, legacy.ID, stranger)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	release, err := AcquireLegacyWorkflowOperation(ctx, legacy.ID, owner)
	require.NoError(t, err)
	_, err = s.Migrate(ctx, a, legacy.ID, owner)
	require.ErrorIs(t, err, ErrWorkflowConflict)
	release()
	readRelease, err := AcquireLegacyWorkflowRead(ctx, legacy.ID, owner)
	require.NoError(t, err)
	runRelease, err := AcquireLegacyWorkflowOperation(ctx, legacy.ID, owner)
	require.NoError(t, err)
	runRelease()
	_, err = s.Migrate(ctx, a, legacy.ID, owner)
	require.ErrorIs(t, err, ErrWorkflowConflict)
	readRelease()
	_, err = database.WorkflowRunColl.InsertOne(ctx, models.WorkflowRun{ID: primitive.NewObjectID(), WorkflowID: legacy.ID, Status: models.WorkflowRunStatusRunning})
	require.NoError(t, err)
	_, err = s.Migrate(ctx, a, legacy.ID, owner)
	require.ErrorIs(t, err, ErrWorkflowConflict)
	_, err = database.WorkflowRunColl.UpdateMany(ctx, bson.M{"workflow_id": legacy.ID}, bson.M{"$set": bson.M{"status": models.WorkflowRunStatusCompleted}})
	require.NoError(t, err)
	legacyVersion, err := CreateVersion(CreateVersionInput{WorkflowID: legacy.ID, UserID: owner, Name: "before migration"})
	require.NoError(t, err)
	migrated, err := s.Migrate(ctx, a, legacy.ID, owner)
	require.NoError(t, err)
	require.Equal(t, a, migrated.WorkspaceID)
	require.Empty(t, migrated.ClusterID)
	require.Equal(t, "private-cluster", migrated.MigrationClusterID)
	require.Len(t, migrated.WorkspaceVersions, 2)
	require.Error(t, UpdateVersionRunStatus(legacyVersion.ID, primitive.NewObjectID(), "failed"))
	_, err = s.Migrate(ctx, b, legacy.ID, owner)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	_, err = s.Migrate(ctx, a, legacy.ID, owner)
	require.NoError(t, err)
	_, err = GetWorkflowByID(legacy.ID)
	require.Error(t, err)
	legacyList, err := ListWorkflows(owner)
	require.NoError(t, err)
	require.Empty(t, legacyList)
	_, err = GetVersionByNumber(legacy.ID, 2)
	require.Error(t, err)
	legacyRuns, err := GetWorkflowRuns(legacy.ID, 10)
	require.NoError(t, err)
	require.Empty(t, legacyRuns)
	runs, err = s.RunsFor(ctx, a, legacy.ID, 10)
	require.NoError(t, err)
	require.Len(t, runs, 1)

	// A durable pending fence represents interruption after ownership claim.
	pending := &models.Workflow{Name: "pending", OwnerID: owner}
	require.NoError(t, CreateWorkflow(pending))
	_, err = s.Workflows.UpdateOne(ctx, bson.M{"_id": pending.ID}, bson.M{"$set": bson.M{"workspace_id": a, "migration_pending": true}})
	require.NoError(t, err)
	_, err = s.Get(ctx, a, pending.ID)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	_, err = GetWorkflowByID(pending.ID)
	require.Error(t, err)
	restarted := NewWorkspaceWorkflowService()
	_, err = restarted.Migrate(ctx, a, pending.ID, owner)
	require.NoError(t, err)

	conflicted := &models.Workflow{Name: "conflicted", OwnerID: owner}
	require.NoError(t, CreateWorkflow(conflicted))
	_, err = s.Runs.InsertOne(ctx, models.WorkflowRun{ID: primitive.NewObjectID(), WorkflowID: conflicted.ID, WorkspaceID: b})
	require.NoError(t, err)
	_, err = s.Migrate(ctx, a, conflicted.ID, owner)
	require.ErrorIs(t, err, ErrWorkflowMigrationConflict)
	unchanged, err := GetWorkflowByID(conflicted.ID)
	require.NoError(t, err)
	require.True(t, unchanged.WorkspaceID.IsZero())

	concurrent := &models.Workflow{Name: "concurrent", OwnerID: owner}
	require.NoError(t, CreateWorkflow(concurrent))
	var wg sync.WaitGroup
	failures := make(chan error, 2)
	for _, target := range []primitive.ObjectID{a, b} {
		wg.Add(1)
		go func(target primitive.ObjectID) {
			defer wg.Done()
			_, err := NewWorkspaceWorkflowService().Migrate(ctx, target, concurrent.ID, owner)
			failures <- err
		}(target)
	}
	wg.Wait()
	close(failures)
	success := 0
	for err := range failures {
		if err == nil {
			success++
		} else {
			require.True(t, errors.Is(err, ErrWorkflowConflict) || errors.Is(err, mongo.ErrNoDocuments))
		}
	}
	require.Equal(t, 1, success)

	// An actual Mongo document below 16 MiB must reject growth at our 12 MiB
	// budget without partially incrementing its snapshot counter.
	large := &models.Workflow{Name: "large", Nodes: []models.WorkflowNode{{ID: "large", Data: map[string]interface{}{"payload": strings.Repeat("x", 700<<10)}}}}
	require.NoError(t, s.Create(ctx, a, owner, large))
	for i := 0; i < 30; i++ {
		_, _, err = s.Snapshot(ctx, a, large.ID, owner, models.WorkflowVersionDoc{}, nil)
		if errors.Is(err, ErrWorkflowSizeLimit) {
			break
		}
		require.NoError(t, err)
	}
	require.ErrorIs(t, err, ErrWorkflowSizeLimit)
	before, err := s.Get(ctx, a, large.ID)
	require.NoError(t, err)
	_, _, err = s.Snapshot(ctx, a, large.ID, owner, models.WorkflowVersionDoc{}, nil)
	require.ErrorIs(t, err, ErrWorkflowSizeLimit)
	after, err := s.Get(ctx, a, large.ID)
	require.NoError(t, err)
	require.Equal(t, before.CurrentVersion, after.CurrentVersion)
	over := &models.Workflow{ID: primitive.NewObjectID(), Name: "oversized legacy", OwnerID: owner, Nodes: []models.WorkflowNode{{ID: "large", Data: map[string]interface{}{"payload": strings.Repeat("x", 7<<20)}}}, Versions: []models.WorkflowVersion{{Version: 1, Nodes: []models.WorkflowNode{{ID: "large", Data: map[string]interface{}{"payload": strings.Repeat("x", 6<<20)}}}}}}
	_, err = s.Workflows.InsertOne(ctx, over)
	require.NoError(t, err)
	_, err = s.Migrate(ctx, a, over.ID, owner)
	require.ErrorIs(t, err, ErrWorkflowSizeLimit)
	unchanged, err = GetWorkflowByID(over.ID)
	require.NoError(t, err)
	require.True(t, unchanged.WorkspaceID.IsZero())
}
