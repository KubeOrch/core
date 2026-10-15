package services

import (
	"context"
	"errors"
	"fmt"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"time"
)

func (s *WorkspaceWorkflowService) Create(ctx context.Context, a ImportAccess, req models.CreateWorkspaceWorkflowRequest, key string, expected int64) (out models.WorkspaceWorkflowResponse, replayed bool, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return out, false, err
	}
	defer func() { finish(outcome) }()
	id := workflowNewID(a, key)
	r, err := workflowOperation(a, key, "create", id, expected, req)
	if err != nil || expected != 0 {
		return out, false, ErrWorkflowInvalid
	}
	if old, er := s.find(ctx, a.WorkspaceID(), id, m.AccessScope); er == nil {
		if err = s.permitted(ctx, a, m, old); err != nil {
			return out, false, err
		}
		receipt, err := workflowReplay(old, r)
		if err != nil || receipt == nil {
			return out, false, ErrWorkflowConflict
		}
		return workflowResponse(old, a), true, nil
	} else if !errors.Is(er, mongo.ErrNoDocuments) {
		return out, false, er
	}
	environment, err := primitive.ObjectIDFromHex(req.EnvironmentID)
	if err != nil || environment.IsZero() || environment.Hex() != req.EnvironmentID || !workflowText(req.Name, 200, true) || !workflowText(req.Description, 8192, false) {
		return out, false, ErrWorkflowInvalid
	}
	nodes, edges, err := NormalizeWorkspaceWorkflowGraph(nil, nil, req.Namespace)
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
	if err = s.quota(ctx, a.WorkspaceID(), true); err != nil {
		return out, false, err
	}
	if _, err = s.Workflows.InsertOne(ctx, row); mongo.IsDuplicateKeyError(err) {
		return out, false, ErrWorkflowConflict
	} else if err != nil {
		return out, false, err
	}
	return workflowResponse(row, a), false, nil
}
func (s *WorkspaceWorkflowService) Update(ctx context.Context, a ImportAccess, id primitive.ObjectID, req models.UpdateWorkspaceWorkflowRequest, key string, expected int64, archive bool) (out models.WorkspaceWorkflowResponse, replayed bool, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return out, false, err
	}
	defer func() { finish(outcome) }()
	op := "update"
	if archive || req.Status != nil && *req.Status == models.WorkflowStatusArchived {
		op = "archive"
		archive = true
	}
	r, err := workflowOperation(a, key, op, id, expected, req)
	if err != nil {
		return out, false, err
	}
	row, err := s.find(ctx, a.WorkspaceID(), id, m.AccessScope)
	if err != nil {
		return out, false, err
	}
	if err = s.permitted(ctx, a, m, row); err != nil {
		return out, false, err
	}
	if receipt, er := workflowReplay(row, r); er != nil {
		return out, false, er
	} else if receipt != nil {
		return workflowResponse(row, a), true, nil
	}
	if row.Revision != expected || row.ArchivedAt != nil {
		return out, false, ErrWorkflowConflict
	}
	if req.Name == nil && req.Description == nil && req.Status == nil && req.Nodes == nil && req.Edges == nil && !archive {
		return out, false, ErrWorkflowInvalid
	}
	old := row
	if req.Name != nil {
		if !workflowText(*req.Name, 200, true) {
			return out, false, ErrWorkflowInvalid
		}
		row.Name = *req.Name
	}
	if req.Description != nil {
		if !workflowText(*req.Description, 8192, false) {
			return out, false, ErrWorkflowInvalid
		}
		row.Description = *req.Description
	}
	if req.Status != nil {
		if *req.Status != models.WorkflowStatusDraft && *req.Status != models.WorkflowStatusPublished && *req.Status != models.WorkflowStatusArchived {
			return out, false, ErrWorkflowInvalid
		}
		row.Status = *req.Status
	}
	nodes, edges := row.Nodes, row.Edges
	if req.Nodes != nil {
		nodes = *req.Nodes
	}
	if req.Edges != nil {
		edges = *req.Edges
	}
	row.Nodes, row.Edges, err = NormalizeWorkspaceWorkflowGraph(nodes, edges, row.Namespace)
	if err != nil {
		return out, false, err
	}
	if err = workflowNext(&row, r, archive); err != nil {
		return out, false, err
	}
	if err = s.swap(ctx, old, row); err != nil {
		return out, false, err
	}
	return workflowResponse(row, a), false, nil
}
func (s *WorkspaceWorkflowService) Clone(ctx context.Context, a ImportAccess, source primitive.ObjectID, name, key string, expected int64) (out models.WorkspaceWorkflowResponse, replayed bool, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return out, false, err
	}
	defer func() { finish(outcome) }()
	id := workflowNewID(a, key)
	r, err := workflowOperation(a, key, "clone", id, expected, struct{ Source, Name string }{source.Hex(), name})
	if err != nil || !workflowText(name, 200, true) {
		return out, false, ErrWorkflowInvalid
	}
	parent, err := s.find(ctx, a.WorkspaceID(), source, m.AccessScope)
	if err != nil {
		return out, false, err
	}
	if err = s.permitted(ctx, a, m, parent); err != nil {
		return out, false, err
	}
	if old, er := s.find(ctx, a.WorkspaceID(), id, m.AccessScope); er == nil {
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
	if parent.Revision != expected {
		return out, false, ErrWorkflowConflict
	}
	if err = s.quota(ctx, a.WorkspaceID(), true); err != nil {
		return out, false, err
	}
	row := newWorkspaceWorkflow(a, id, parent.EnvironmentID, parent.Namespace, name, parent.Description, parent.Nodes, parent.Edges, r)
	if err = validWorkspaceWorkflow(row); err != nil {
		return out, false, err
	}
	if _, err = s.Workflows.InsertOne(ctx, row); mongo.IsDuplicateKeyError(err) {
		return out, false, ErrWorkflowConflict
	} else if err != nil {
		return out, false, err
	}
	return workflowResponse(row, a), false, nil
}
func (s *WorkspaceWorkflowService) VersionMutation(ctx context.Context, a ImportAccess, id primitive.ObjectID, number int, req models.WorkspaceWorkflowVersionRequest, key string, expected int64, operation string) (version models.WorkspaceWorkflowSnapshot, out models.WorkspaceWorkflowResponse, replayed bool, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return version, out, false, err
	}
	defer func() { finish(outcome) }()
	if operation != "snapshot" && operation != "version_metadata" && operation != "restore" || !workflowText(req.Name, 200, false) || !workflowText(req.Tag, 100, false) || !workflowText(req.Description, 8192, false) {
		return version, out, false, ErrWorkflowInvalid
	}
	r, err := workflowOperation(a, key, operation, id, expected, struct {
		Number int
		Meta   models.WorkspaceWorkflowVersionRequest
	}{number, req})
	if err != nil {
		return version, out, false, err
	}
	row, err := s.find(ctx, a.WorkspaceID(), id, m.AccessScope)
	if err != nil {
		return version, out, false, err
	}
	if err = s.permitted(ctx, a, m, row); err != nil {
		return version, out, false, err
	}
	if receipt, er := workflowReplay(row, r); er != nil {
		return version, out, false, er
	} else if receipt != nil {
		if receipt.Version < 1 || receipt.Version > len(row.Versions) {
			return version, out, false, ErrWorkflowUnavailable
		}
		return row.Versions[receipt.Version-1], workflowResponse(row, a), true, nil
	}
	if row.Revision != expected || row.ArchivedAt != nil {
		return version, out, false, ErrWorkflowConflict
	}
	if operation != "snapshot" && (number < 1 || number > len(row.Versions)) {
		return version, out, false, mongo.ErrNoDocuments
	}
	old := row
	row.Versions = append([]models.WorkspaceWorkflowSnapshot{}, row.Versions...)
	if operation == "version_metadata" {
		v := row.Versions[number-1]
		v.Name, v.Tag, v.Description = req.Name, req.Tag, req.Description
		row.Versions[number-1] = v
		version = v
		r.Version = number
	} else {
		if len(row.Versions) >= models.WorkspaceWorkflowVersionLimit {
			return version, out, false, ErrWorkflowSizeLimit
		}
		nodes, edges := row.Nodes, row.Edges
		var restore *int
		if operation == "restore" {
			source := row.Versions[number-1]
			nodes, edges = source.Nodes, source.Edges
			req.Description = fmt.Sprintf("Restored from version %d", number)
			copy := number
			restore = &copy
			row.Nodes, row.Edges = nodes, edges
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		version = models.WorkspaceWorkflowSnapshot{ID: primitive.NewObjectID(), WorkspaceID: row.WorkspaceID, WorkflowID: id, EnvironmentID: row.EnvironmentID, Namespace: row.Namespace, Version: row.CurrentVersion + 1, Nodes: nodes, Edges: edges, Name: req.Name, Tag: req.Tag, Description: req.Description, CreatedAt: now, CreatedBy: a.UserID(), RestoredFrom: restore}
		row.CurrentVersion = version.Version
		row.Versions = append(row.Versions, version)
		r.Version = version.Version
	}
	if err = workflowNext(&row, r, false); err != nil {
		return version, out, false, err
	}
	if err = s.swap(ctx, old, row); err != nil {
		return version, out, false, err
	}
	return version, workflowResponse(row, a), false, nil
}
