package services

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/google/uuid"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type workflowTestAccess struct {
	w, u     primitive.ObjectID
	role     models.MembershipRole
	revision int64
	scope    *models.ResourceAccessScope
}

func (a workflowTestAccess) WorkspaceID() primitive.ObjectID { return a.w }
func (a workflowTestAccess) UserID() primitive.ObjectID      { return a.u }
func (a workflowTestAccess) Role() models.MembershipRole     { return a.role }
func (a workflowTestAccess) AccessScopeRevision() int64      { return a.revision }
func (a workflowTestAccess) Restricted() bool                { return a.scope != nil }
func (a workflowTestAccess) AllowsNamespace(e primitive.ObjectID, n string) bool {
	return a.scope.AllowsNamespace(e, n)
}
func TestWorkspaceWorkflowMongoAuthorityHistoryAndLegacy(t *testing.T) {
	uri := os.Getenv("WORKFLOW_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set WORKFLOW_TEST_MONGO_URI for actual disposable Mongo")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(ctx, nil))
	defer func() { _ = client.Disconnect(context.Background()) }()
	db := client.Database("workflow_v2_" + primitive.NewObjectID().Hex())
	defer func() { _ = db.Drop(context.Background()) }()
	oldW, oldV, oldR, oldWS, oldE := database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.WorkspaceColl, database.EnvironmentColl
	database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.WorkspaceColl, database.EnvironmentColl = db.Collection("workflows"), db.Collection("workflow_versions"), db.Collection("workflow_runs"), db.Collection("workspaces"), db.Collection("environments")
	defer func() {
		database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.WorkspaceColl, database.EnvironmentColl = oldW, oldV, oldR, oldWS, oldE
	}()
	oldSecret := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "disposable-workflow-purpose-test-key")
	defer viper.Set("JWT_SECRET", oldSecret)
	a := workflowTestAccess{w: primitive.NewObjectID(), u: primitive.NewObjectID(), role: models.MembershipRoleOwner}
	b := a
	b.w = primitive.NewObjectID()
	env := primitive.NewObjectID()
	envB := primitive.NewObjectID()
	members := func(access workflowTestAccess) models.Membership {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: access.w, UserID: access.u, Role: access.role, Status: models.MembershipStatusActive, AccessScope: access.scope, AccessScopeRevision: access.revision}
	}
	viewer := a
	viewer.u = primitive.NewObjectID()
	viewer.role = models.MembershipRoleViewer
	restricted := a
	restricted.u = primitive.NewObjectID()
	restricted.role = models.MembershipRoleOperator
	restricted.scope = &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: env.Hex(), Namespaces: []string{"allowed"}}}}
	_, err = database.WorkspaceColl.InsertMany(ctx, []any{models.Workspace{ID: a.w, Memberships: []models.Membership{members(a), members(viewer), members(restricted)}}, models.Workspace{ID: b.w, Memberships: []models.Membership{members(b)}}})
	require.NoError(t, err)
	_, err = database.EnvironmentColl.InsertMany(ctx, []any{models.Environment{ID: env, WorkspaceID: a.w}, models.Environment{ID: envB, WorkspaceID: b.w}})
	require.NoError(t, err)
	s := NewWorkspaceWorkflowService()
	key := uuid.NewString()
	request := models.CreateWorkspaceWorkflowRequest{Name: "saved intent", EnvironmentID: env.Hex(), Namespace: "allowed"}
	created, replay, err := s.Create(ctx, a, request, key, 0)
	require.NoError(t, err)
	require.False(t, replay)
	require.EqualValues(t, 1, created.Revision)
	_, replay, err = NewWorkspaceWorkflowService().Create(ctx, a, request, key, 0)
	require.NoError(t, err)
	require.True(t, replay)
	altered := request
	altered.Name = "changed body"
	_, _, err = s.Create(ctx, a, altered, key, 0)
	require.ErrorIs(t, err, ErrWorkflowConflict)
	_, err = s.Get(ctx, b, created.ID)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	read, err := s.Get(ctx, viewer, created.ID)
	require.NoError(t, err)
	require.False(t, read.CanEdit)
	_, _, err = s.Create(ctx, viewer, request, uuid.NewString(), 0)
	require.ErrorIs(t, err, ErrWorkflowAuthorization)
	_, err = s.Get(ctx, restricted, created.ID)
	require.NoError(t, err)
	node := models.WorkflowNode{ID: "config", Type: "configmap", Data: map[string]any{"namespace": "allowed", "name": "config", "data": map[string]any{"_linkedService": "authored", "_status": "authored"}, "_status": map[string]any{"message": "PRIVATE_RUNTIME"}}}
	nodes := []models.WorkflowNode{node}
	updated, _, err := s.Update(ctx, restricted, created.ID, models.UpdateWorkspaceWorkflowRequest{Nodes: &nodes}, uuid.NewString(), 1, false)
	require.NoError(t, err)
	require.EqualValues(t, 2, updated.Revision)
	require.NotContains(t, updated.Nodes[0].Data, "_status")
	require.Equal(t, "authored", updated.Nodes[0].Data["data"].(map[string]any)["_linkedService"])
	_, _, err = s.Update(ctx, a, created.ID, models.UpdateWorkspaceWorkflowRequest{Nodes: &nodes}, uuid.NewString(), 1, false)
	require.ErrorIs(t, err, ErrWorkflowConflict)
	snapshot, parent, _, err := s.VersionMutation(ctx, a, created.ID, 0, models.WorkspaceWorkflowVersionRequest{Name: "checkpoint"}, uuid.NewString(), 2, "snapshot")
	require.NoError(t, err)
	require.Equal(t, 2, snapshot.Version)
	require.Equal(t, "allowed", snapshot.Namespace)
	restored, parent, _, err := s.VersionMutation(ctx, a, created.ID, 2, models.WorkspaceWorkflowVersionRequest{}, uuid.NewString(), parent.Revision, "restore")
	require.NoError(t, err)
	require.Equal(t, 3, restored.Version)
	require.Equal(t, env, restored.EnvironmentID)
	metadata, parent, _, err := s.VersionMutation(ctx, a, created.ID, 2, models.WorkspaceWorkflowVersionRequest{Name: "edited", Tag: "safe", Description: "saved metadata"}, uuid.NewString(), parent.Revision, "version_metadata")
	require.NoError(t, err)
	require.Equal(t, "edited", metadata.Name)
	history, err := s.History(ctx, viewer, created.ID)
	require.NoError(t, err)
	require.Len(t, history, 3)
	list, err := s.List(ctx, restricted, 1, "")
	require.NoError(t, err)
	raw, err := json.Marshal(list)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "nodes")
	require.NotContains(t, string(raw), "PRIVATE_RUNTIME")
	require.Len(t, list.Workflows, 1)
	second, _, err := s.Create(ctx, a, models.CreateWorkspaceWorkflowRequest{Name: "second", EnvironmentID: env.Hex(), Namespace: "other"}, uuid.NewString(), 0)
	require.NoError(t, err)
	list, err = s.List(ctx, a, 1, "")
	require.NoError(t, err)
	require.True(t, list.PageInfo.HasMore)
	require.NotNil(t, list.PageInfo.NextCursor)
	_, err = s.List(ctx, viewer, 1, *list.PageInfo.NextCursor)
	require.ErrorIs(t, err, ErrWorkflowInvalid)
	_, err = s.List(ctx, a, 2, *list.PageInfo.NextCursor)
	require.ErrorIs(t, err, ErrWorkflowInvalid)
	_, err = s.List(ctx, a, 1, *list.PageInfo.NextCursor+"bad")
	require.ErrorIs(t, err, ErrWorkflowInvalid)
	_, err = s.Workflows.UpdateOne(ctx, bson.M{"_id": second.ID}, bson.M{"$set": bson.M{"workspace_versions.0.namespace": "foreign"}})
	require.NoError(t, err)
	_, err = s.Get(ctx, a, second.ID)
	require.ErrorIs(t, err, ErrWorkflowUnavailable)
	_, err = s.History(ctx, a, second.ID)
	require.ErrorIs(t, err, ErrWorkflowUnavailable)
	_, _, _, err = s.VersionMutation(ctx, a, second.ID, 1, models.WorkspaceWorkflowVersionRequest{}, uuid.NewString(), 1, "restore")
	require.ErrorIs(t, err, ErrWorkflowUnavailable)
	list, err = s.List(ctx, restricted, 50, "")
	require.NoError(t, err)
	require.Len(t, list.Workflows, 1)
	// Existing personal documents can be previewed only through a server-side
	// metadata projection, and are replaced with explicitly fresh intent.
	now := time.Now().UTC().Truncate(time.Millisecond)
	legacy := primitive.NewObjectID()
	old := bson.M{"_id": legacy, "owner_id": a.u, "created_at": now, "updated_at": now, "name": "PRIVATE_LEGACY_NAME", "nodes": bson.A{bson.M{"raw": "PRIVATE_LEGACY_GRAPH"}}, "run_count": 19, "cluster_id": "FOREIGN_CLUSTER"}
	_, err = s.Workflows.InsertOne(ctx, old)
	require.NoError(t, err)
	preview, err := s.Legacy(ctx, a, 20, "")
	require.NoError(t, err)
	encoded, _ := json.Marshal(preview)
	require.NotContains(t, string(encoded), "PRIVATE_LEGACY")
	require.NotContains(t, string(encoded), "nodes")
	require.Len(t, preview.Workflows, 1)
	migrate := models.MigrateWorkspaceWorkflowRequest{WorkflowID: legacy.Hex(), Name: "fresh", EnvironmentID: env.Hex(), Namespace: "allowed", Nodes: []models.WorkflowNode{}, Edges: []models.WorkflowEdge{}}
	migrationKey := uuid.NewString()
	fresh, _, err := s.Migrate(ctx, a, migrate, migrationKey, 0)
	require.NoError(t, err)
	require.Equal(t, legacy, fresh.ID)
	require.Equal(t, 1, fresh.CurrentVersion)
	rawDoc, err := s.Workflows.FindOne(ctx, bson.M{"_id": legacy}).Raw()
	require.NoError(t, err)
	require.NotContains(t, string(rawDoc), "PRIVATE_LEGACY")
	require.NotContains(t, string(rawDoc), "cluster_id")
	require.NotContains(t, string(rawDoc), "run_count")
	_, replay, err = s.Migrate(ctx, a, migrate, migrationKey, 0)
	require.NoError(t, err)
	require.True(t, replay)
	assigned := primitive.NewObjectID()
	old["_id"], old["workspace_id"] = assigned, a.w
	_, err = s.Workflows.InsertOne(ctx, old)
	require.NoError(t, err)
	migrate.WorkflowID = assigned.Hex()
	_, _, err = s.Migrate(ctx, b, migrate, uuid.NewString(), 0)
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	for _, field := range []string{"legacy_operation_id", "legacy_read_leases", "migration_pending", "running_child", "foreign_child"} {
		id := primitive.NewObjectID()
		doc := bson.M{"_id": id, "owner_id": a.u, "created_at": now, "updated_at": now, "nodes": bson.A{"SECRET"}}
		switch field {
		case "legacy_operation_id":
			doc[field] = primitive.NewObjectID()
		case "legacy_read_leases":
			doc[field] = bson.A{primitive.NewObjectID()}
		case "migration_pending":
			doc[field] = true
		}
		_, err = s.Workflows.InsertOne(ctx, doc)
		require.NoError(t, err)
		if field == "running_child" {
			_, err = s.Runs.InsertOne(ctx, bson.M{"workflow_id": id, "status": "running"})
			require.NoError(t, err)
		}
		if field == "foreign_child" {
			_, err = s.Versions.InsertOne(ctx, bson.M{"workflow_id": id, "workspace_id": b.w})
			require.NoError(t, err)
		}
		migrate.WorkflowID = id.Hex()
		_, _, err = s.Migrate(ctx, a, migrate, uuid.NewString(), 0)
		require.ErrorIs(t, err, ErrWorkflowMigrationConflict, field)
		_, _, err = s.ArchiveLegacy(ctx, a, id, uuid.NewString(), 0)
		require.ErrorIs(t, err, ErrWorkflowMigrationConflict, field)
		after, er := s.Workflows.FindOne(ctx, bson.M{"_id": id}).Raw()
		require.NoError(t, er)
		require.Contains(t, string(after), "SECRET")
	}
	// Legacy archives retain permanent receipts and omit any old TTL field.
	_, err = s.Workflows.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "deleted_at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(1)})
	require.NoError(t, err)
	archiveKey := uuid.NewString()
	archived, replay, err := s.ArchiveLegacy(ctx, a, assigned, archiveKey, 0)
	require.NoError(t, err)
	require.False(t, replay)
	require.Equal(t, "archived", archived.Status)
	_, replay, err = s.ArchiveLegacy(ctx, a, assigned, archiveKey, 0)
	require.NoError(t, err)
	require.True(t, replay)
	archRaw, err := s.Workflows.FindOne(ctx, bson.M{"_id": assigned}).Raw()
	require.NoError(t, err)
	require.NotContains(t, string(archRaw), "deleted_at")
	require.NotContains(t, string(archRaw), "PRIVATE_LEGACY")
	// Last receipt is reserved for a terminal archive, including after restart.
	row, err := s.find(ctx, a.w, created.ID, nil)
	require.NoError(t, err)
	for row.Revision < 511 {
		r := models.WorkspaceWorkflowReceipt{Key: importHash(uuid.NewString()), Digest: strings.Repeat("a", 64), ActorID: a.u, Operation: "update"}
		require.NoError(t, workflowNext(&row, r, false))
	}
	_, err = s.Workflows.ReplaceOne(ctx, bson.M{"_id": row.ID}, row)
	require.NoError(t, err)
	name := "quota blocked"
	_, _, err = s.Update(ctx, a, row.ID, models.UpdateWorkspaceWorkflowRequest{Name: &name}, uuid.NewString(), 511, false)
	require.ErrorIs(t, err, ErrWorkflowSizeLimit)
	terminalKey := uuid.NewString()
	terminal, _, err := s.Update(ctx, a, row.ID, models.UpdateWorkspaceWorkflowRequest{}, terminalKey, 511, true)
	require.NoError(t, err)
	require.EqualValues(t, 512, terminal.Revision)
	require.False(t, terminal.CanEdit)
	_, replay, err = NewWorkspaceWorkflowService().Update(ctx, a, row.ID, models.UpdateWorkspaceWorkflowRequest{}, terminalKey, 511, true)
	require.NoError(t, err)
	require.True(t, replay)
	// Retired leases never allocate or clear a stored old lease.
	_, err = AcquireLegacyWorkflowRead(ctx, legacy, a.u)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	_, err = AcquireLegacyWorkflowOperation(ctx, legacy, a.u)
	require.ErrorIs(t, err, ErrLegacyWorkflowRetired)
	t.Run("BSON capacity reserves a minimal terminal archive", func(t *testing.T) {
		id := primitive.NewObjectID()
		r, er := workflowOperation(a, uuid.NewString(), "create", id, 0, struct{}{})
		require.NoError(t, er)
		large := newWorkspaceWorkflow(a, id, env, "allowed", "capacity fixture", "", []models.WorkflowNode{}, []models.WorkflowEdge{}, r)
		configuration := map[string]any{}
		for i := 0; i < 128; i++ {
			configuration[fmt.Sprintf("key-%03d", i)] = strings.Repeat("x", 8192)
		}
		large.Nodes = []models.WorkflowNode{{ID: "config", Type: "configmap", Data: map[string]any{"namespace": "allowed", "data": configuration}}}
		historical, _, er := NormalizeWorkspaceWorkflowGraph(large.Nodes, nil, "allowed")
		require.NoError(t, er)
		for i := 2; i <= 12; i++ {
			v := large.Versions[0]
			v.ID, v.Version, v.Nodes = primitive.NewObjectID(), i, historical
			large.Versions = append(large.Versions, v)
			large.CurrentVersion = i
			r := models.WorkspaceWorkflowReceipt{Key: importHash(uuid.NewString()), Digest: strings.Repeat("a", 64), ActorID: a.u, Operation: "snapshot", Version: i}
			require.NoError(t, workflowNext(&large, r, false))
		}
		for large.Revision < 511 {
			r := models.WorkspaceWorkflowReceipt{Key: importHash(uuid.NewString()), Digest: strings.Repeat("b", 64), ActorID: a.u, Operation: "update"}
			require.NoError(t, workflowNext(&large, r, false))
		}
		target := workflowBSONBudget - workflowArchiveHeadroom
		// Remove whole bounded values until a final bounded padding string can
		// place the document at the exact usable BSON capacity.
		configuration["padding"] = ""
		for i := 127; ; i-- {
			encoded, er := bson.Marshal(large)
			require.NoError(t, er)
			if len(encoded) <= target {
				break
			}
			delete(configuration, fmt.Sprintf("key-%03d", i))
		}
		before, er := bson.Marshal(large)
		require.NoError(t, er)
		if target-len(before) > 8192 {
			configuration["padding"] = strings.Repeat("x", 4096)
			configuration["padding2"] = ""
			before, er = bson.Marshal(large)
			require.NoError(t, er)
			configuration["padding2"] = strings.Repeat("x", target-len(before))
		} else {
			configuration["padding"] = strings.Repeat("x", target-len(before))
		}
		require.LessOrEqual(t, len(configuration["padding"].(string)), 8192)
		encoded, er := bson.Marshal(large)
		require.NoError(t, er)
		require.Equal(t, target, len(encoded))
		require.NoError(t, validWorkspaceWorkflow(large))
		overflow := large
		overflow.Description = "x"
		require.ErrorIs(t, workflowBudget(overflow), ErrWorkflowSizeLimit)
		_, er = s.Workflows.InsertOne(ctx, large)
		require.NoError(t, er)
		_, _, _, er = s.VersionMutation(ctx, a, id, 0, models.WorkspaceWorkflowVersionRequest{}, uuid.NewString(), large.Revision, "snapshot")
		require.ErrorIs(t, er, ErrWorkflowSizeLimit)
		terminal, _, er := s.Update(ctx, a, id, models.UpdateWorkspaceWorkflowRequest{}, uuid.NewString(), large.Revision, true)
		require.NoError(t, er)
		require.Equal(t, models.WorkflowStatusArchived, terminal.Status)
		require.EqualValues(t, 512, terminal.Revision)
		stored, er := s.Workflows.FindOne(ctx, bson.M{"_id": id}).Raw()
		require.NoError(t, er)
		require.LessOrEqual(t, len(stored), workflowBSONBudget)
	})
}

func TestWorkspaceWorkflowPositiveGraph(t *testing.T) {
	node := func(kind string, data map[string]any) models.WorkflowNode {
		data["namespace"] = "allowed"
		return models.WorkflowNode{ID: "node", Type: kind, Data: data}
	}
	for _, kind := range []string{"deployment", "service", "ingress", "configmap", "secret", "persistentvolumeclaim", "statefulset", "job", "cronjob", "daemonset", "hpa", "networkpolicy"} {
		_, _, err := NormalizeWorkspaceWorkflowGraph([]models.WorkflowNode{node(kind, map[string]any{})}, nil, "allowed")
		require.NoError(t, err, kind)
	}
	for _, data := range []map[string]any{{"env": map[string]any{"PASSWORD": "private"}}, {"manifest": "raw"}, {"credentials": "raw"}, {"values": map[string]any{"key": "private"}}} {
		_, _, err := NormalizeWorkspaceWorkflowGraph([]models.WorkflowNode{node("deployment", data)}, nil, "allowed")
		require.ErrorIs(t, err, ErrWorkflowInvalid)
	}
	_, _, err := NormalizeWorkspaceWorkflowGraph([]models.WorkflowNode{node("plugin", map[string]any{})}, nil, "allowed")
	require.ErrorIs(t, err, ErrWorkflowInvalid)
	good := []models.WorkflowNode{node("service", map[string]any{"annotations": map[string]any{"_linkedWorkload": "authored"}, "labels": map[string]any{"_status": "authored"}, "_linkedDeployment": "runtime"})}
	clean, _, err := NormalizeWorkspaceWorkflowGraph(good, nil, "allowed")
	require.NoError(t, err)
	require.NotContains(t, clean[0].Data, "_linkedDeployment")
	require.Equal(t, "authored", clean[0].Data["annotations"].(map[string]any)["_linkedWorkload"])
	raw, err := json.Marshal(models.WorkspaceWorkflowDocument{Receipts: []models.WorkspaceWorkflowReceipt{{Key: "private"}}})
	require.NoError(t, err)
	require.JSONEq(t, "{}", string(raw))
}
