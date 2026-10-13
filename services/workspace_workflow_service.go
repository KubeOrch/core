package services

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var ErrWorkflowConflict = errors.New("workflow changed; reload and retry")
var ErrWorkflowMigrationConflict = errors.New("workflow migration is quarantined; retry the same explicit target after resolving conflicting children")
var ErrWorkflowSizeLimit = errors.New("workflow and version history exceed the 12 MiB storage budget; reduce the graph or history before retrying")

const workflowBSONBudget = 12 << 20

func workflowDocumentBudget(w *models.Workflow, fields bson.M, snapshot *models.WorkflowVersionDoc) error {
	encoded, err := bson.Marshal(w)
	if err != nil {
		return err
	}
	var document bson.M
	if err := bson.Unmarshal(encoded, &document); err != nil {
		return err
	}
	for key, value := range fields {
		document[key] = value
	}
	if snapshot != nil {
		history := append(append([]models.WorkflowVersionDoc{}, w.WorkspaceVersions...), *snapshot)
		document["workspace_versions"] = history
	}
	encoded, err = bson.Marshal(document)
	if err != nil {
		return err
	}
	if len(encoded) > workflowBSONBudget {
		return ErrWorkflowSizeLimit
	}
	return nil
}

// LegacyWorkflowFilter fences assigned and quarantined objects from every
// Community consumer. It is also used for legacy version/run collection filters.
func LegacyWorkflowFilter(filter bson.M) bson.M {
	filter["workspace_id"] = bson.M{"$in": bson.A{nil, primitive.NilObjectID}}
	return filter
}

// AcquireLegacyWorkflowOperation serializes cluster operations against explicit
// migration. There is deliberately no time-based expiry: an expired timer cannot
// prove a former process stopped applying to Kubernetes. A crashed operation
// requires operator reconciliation before its lease can be cleared.
func AcquireLegacyWorkflowOperation(ctx context.Context, id, user primitive.ObjectID) (func(), error) {
	lease := primitive.NewObjectID()
	filter := LegacyWorkflowFilter(bson.M{"_id": id, "owner_id": user, "deleted_at": nil, "legacy_operation_id": bson.M{"$in": bson.A{nil, primitive.NilObjectID}}})
	result, err := database.WorkflowColl.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"legacy_operation_id": lease}})
	if err != nil {
		return nil, err
	}
	if result.MatchedCount != 1 {
		return nil, ErrWorkflowConflict
	}
	return func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = database.WorkflowColl.UpdateOne(releaseCtx, LegacyWorkflowFilter(bson.M{"_id": id, "legacy_operation_id": lease}), bson.M{"$unset": bson.M{"legacy_operation_id": ""}})
	}, nil
}

// Read leases coexist with a run and fence migration while legacy SSE or
// diagnostics still observe resources. The owner must close streams first.
func AcquireLegacyWorkflowRead(ctx context.Context, id, user primitive.ObjectID) (func(), error) {
	lease := primitive.NewObjectID()
	filter := LegacyWorkflowFilter(bson.M{"_id": id, "owner_id": user, "deleted_at": nil})
	result, err := database.WorkflowColl.UpdateOne(ctx, filter, bson.M{"$push": bson.M{"legacy_read_leases": lease}})
	if err != nil {
		return nil, err
	}
	if result.MatchedCount != 1 {
		return nil, ErrWorkflowConflict
	}
	return func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = database.WorkflowColl.UpdateOne(releaseCtx, LegacyWorkflowFilter(bson.M{"_id": id}), bson.M{"$pull": bson.M{"legacy_read_leases": lease}})
	}, nil
}

type WorkspaceWorkflowService struct {
	Workflows *mongo.Collection
	Versions  *mongo.Collection
	Runs      *mongo.Collection
}

func NewWorkspaceWorkflowService() *WorkspaceWorkflowService {
	return &WorkspaceWorkflowService{database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl}
}

func scopedWorkflowFilter(workspace, id primitive.ObjectID) bson.M {
	return bson.M{"_id": id, "workspace_id": workspace, "deleted_at": nil, "migration_pending": bson.M{"$ne": true}}
}

func workflowRevisionFilter(workspace, id primitive.ObjectID, w *models.Workflow) bson.M {
	filter := scopedWorkflowFilter(workspace, id)
	if w.StorageRevision == 0 {
		filter["storage_revision"] = bson.M{"$in": bson.A{nil, int64(0)}}
	} else {
		filter["storage_revision"] = w.StorageRevision
	}
	return filter
}

func (s *WorkspaceWorkflowService) Get(ctx context.Context, workspace, id primitive.ObjectID) (*models.Workflow, error) {
	var w models.Workflow
	err := s.Workflows.FindOne(ctx, scopedWorkflowFilter(workspace, id)).Decode(&w)
	return &w, err
}

func (s *WorkspaceWorkflowService) List(ctx context.Context, workspace primitive.ObjectID) ([]models.Workflow, error) {
	filter := bson.M{"workspace_id": workspace, "deleted_at": nil, "migration_pending": bson.M{"$ne": true}}
	cur, err := s.Workflows.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "updated_at", Value: -1}}))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	items := []models.Workflow{}
	err = cur.All(ctx, &items)
	return items, err
}

func (s *WorkspaceWorkflowService) Create(ctx context.Context, workspace, user primitive.ObjectID, w *models.Workflow) error {
	if workspace.IsZero() || user.IsZero() || w.ClusterID != "" {
		return errors.New("workspace cluster binding is unavailable")
	}
	now := time.Now().UTC()
	w.ID, w.WorkspaceID, w.OwnerID = primitive.NewObjectID(), workspace, user
	w.StorageRevision = 1
	w.CreatedAt, w.UpdatedAt, w.Status, w.CurrentVersion = now, now, models.WorkflowStatusDraft, 1
	if w.Nodes == nil {
		w.Nodes = []models.WorkflowNode{}
	}
	if w.Edges == nil {
		w.Edges = []models.WorkflowEdge{}
	}
	w.Tags, w.Versions = []string{}, []models.WorkflowVersion{}
	w.WorkspaceVersions = []models.WorkflowVersionDoc{{ID: primitive.NewObjectID(), WorkspaceID: workspace, WorkflowID: w.ID, Version: 1, Nodes: w.Nodes, Edges: w.Edges, Description: "Initial version", CreatedAt: now, CreatedBy: user}}
	if err := workflowDocumentBudget(w, nil, nil); err != nil {
		return err
	}
	_, err := s.Workflows.InsertOne(ctx, w)
	return err
}

func (s *WorkspaceWorkflowService) Update(ctx context.Context, workspace, id primitive.ObjectID, fields bson.M) (*models.Workflow, error) {
	current, err := s.Get(ctx, workspace, id)
	if err != nil {
		return nil, err
	}
	fields["updated_at"] = time.Now().UTC()
	if err := workflowDocumentBudget(current, fields, nil); err != nil {
		return nil, err
	}
	var w models.Workflow
	filter := workflowRevisionFilter(workspace, id, current)
	err = s.Workflows.FindOneAndUpdate(ctx, filter, bson.M{"$set": fields, "$inc": bson.M{"storage_revision": 1}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&w)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrWorkflowConflict
	}
	return &w, err
}

func (s *WorkspaceWorkflowService) RunsFor(ctx context.Context, workspace, id primitive.ObjectID, limit int64) ([]models.WorkflowRun, error) {
	if _, err := s.Get(ctx, workspace, id); err != nil {
		return nil, err
	}
	cur, err := s.Runs.Find(ctx, bson.M{"workspace_id": workspace, "workflow_id": id}, options.Find().SetSort(bson.D{{Key: "started_at", Value: -1}}).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	items := []models.WorkflowRun{}
	err = cur.All(ctx, &items)
	return items, err
}

func workspaceVersion(w *models.Workflow, number int) (*models.WorkflowVersionDoc, error) {
	for i := range w.WorkspaceVersions {
		v := &w.WorkspaceVersions[i]
		if v.Version == number && v.WorkspaceID == w.WorkspaceID && v.WorkflowID == w.ID {
			return v, nil
		}
	}
	return nil, mongo.ErrNoDocuments
}

// Versions are embedded under the scoped parent so snapshot creation/restore
// and the version counter commit in one Mongo document, including standalone
// Community databases. A bounded history prevents unbounded document growth.
func (s *WorkspaceWorkflowService) Snapshot(ctx context.Context, workspace, id, user primitive.ObjectID, meta models.WorkflowVersionDoc, restore *int) (*models.WorkflowVersionDoc, *models.Workflow, error) {
	w, err := s.Get(ctx, workspace, id)
	if err != nil {
		return nil, nil, err
	}
	if len(w.WorkspaceVersions) >= 100 {
		return nil, nil, ErrWorkflowSizeLimit
	}
	nodes, edges := w.Nodes, w.Edges
	if restore != nil {
		source, err := workspaceVersion(w, *restore)
		if err != nil {
			return nil, nil, err
		}
		nodes, edges = source.Nodes, source.Edges
		meta.Description = fmt.Sprintf("Restored from version %d", *restore)
	}
	v := models.WorkflowVersionDoc{ID: primitive.NewObjectID(), WorkspaceID: workspace, WorkflowID: id, Version: w.CurrentVersion + 1, Nodes: nodes, Edges: edges, Name: meta.Name, Tag: meta.Tag, Description: meta.Description, CreatedAt: time.Now().UTC(), CreatedBy: user, RestoredFrom: restore}
	filter := workflowRevisionFilter(workspace, id, w)
	filter["current_version"] = w.CurrentVersion
	fields := bson.M{"current_version": v.Version, "updated_at": v.CreatedAt}
	if restore != nil {
		fields["nodes"], fields["edges"] = nodes, edges
	}
	if err := workflowDocumentBudget(w, fields, &v); err != nil {
		return nil, nil, err
	}
	err = s.Workflows.FindOneAndUpdate(ctx, filter, bson.M{"$set": fields, "$push": bson.M{"workspace_versions": v}, "$inc": bson.M{"storage_revision": 1}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(w)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil, ErrWorkflowConflict
	}
	return &v, w, err
}

func (s *WorkspaceWorkflowService) VersionMetadata(ctx context.Context, workspace, id primitive.ObjectID, number int, fields bson.M) (*models.WorkflowVersionDoc, error) {
	w, err := s.Get(ctx, workspace, id)
	if err != nil {
		return nil, err
	}
	if _, err := workspaceVersion(w, number); err != nil {
		return nil, err
	}
	preview := *w
	preview.WorkspaceVersions = append([]models.WorkflowVersionDoc{}, w.WorkspaceVersions...)
	v, _ := workspaceVersion(&preview, number)
	for key, value := range fields {
		switch key {
		case "name":
			v.Name = value.(string)
		case "tag":
			v.Tag = value.(string)
		case "description":
			v.Description = value.(string)
		}
	}
	if err := workflowDocumentBudget(&preview, nil, nil); err != nil {
		return nil, err
	}
	set := bson.M{"updated_at": time.Now().UTC()}
	for key, value := range fields {
		set["workspace_versions.$."+key] = value
	}
	filter := workflowRevisionFilter(workspace, id, w)
	filter["workspace_versions"] = bson.M{"$elemMatch": bson.M{"version": number, "workspace_id": workspace, "workflow_id": id}}
	err = s.Workflows.FindOneAndUpdate(ctx, filter, bson.M{"$set": set, "$inc": bson.M{"storage_revision": 1}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(w)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrWorkflowConflict
	}
	if err != nil {
		return nil, err
	}
	return workspaceVersion(w, number)
}

// Migrate uses a durable visibility fence instead of a multi-document
// transaction: assigned+pending parents are hidden from both API families.
// A crash is recoverable only by the same legacy owner and explicit workspace.
// Child errors never publish a partially migrated parent or undo ownership.
func (s *WorkspaceWorkflowService) Migrate(ctx context.Context, workspace, id, user primitive.ObjectID) (*models.Workflow, error) {
	var w models.Workflow
	filter := bson.M{"_id": id, "owner_id": user, "deleted_at": nil, "$or": bson.A{bson.M{"workspace_id": bson.M{"$in": bson.A{nil, primitive.NilObjectID}}}, bson.M{"workspace_id": workspace}}}
	if err := s.Workflows.FindOne(ctx, filter).Decode(&w); err != nil {
		return nil, err
	}
	if w.WorkspaceID == workspace && !w.MigrationPending {
		return s.Get(ctx, workspace, id)
	}
	for _, coll := range []*mongo.Collection{s.Versions, s.Runs} {
		count, err := coll.CountDocuments(ctx, bson.M{"workflow_id": id, "workspace_id": bson.M{"$nin": bson.A{nil, primitive.NilObjectID, workspace}}})
		if err != nil {
			return nil, err
		}
		if count > 0 {
			return nil, ErrWorkflowMigrationConflict
		}
	}
	if w.WorkspaceID.IsZero() {
		active, err := s.Runs.CountDocuments(ctx, bson.M{"workflow_id": id, "status": models.WorkflowRunStatusRunning})
		if err != nil {
			return nil, err
		}
		if active > 0 {
			return nil, ErrWorkflowConflict
		}
		// Check the complete prospective BSON before claiming ownership. A too
		// large legacy history stays Community data instead of becoming pending.
		cur, err := s.Versions.Find(ctx, bson.M{"workflow_id": id}, options.Find().SetLimit(101))
		if err != nil {
			return nil, err
		}
		var oldVersions []models.WorkflowVersionDoc
		err = cur.All(ctx, &oldVersions)
		_ = cur.Close(ctx)
		if len(oldVersions) > 100 {
			return nil, ErrWorkflowSizeLimit
		}
		if err != nil {
			return nil, err
		}
		preview := map[int]models.WorkflowVersionDoc{}
		for _, v := range w.Versions {
			preview[v.Version] = models.WorkflowVersionDoc{WorkspaceID: workspace, WorkflowID: id, Version: v.Version, Nodes: v.Nodes, Edges: v.Edges, Description: v.Description, CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt}
		}
		for _, v := range oldVersions {
			v.WorkspaceID = workspace
			preview[v.Version] = v
		}
		history := make([]models.WorkflowVersionDoc, 0, len(preview))
		for _, v := range preview {
			history = append(history, v)
		}
		if len(history) > 100 {
			return nil, ErrWorkflowSizeLimit
		}
		if err := workflowDocumentBudget(&w, bson.M{"workspace_id": workspace, "migration_pending": true, "migration_cluster_id": w.ClusterID, "cluster_id": "", "workspace_versions": history, "versions": []models.WorkflowVersion{}}, nil); err != nil {
			return nil, err
		}
	}
	if w.WorkspaceID.IsZero() {
		claim := LegacyWorkflowFilter(bson.M{"_id": id, "owner_id": user, "deleted_at": nil, "updated_at": w.UpdatedAt, "legacy_operation_id": bson.M{"$in": bson.A{nil, primitive.NilObjectID}}, "legacy_read_leases.0": bson.M{"$exists": false}})
		err := s.Workflows.FindOneAndUpdate(ctx, claim, bson.M{"$set": bson.M{"workspace_id": workspace, "migration_pending": true, "migration_cluster_id": w.ClusterID, "cluster_id": ""}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&w)
		if err != nil {
			return nil, ErrWorkflowConflict
		}
	}
	GetResourceWatcherManager().StopWorkflowWatchers(id)
	for _, coll := range []*mongo.Collection{s.Versions, s.Runs} {
		_, err := coll.UpdateMany(ctx, LegacyWorkflowFilter(bson.M{"workflow_id": id}), bson.M{"$set": bson.M{"workspace_id": workspace}})
		if err != nil {
			return nil, err
		}
	}
	versions := map[int]models.WorkflowVersionDoc{}
	for _, old := range w.Versions {
		versions[old.Version] = models.WorkflowVersionDoc{ID: primitive.NewObjectID(), WorkspaceID: workspace, WorkflowID: id, Version: old.Version, Nodes: old.Nodes, Edges: old.Edges, Description: old.Description, CreatedBy: old.CreatedBy, CreatedAt: old.CreatedAt, IsAutomatic: true}
	}
	cur, err := s.Versions.Find(ctx, bson.M{"workflow_id": id, "workspace_id": workspace}, options.Find().SetLimit(101))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var separate []models.WorkflowVersionDoc
	if err := cur.All(ctx, &separate); err != nil {
		return nil, err
	}
	if len(separate) > 100 {
		return nil, ErrWorkflowSizeLimit
	}
	for _, v := range separate {
		versions[v.Version] = v
	}
	if len(versions) > 100 {
		return nil, ErrWorkflowMigrationConflict
	}
	history := make([]models.WorkflowVersionDoc, 0, len(versions))
	current := w.CurrentVersion
	for _, v := range versions {
		history = append(history, v)
		if v.Version > current {
			current = v.Version
		}
	}
	sort.Slice(history, func(i, j int) bool { return history[i].Version < history[j].Version })
	if err := workflowDocumentBudget(&w, bson.M{"workspace_versions": history, "versions": []models.WorkflowVersion{}, "current_version": current}, nil); err != nil {
		return nil, err
	}
	finish := bson.M{"_id": id, "owner_id": user, "workspace_id": workspace, "migration_pending": true, "deleted_at": nil}
	err = s.Workflows.FindOneAndUpdate(ctx, finish, bson.M{"$set": bson.M{"workspace_versions": history, "versions": []models.WorkflowVersion{}, "current_version": current, "migration_pending": false, "storage_revision": int64(1), "updated_at": time.Now().UTC()}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&w)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return s.Get(ctx, workspace, id)
	}
	return &w, err
}
