package services

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func exerciseRetiredPersonalWorkflowHelpers(t *testing.T, id, owner primitive.ObjectID) {
	t.Helper()
	require.ErrorIs(t, CreateWorkflow(nil), ErrLegacyWorkflowRetired)
	_, err := GetWorkflowByID(id)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = UpdateWorkflow(id, bson.M{"name": "must-not-write"})
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = SaveWorkflowVersion(id, nil, nil, "must-not-snapshot", owner)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = ListWorkflows(owner)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	require.ErrorIs(t, DeleteWorkflow(id), ErrLegacyWorkflowRetired)
	_, err = CloneWorkflow(id, "must-not-clone", owner)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	require.ErrorIs(t, UpdateWorkflowStatus(id, models.WorkflowStatus("published")), ErrLegacyWorkflowRetired)
	require.ErrorIs(t, RecordWorkflowRun(nil), ErrLegacyWorkflowRetired)
	_, err = GetWorkflowRuns(id, 10)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = GetRecentWorkflows(owner, 5)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = GetWorkflowsByUserAndCluster(owner, "old-default")
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	require.ErrorIs(t, UpdateWorkflowDeploymentImage(id, "must-not-join:image"), ErrLegacyWorkflowRetired)
	_, err = CreateVersion(CreateVersionInput{WorkflowID: id, UserID: owner})
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = getNextVersionNumber(t.Context(), id)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = GetVersions(id, 1, 10)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = GetVersionByNumber(id, 1)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = UpdateVersionMetadata(id, 1, UpdateVersionMetadataInput{})
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = RestoreVersion(id, 1, owner)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = CompareVersions(id, 1, 2)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = GetLatestVersion(id)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	require.ErrorIs(t, MigrateEmbeddedVersions(id), ErrLegacyWorkflowRetired)
	require.ErrorIs(t, UpdateVersionRunStatus(id, id, "failed"), ErrLegacyWorkflowRetired)
	_, err = Search(owner, "must-not-read")
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = searchWorkflows(t.Context(), owner, "must-not-read")
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = searchResources(t.Context(), owner, "must-not-read")
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = searchClusters(t.Context(), owner, "must-not-read")
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = computeStats()
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = GetDashboardStats()
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)

	// Private callbacks must also refuse stale queued work before dereferencing
	// their receiver/input, writing graph status/history, or publishing raw errors.
	var executor *WorkflowExecutor
	require.ErrorIs(t, executor.saveWorkflowRun(nil), ErrLegacyWorkflowRetired)
	require.ErrorIs(t, executor.updatePVCNodeStatus(id, "node", nil), ErrLegacyWorkflowRetired)
	require.ErrorIs(t, executor.updateStatefulSetNodeStatus(id, "node", nil), ErrLegacyWorkflowRetired)
	require.ErrorIs(t, executor.updateResourceNodeStatus(id, "node", "deployment", "failed", "private", nil, nil), ErrLegacyWorkflowRetired)
	require.ErrorIs(t, executor.updateDeploymentNodeStatus(id, "node", nil), ErrLegacyWorkflowRetired)
	require.ErrorIs(t, executor.updateNodeStatus(id, "node", nil), ErrLegacyWorkflowRetired)
	require.ErrorIs(t, executor.updateIngressNodeStatus(id, "node", nil), ErrLegacyWorkflowRetired)
	executor.updateWorkflowRunStatus(nil, models.WorkflowRunStatusFailed, "private")
	executor.updateWorkflowStats(id, false)
	executor.linkNodeResourceToWorkflow(t.Context(), nil, owner, "private", id, "private")
	executor.broadcastSecretNodeUpdate(id, "node", "failed", "private")
	executor.broadcastNodeError(id, "node", "secret", "private")
	var channels *NotificationChannelService
	require.ErrorIs(t, channels.deliverLegacy(t.Context(), owner, id, nil), ErrAlertSourceUnauthorized)
	lease, err := acquireLegacyAlertSource(t.Context(), owner, models.AlertRuleTypeWorkflow, nil)
	require.ErrorIs(t, err, ErrAlertSourceUnauthorized)
	require.Nil(t, lease)
	lease, err = acquireLegacyAlertSourceCollections(t.Context(), nil, nil, owner, models.AlertRuleTypeWorkflow, nil)
	require.ErrorIs(t, err, ErrAlertSourceUnauthorized)
	require.Nil(t, lease)
}

func TestPersonalWorkflowHelpersRetireBeforeDatabaseOrCallbacks(t *testing.T) {
	oldW, oldV, oldR, oldD := database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl
	database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl = nil, nil, nil, nil
	t.Cleanup(func() {
		database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl = oldW, oldV, oldR, oldD
	})
	for _, mode := range []string{"community", "hosted"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("KUBEORCH_DEPLOYMENT_MODE", mode)
			require.NotPanics(t, func() { exerciseRetiredPersonalWorkflowHelpers(t, primitive.NewObjectID(), primitive.NewObjectID()) })
		})
	}
}

func TestRetiredWorkflowStreamsCannotRegisterPublishOrStartPodLogs(t *testing.T) {
	var absent *SSEBroadcaster
	for _, key := range []string{"workflow:private", "pod-logs:private"} {
		stream := absent.Subscribe(key, -1)
		_, open := <-stream
		require.False(t, open)
		absent.Unsubscribe(key, stream)
		absent.Publish(StreamEvent{StreamKey: key, Data: map[string]interface{}{"private": "must-not-publish"}})
		require.Zero(t, absent.GetSubscriberCount(key))
	}
	b := &SSEBroadcaster{subscribers: make(map[string][]chan StreamEvent), logger: logrus.NewEntry(logrus.New())}
	for _, key := range []string{"build:allowed", "import:allowed", "workspace:allowed"} {
		stream := b.Subscribe(key, 1)
		b.Publish(StreamEvent{Type: "workflow", StreamKey: key})
		b.Publish(StreamEvent{Type: "pod-logs", StreamKey: key})
		select {
		case <-stream:
			t.Fatal("personal workflow payload reached another stream family")
		default:
		}
		b.Publish(StreamEvent{Type: "build", StreamKey: key, EventType: "compatible"})
		require.Equal(t, "compatible", (<-stream).EventType)
		b.Unsubscribe(key, stream)
	}
	require.Empty(t, b.GetAllStreamKeys())
	var manager *PodLogStreamManager
	started, err := manager.StartLogStream("private", nil, "private", "private", "", nil)
	require.False(t, started)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	require.NotPanics(t, func() {
		manager.StartCleanupTask(0)
		manager.CheckAndCleanupIdleStreams()
		manager.StopLogStream("private")
	})
	require.False(t, manager.IsStreaming("private"))
	require.NotNil(t, GetPodLogStreamManager())
}

func TestPersonalWorkflowMongoRetirementPreservesBSONAndDurableLeases(t *testing.T) {
	uri := os.Getenv("WORKFLOW_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set WORKFLOW_TEST_MONGO_URI for disposable Mongo acceptance")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(ctx, nil))
	db := client.Database("workflow_retirement_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() { _ = db.Drop(context.Background()); _ = client.Disconnect(context.Background()) })
	oldW, oldV, oldR, oldD := database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl
	database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl = db.Collection("workflows"), db.Collection("workflow_versions"), db.Collection("workflow_runs"), db.Collection("dashboard_stats")
	t.Cleanup(func() {
		database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl = oldW, oldV, oldR, oldD
	})
	id, owner, operation, read := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	for _, coll := range []*mongo.Collection{database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl} {
		_, err := coll.InsertOne(ctx, bson.D{{Key: "_id", Value: id}, {Key: "owner_id", Value: owner}, {Key: "workflow_id", Value: id}, {Key: "legacy_operation_id", Value: operation}, {Key: "legacy_read_leases", Value: bson.A{read}}, {Key: "private", Value: "raw-history-must-stay-unread"}})
		require.NoError(t, err)
	}
	before := make(map[string]bson.Raw)
	for _, coll := range []*mongo.Collection{database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl} {
		raw, err := coll.FindOne(ctx, bson.M{"_id": id}).Raw()
		require.NoError(t, err)
		before[coll.Name()] = raw
	}
	exerciseRetiredPersonalWorkflowHelpers(t, id, owner)
	for _, coll := range []*mongo.Collection{database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl} {
		raw, err := coll.FindOne(ctx, bson.M{"_id": id}).Raw()
		require.NoError(t, err)
		require.Equal(t, before[coll.Name()], raw, "retired access changed "+coll.Name())
		count, err := coll.CountDocuments(ctx, bson.M{})
		require.NoError(t, err)
		require.Equal(t, int64(1), count)
	}
}
