package services

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/utils/config"
	"github.com/golang-jwt/jwt/v5"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"time"
)

type workflowCursor struct {
	Purpose string `json:"purpose"`
	Binding string `json:"binding"`
	After   string `json:"after"`
	jwt.RegisteredClaims
}

func workflowCursorBinding(a ImportAccess, m models.Membership, limit int, legacy bool) string {
	return importHash(struct {
		W, U, M, Role string
		Revision      int64
		Scope         *models.ResourceAccessScope
		Limit         int
		Legacy        bool
	}{a.WorkspaceID().Hex(), a.UserID().Hex(), m.ID.Hex(), string(m.Role), m.AccessScopeRevision, m.AccessScope, limit, legacy})
}
func workflowPageAfter(a ImportAccess, m models.Membership, limit int, legacy bool, cursor string) (primitive.ObjectID, error) {
	if limit < 1 || limit > 50 || len(cursor) > 2048 {
		return primitive.NilObjectID, ErrWorkflowInvalid
	}
	if cursor == "" {
		return primitive.NilObjectID, nil
	}
	if config.GetJWTSecret() == "" {
		return primitive.NilObjectID, ErrWorkflowUnavailable
	}
	claims := &workflowCursor{}
	token, err := jwt.ParseWithClaims(cursor, claims, func(token *jwt.Token) (any, error) { return []byte(config.GetJWTSecret()), nil }, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithExpirationRequired())
	if err != nil || !token.Valid || claims.Purpose != "workspace-workflow-page-v2" || claims.Binding != workflowCursorBinding(a, m, limit, legacy) || claims.ExpiresAt == nil || claims.IssuedAt == nil || claims.ExpiresAt.Sub(claims.IssuedAt.Time) > 5*time.Minute {
		return primitive.NilObjectID, ErrWorkflowInvalid
	}
	id, err := primitive.ObjectIDFromHex(claims.After)
	if err != nil || id.IsZero() || id.Hex() != claims.After {
		return primitive.NilObjectID, ErrWorkflowInvalid
	}
	return id, nil
}
func workflowPage(a ImportAccess, m models.Membership, limit int, legacy bool, last primitive.ObjectID) (models.PageInfo, error) {
	if config.GetJWTSecret() == "" {
		return models.PageInfo{}, ErrWorkflowUnavailable
	}
	now := time.Now().UTC()
	claims := workflowCursor{Purpose: "workspace-workflow-page-v2", Binding: workflowCursorBinding(a, m, limit, legacy), After: last.Hex(), RegisteredClaims: jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute))}}
	next, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(config.GetJWTSecret()))
	return models.PageInfo{HasMore: true, NextCursor: &next}, err
}
func workflowAfter(f bson.M, after primitive.ObjectID) bson.M {
	if after.IsZero() {
		return f
	}
	return bson.M{"$and": bson.A{f, bson.M{"_id": bson.M{"$lt": after}}}}
}
func (s *WorkspaceWorkflowService) List(ctx context.Context, a ImportAccess, limit int, cursor string) (out models.WorkspaceWorkflowList, outcome error) {
	out.Workflows = []models.WorkspaceWorkflowMetadata{}
	ctx, m, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return out, err
	}
	defer func() { finish(outcome) }()
	after, err := workflowPageAfter(a, m, limit, false, cursor)
	if err != nil {
		return out, err
	}
	// The cursor holds identifiers only. Decode and discard each bounded full
	// document before the next one; never materialize 50 entire graph histories.
	c, err := s.Workflows.Find(ctx, workflowAfter(workflowFilter(a.WorkspaceID(), primitive.NilObjectID, m.AccessScope), after), options.Find().SetProjection(bson.M{"_id": 1}).SetSort(bson.D{{Key: "_id", Value: -1}}).SetLimit(int64(limit+1)).SetBatchSize(1))
	if err != nil {
		return out, err
	}
	defer func() { _ = c.Close(ctx) }()
	ids := []primitive.ObjectID{}
	for c.Next(ctx) {
		var v struct {
			ID primitive.ObjectID `bson:"_id"`
		}
		if err = c.Decode(&v); err != nil {
			return out, err
		}
		ids = append(ids, v.ID)
	}
	if err = c.Err(); err != nil {
		return out, err
	}
	hasMore := len(ids) > limit
	for i, id := range ids {
		row, er := s.find(ctx, a.WorkspaceID(), id, m.AccessScope)
		if er != nil {
			return out, er
		}
		if er = s.permitted(ctx, a, m, row); er != nil {
			return out, er
		}
		if i < limit {
			out.Workflows = append(out.Workflows, workflowMetadata(row, a))
		}
	}
	if hasMore {
		out.PageInfo, err = workflowPage(a, m, limit, false, ids[limit-1])
		if err != nil {
			return out, err
		}
	}
	_, err = s.authorize(ctx, a, false)
	return out, err
}
func legacyWorkflowFilter(w, user, id primitive.ObjectID) bson.M {
	f := bson.M{"owner_id": user, "schema_version": bson.M{"$ne": 2}, "deleted_at": nil, "$and": bson.A{
		bson.M{"$or": bson.A{bson.M{"workspace_id": bson.M{"$in": bson.A{nil, primitive.NilObjectID}}}, bson.M{"workspace_id": w}}},
		bson.M{"$or": bson.A{bson.M{"workflow_archived_at": nil}, bson.M{"workflow_archive_receipt.workspace_id": w}}},
	}}
	if !id.IsZero() {
		f["_id"] = id
	}
	return f
}
func legacyWorkflowProjection() bson.M {
	return bson.M{"_id": 1, "owner_id": 1, "workspace_id": 1, "created_at": 1, "updated_at": 1, "workflow_legacy_revision": 1, "workflow_archived_at": 1, "workflow_archive_receipt": 1, "migration_pending": 1, "legacy_operation_id": 1, "legacy_read_leases": bson.M{"$slice": 1}}
}
func (s *WorkspaceWorkflowService) legacyFind(ctx context.Context, a ImportAccess, id primitive.ObjectID) (models.LegacyWorkflowMetadata, error) {
	var row models.LegacyWorkflowMetadata
	err := s.Workflows.FindOne(ctx, legacyWorkflowFilter(a.WorkspaceID(), a.UserID(), id), options.FindOne().SetProjection(legacyWorkflowProjection())).Decode(&row)
	if err != nil {
		return row, err
	}
	if err = s.legacyValidate(ctx, a, &row); err != nil {
		return row, err
	}
	return row, nil
}
func (s *WorkspaceWorkflowService) legacyValidate(ctx context.Context, a ImportAccess, row *models.LegacyWorkflowMetadata) error {
	if row.ID.IsZero() || row.OwnerID != a.UserID() || !row.WorkspaceID.IsZero() && row.WorkspaceID != a.WorkspaceID() || !validDirectDate(row.CreatedAt) || !validDirectDate(row.UpdatedAt) || row.UpdatedAt.Before(row.CreatedAt) || row.Revision < 0 || row.Revision > 1 {
		return ErrWorkflowUnavailable
	}
	if row.ArchivedAt != nil {
		if row.Revision != 1 || row.Receipt == nil || !row.ArchivedAt.Equal(row.UpdatedAt) || !validDirectDate(*row.ArchivedAt) || row.Receipt.WorkspaceID != a.WorkspaceID() || row.Receipt.ActorID != a.UserID() || row.Receipt.Operation != "legacy_archive" || len(row.Receipt.Key) != 64 || len(row.Receipt.Digest) != 64 || !buildCommit.MatchString(row.Receipt.Key) || !buildCommit.MatchString(row.Receipt.Digest) || row.Receipt.Revision != 1 || row.Receipt.Version != 0 || row.MigrationPending || !row.LegacyOperationID.IsZero() || len(row.ReadLeases) != 0 {
			return ErrWorkflowUnavailable
		}
		row.Status = "archived"
		return nil
	}
	if row.Revision != 0 || row.Receipt != nil {
		return ErrWorkflowUnavailable
	}
	row.Status = "unassigned"
	if !row.WorkspaceID.IsZero() {
		row.Status = "unattributed"
	}
	if row.MigrationPending || !row.LegacyOperationID.IsZero() || len(row.ReadLeases) > 0 {
		row.Status = "quarantined"
		return nil
	}
	blocked, err := s.legacyChildrenBlocked(ctx, a.WorkspaceID(), row.ID)
	if err != nil {
		return err
	}
	if blocked {
		row.Status = "quarantined"
	}
	return nil
}
func (s *WorkspaceWorkflowService) legacyChildrenBlocked(ctx context.Context, w, id primitive.ObjectID) (bool, error) {
	for _, coll := range []*mongo.Collection{s.Versions, s.Runs} {
		count, err := coll.CountDocuments(ctx, bson.M{"workflow_id": id, "workspace_id": bson.M{"$nin": bson.A{nil, primitive.NilObjectID, w}}}, options.Count().SetLimit(1))
		if err != nil {
			return false, err
		}
		if count > 0 {
			return true, nil
		}
	}
	count, err := s.Runs.CountDocuments(ctx, bson.M{"workflow_id": id, "status": models.WorkflowRunStatusRunning}, options.Count().SetLimit(1))
	return count > 0, err
}
func (s *WorkspaceWorkflowService) Legacy(ctx context.Context, a ImportAccess, limit int, cursor string) (out models.LegacyWorkflowList, outcome error) {
	out.Workflows = []models.LegacyWorkflowMetadata{}
	ctx, m, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return out, err
	}
	defer func() { finish(outcome) }()
	if m.AccessScope != nil || a.Restricted() {
		return out, ErrWorkflowAuthorization
	}
	after, err := workflowPageAfter(a, m, limit, true, cursor)
	if err != nil {
		return out, err
	}
	f := legacyWorkflowFilter(a.WorkspaceID(), a.UserID(), primitive.NilObjectID)
	f["workflow_archived_at"] = nil
	c, err := s.Workflows.Find(ctx, workflowAfter(f, after), options.Find().SetProjection(legacyWorkflowProjection()).SetSort(bson.D{{Key: "_id", Value: -1}}).SetLimit(int64(limit+1)).SetBatchSize(1))
	if err != nil {
		return out, err
	}
	defer func() { _ = c.Close(ctx) }()
	for c.Next(ctx) {
		var row models.LegacyWorkflowMetadata
		if err = c.Decode(&row); err != nil {
			return out, ErrWorkflowUnavailable
		}
		if err = s.legacyValidate(ctx, a, &row); err != nil {
			return out, err
		}
		out.Workflows = append(out.Workflows, row)
	}
	if err = c.Err(); err != nil {
		return out, err
	}
	if len(out.Workflows) > limit {
		out.Workflows = out.Workflows[:limit]
		out.PageInfo, err = workflowPage(a, m, limit, true, out.Workflows[limit-1].ID)
		if err != nil {
			return out, err
		}
	}
	_, err = s.authorize(ctx, a, false)
	return out, err
}
func legacyWorkflowCAS(a ImportAccess, row models.LegacyWorkflowMetadata) bson.M {
	f := legacyWorkflowFilter(a.WorkspaceID(), a.UserID(), row.ID)
	f["updated_at"] = row.UpdatedAt
	f["workflow_archived_at"] = nil
	f["workflow_legacy_revision"] = bson.M{"$in": bson.A{nil, int64(0)}}
	f["migration_pending"] = bson.M{"$ne": true}
	f["legacy_operation_id"] = bson.M{"$in": bson.A{nil, primitive.NilObjectID}}
	f["legacy_read_leases.0"] = bson.M{"$exists": false}
	return f
}
func (s *WorkspaceWorkflowService) Migrate(ctx context.Context, a ImportAccess, req models.MigrateWorkspaceWorkflowRequest, key string, expected int64) (out models.WorkspaceWorkflowResponse, replayed bool, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return out, false, err
	}
	defer func() { finish(outcome) }()
	if !m.Role.CanManageMembers() || m.AccessScope != nil || a.Restricted() {
		return out, false, ErrWorkflowAuthorization
	}
	id, err := primitive.ObjectIDFromHex(req.WorkflowID)
	if err != nil || id.IsZero() || id.Hex() != req.WorkflowID || expected != 0 {
		return out, false, ErrWorkflowInvalid
	}
	r, err := workflowOperation(a, key, "migrate", id, expected, req)
	if err != nil {
		return out, false, err
	}
	if old, er := s.find(ctx, a.WorkspaceID(), id, nil); er == nil {
		if old.OwnerID != a.UserID() {
			return out, false, mongo.ErrNoDocuments
		}
		if err = s.permitted(ctx, a, m, old); err != nil {
			return out, false, err
		}
		receipt, er := workflowReplay(old, r)
		if er != nil || receipt == nil {
			return out, false, ErrWorkflowConflict
		}
		return workflowResponse(old, a), true, nil
	} else if !errors.Is(er, mongo.ErrNoDocuments) {
		return out, false, er
	}
	legacy, err := s.legacyFind(ctx, a, id)
	if err != nil {
		return out, false, err
	}
	if legacy.Status == "quarantined" {
		return out, false, ErrWorkflowMigrationConflict
	}
	if legacy.Status == "archived" {
		return out, false, ErrWorkflowConflict
	}
	environment, err := primitive.ObjectIDFromHex(req.EnvironmentID)
	if err != nil || environment.IsZero() || environment.Hex() != req.EnvironmentID || !workflowText(req.Name, 200, true) || !workflowText(req.Description, 8192, false) || req.Nodes == nil || req.Edges == nil {
		return out, false, ErrWorkflowInvalid
	}
	nodes, edges, err := NormalizeWorkspaceWorkflowGraph(req.Nodes, req.Edges, req.Namespace)
	if err != nil {
		return out, false, err
	}
	row := newWorkspaceWorkflow(a, id, environment, req.Namespace, req.Name, req.Description, nodes, edges, r)
	if err = s.permitted(ctx, a, m, row); err != nil {
		return out, false, err
	}
	if err = validWorkspaceWorkflow(row); err != nil {
		return out, false, err
	}
	if err = s.quota(ctx, a.WorkspaceID(), legacy.WorkspaceID.IsZero()); err != nil {
		return out, false, err
	}
	res, err := s.Workflows.ReplaceOne(ctx, legacyWorkflowCAS(a, legacy), row)
	if err != nil {
		return out, false, err
	}
	if res.MatchedCount != 1 {
		return out, false, ErrWorkflowConflict
	}
	return workflowResponse(row, a), false, nil
}
func (s *WorkspaceWorkflowService) ArchiveLegacy(ctx context.Context, a ImportAccess, id primitive.ObjectID, key string, expected int64) (out models.LegacyWorkflowMetadata, replayed bool, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return out, false, err
	}
	defer func() { finish(outcome) }()
	if m.AccessScope != nil || a.Restricted() {
		return out, false, ErrWorkflowAuthorization
	}
	if expected != 0 {
		return out, false, ErrWorkflowInvalid
	}
	r, err := workflowOperation(a, key, "legacy_archive", id, expected, struct{}{})
	if err != nil {
		return out, false, err
	}
	row, err := s.legacyFind(ctx, a, id)
	if err != nil {
		return out, false, err
	}
	if row.Status == "archived" {
		if row.Receipt == nil || row.Receipt.Key != r.Key || row.Receipt.Digest != r.Digest {
			return out, false, ErrWorkflowConflict
		}
		return row, true, nil
	}
	if row.Status == "quarantined" {
		return out, false, ErrWorkflowMigrationConflict
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	r.Revision = 1
	out = models.LegacyWorkflowMetadata{ID: id, OwnerID: a.UserID(), WorkspaceID: row.WorkspaceID, CreatedAt: row.CreatedAt, UpdatedAt: now, Revision: 1, Status: "archived", ArchivedAt: &now, Receipt: &models.LegacyWorkflowReceipt{WorkspaceID: a.WorkspaceID(), WorkspaceWorkflowReceipt: r}}
	if now.Before(row.CreatedAt) {
		return out, false, ErrWorkflowUnavailable
	}
	res, err := s.Workflows.ReplaceOne(ctx, legacyWorkflowCAS(a, row), out)
	if err != nil {
		return out, false, err
	}
	if res.MatchedCount != 1 {
		return out, false, ErrWorkflowConflict
	}
	return out, false, nil
}
