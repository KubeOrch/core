package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

type WorkspaceWorkflowHandler struct {
	Service *services.WorkspaceWorkflowService
}

func (h *WorkspaceWorkflowHandler) Legacy(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	if !ok {
		return
	}
	if !a.Role().CanManageMembers() {
		api.AbortProblem(c, 403, "permission_denied", "Permission denied", "Migration requires an owner/admin workspace role.")
		return
	}
	filter := bson.M{"owner_id": a.UserID(), "deleted_at": nil, "$or": bson.A{bson.M{"workspace_id": bson.M{"$in": bson.A{nil, primitive.NilObjectID}}}, bson.M{"workspace_id": a.WorkspaceID(), "migration_pending": true}}}
	cur, err := h.Service.Workflows.Find(c.Request.Context(), filter)
	if err != nil {
		workflowError(c, err)
		return
	}
	defer cur.Close(c.Request.Context())
	items := []models.Workflow{}
	if err := cur.All(c.Request.Context(), &items); err != nil {
		workflowError(c, err)
		return
	}
	for i := range items {
		canEdit := a.Role().AllowsScope("workflows:write")
		items[i].CanEdit = &canEdit
	}
	c.JSON(200, gin.H{"workflows": items})
}

func workflowAuthorization(c *gin.Context) (middleware.WorkspaceAuthorization, bool) {
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok {
		api.AbortProblem(c, 404, "resource_not_found", "Resource not found", "The requested resource was not found.")
	}
	return a, ok
}

func workflowError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, services.ErrWorkflowSizeLimit):
		api.AbortProblem(c, 409, "workflow_history_limit", "Workflow history limit", err.Error())
	case errors.Is(err, mongo.ErrNoDocuments):
		api.AbortProblem(c, 404, "resource_not_found", "Resource not found", "The requested resource was not found.")
	case errors.Is(err, services.ErrWorkflowConflict), errors.Is(err, services.ErrWorkflowMigrationConflict):
		api.AbortProblem(c, 409, "workflow_conflict", "Workflow conflict", err.Error())
	default:
		api.AbortProblem(c, 500, "internal_error", "Request failed", "The workflow request could not be completed.")
	}
}

func workflowBody(c *gin.Context, value interface{}) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	d := json.NewDecoder(c.Request.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		api.AbortProblem(c, 400, "invalid_request", "Invalid request", "Provide a valid workflow request with supported fields.")
		return false
	}
	if err := d.Decode(new(interface{})); err != io.EOF {
		api.AbortProblem(c, 400, "invalid_request", "Invalid request", "Provide exactly one JSON object.")
		return false
	}
	return true
}

func (h *WorkspaceWorkflowHandler) parent(c *gin.Context) (*models.Workflow, middleware.WorkspaceAuthorization, bool) {
	a, ok := workflowAuthorization(c)
	if !ok {
		return nil, a, false
	}
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		workflowError(c, mongo.ErrNoDocuments)
		return nil, a, false
	}
	w, err := h.Service.Get(c.Request.Context(), a.WorkspaceID(), id)
	if err != nil {
		workflowError(c, err)
		return nil, a, false
	}
	canEdit := a.Role().AllowsScope("workflows:write")
	w.CanEdit = &canEdit
	return w, a, true
}

func (h *WorkspaceWorkflowHandler) List(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	if !ok {
		return
	}
	items, err := h.Service.List(c.Request.Context(), a.WorkspaceID())
	if err != nil {
		workflowError(c, err)
		return
	}
	for i := range items {
		canEdit := a.Role().AllowsScope("workflows:write")
		items[i].CanEdit = &canEdit
	}
	c.JSON(200, gin.H{"workflows": items})
}

func (h *WorkspaceWorkflowHandler) Get(c *gin.Context) {
	w, _, ok := h.parent(c)
	if ok {
		c.JSON(200, w)
	}
}

func (h *WorkspaceWorkflowHandler) Create(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	if !ok {
		return
	}
	var request struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		ClusterID   string `json:"cluster_id"`
	}
	if !workflowBody(c, &request) {
		return
	}
	if strings.TrimSpace(request.Name) == "" || len(request.Name) > 200 {
		api.AbortProblem(c, 400, "invalid_request", "Invalid name", "Provide a workflow name of 1 to 200 characters.")
		return
	}
	if request.ClusterID != "" {
		h.runtimeUnavailable(c)
		return
	}
	w := &models.Workflow{Name: strings.TrimSpace(request.Name), Description: request.Description}
	if err := h.Service.Create(c.Request.Context(), a.WorkspaceID(), a.UserID(), w); err != nil {
		workflowError(c, err)
		return
	}
	canEdit := true
	w.CanEdit = &canEdit
	c.JSON(201, gin.H{"id": w.ID.Hex(), "message": "Workflow created successfully", "workflow": w})
}

func (h *WorkspaceWorkflowHandler) Update(c *gin.Context) {
	w, a, ok := h.parent(c)
	if !ok {
		return
	}
	var request struct {
		Name        *string                `json:"name"`
		Description *string                `json:"description"`
		Nodes       *[]models.WorkflowNode `json:"nodes"`
		Edges       *[]models.WorkflowEdge `json:"edges"`
		Status      *models.WorkflowStatus `json:"status"`
	}
	if !workflowBody(c, &request) {
		return
	}
	fields := bson.M{}
	if request.Name != nil {
		if strings.TrimSpace(*request.Name) == "" || len(*request.Name) > 200 {
			api.AbortProblem(c, 400, "invalid_request", "Invalid name", "Provide a workflow name of 1 to 200 characters.")
			return
		}
		fields["name"] = strings.TrimSpace(*request.Name)
	}
	if request.Description != nil {
		fields["description"] = *request.Description
	}
	if request.Nodes != nil {
		fields["nodes"] = sanitizeWorkflowNodes(*request.Nodes)
	}
	if request.Edges != nil {
		fields["edges"] = *request.Edges
	}
	if request.Status != nil {
		if *request.Status != models.WorkflowStatusDraft && *request.Status != models.WorkflowStatusPublished && *request.Status != models.WorkflowStatusArchived {
			api.AbortProblem(c, 400, "invalid_request", "Invalid status", "Select draft, published or archived.")
			return
		}
		fields["status"] = *request.Status
	}
	if len(fields) == 0 {
		api.AbortProblem(c, 400, "invalid_request", "Empty update", "Provide a supported update field.")
		return
	}
	updated, err := h.Service.Update(c.Request.Context(), a.WorkspaceID(), w.ID, fields)
	if err != nil {
		workflowError(c, err)
		return
	}
	canEdit := a.Role().AllowsScope("workflows:write")
	updated.CanEdit = &canEdit
	if strings.HasSuffix(c.FullPath(), "/save") {
		c.JSON(200, gin.H{"message": "Workflow saved successfully", "workflow": updated})
		return
	}
	if strings.HasSuffix(c.FullPath(), "/status") {
		c.JSON(200, gin.H{"message": "Workflow status updated", "workflow": updated})
		return
	}
	c.JSON(200, updated)
}

func (h *WorkspaceWorkflowHandler) Delete(c *gin.Context) {
	w, a, ok := h.parent(c)
	if !ok {
		return
	}
	_, err := h.Service.Update(c.Request.Context(), a.WorkspaceID(), w.ID, bson.M{"deleted_at": time.Now().UTC()})
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(200, gin.H{"message": "Workflow deleted successfully"})
}

func (h *WorkspaceWorkflowHandler) Clone(c *gin.Context) {
	w, a, ok := h.parent(c)
	if !ok {
		return
	}
	var request struct {
		Name string `json:"name"`
	}
	if !workflowBody(c, &request) {
		return
	}
	if strings.TrimSpace(request.Name) == "" || len(request.Name) > 200 {
		api.AbortProblem(c, 400, "invalid_request", "Invalid name", "Provide a workflow name of 1 to 200 characters.")
		return
	}
	clone := &models.Workflow{Name: strings.TrimSpace(request.Name), Description: w.Description, Nodes: w.Nodes, Edges: w.Edges}
	if err := h.Service.Create(c.Request.Context(), a.WorkspaceID(), a.UserID(), clone); err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(201, gin.H{"id": clone.ID.Hex(), "message": "Workflow cloned successfully", "workflow": clone})
}

func (h *WorkspaceWorkflowHandler) Migrate(c *gin.Context) {
	a, ok := workflowAuthorization(c)
	if !ok {
		return
	}
	if !a.Role().CanManageMembers() {
		api.AbortProblem(c, 403, "permission_denied", "Permission denied", "Migration requires the original owner and an owner/admin workspace role.")
		return
	}
	var request struct {
		WorkflowID string `json:"workflow_id"`
	}
	if !workflowBody(c, &request) {
		return
	}
	id, err := primitive.ObjectIDFromHex(request.WorkflowID)
	if err != nil {
		workflowError(c, mongo.ErrNoDocuments)
		return
	}
	w, err := h.Service.Migrate(c.Request.Context(), a.WorkspaceID(), id, a.UserID())
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(200, gin.H{"message": "Workflow migrated; cluster binding requires workspace authorization", "workflow": w})
}

func (h *WorkspaceWorkflowHandler) Runs(c *gin.Context) {
	w, a, ok := h.parent(c)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "10"))
	if limit < 1 || limit > 100 {
		limit = 10
	}
	items, err := h.Service.RunsFor(c.Request.Context(), a.WorkspaceID(), w.ID, int64(limit))
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(200, gin.H{"runs": items})
}

func (h *WorkspaceWorkflowHandler) runtimeUnavailable(c *gin.Context) {
	api.AbortProblem(c, 409, "workspace_cluster_migration_required", "Cluster binding unavailable", "This workspace workflow can be edited and versioned. Execution, live status and diagnostics require a workspace-authorized cluster and namespace binding.")
}
func (h *WorkspaceWorkflowHandler) Runtime(c *gin.Context) {
	if _, _, ok := h.parent(c); ok {
		h.runtimeUnavailable(c)
	}
}

func (h *WorkspaceWorkflowHandler) Versions(c *gin.Context) {
	w, _, ok := h.parent(c)
	if !ok {
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "10"))
	if limit < 1 || limit > 50 {
		limit = 10
	}
	versions := append([]models.WorkflowVersionDoc{}, w.WorkspaceVersions...)
	sort.Slice(versions, func(i, j int) bool { return versions[i].Version > versions[j].Version })
	start := (page - 1) * limit
	if start < 0 || start > len(versions) {
		start = len(versions)
	}
	end := start + limit
	if end > len(versions) {
		end = len(versions)
	}
	c.JSON(200, services.VersionsResponse{Versions: versions[start:end], Total: int64(len(versions)), Page: page, Limit: limit})
}

func findWorkspaceVersion(w *models.Workflow, number int) (*models.WorkflowVersionDoc, error) {
	for i := range w.WorkspaceVersions {
		v := &w.WorkspaceVersions[i]
		if v.Version == number && v.WorkspaceID == w.WorkspaceID && v.WorkflowID == w.ID {
			return v, nil
		}
	}
	return nil, mongo.ErrNoDocuments
}
func (h *WorkspaceWorkflowHandler) Version(c *gin.Context) {
	w, _, ok := h.parent(c)
	if !ok {
		return
	}
	number, _ := strconv.Atoi(c.Param("version"))
	v, err := findWorkspaceVersion(w, number)
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(200, v)
}
func (h *WorkspaceWorkflowHandler) CreateVersion(c *gin.Context) {
	w, a, ok := h.parent(c)
	if !ok {
		return
	}
	var request struct {
		Name        string `json:"name"`
		Tag         string `json:"tag"`
		Description string `json:"description"`
	}
	if !workflowBody(c, &request) {
		return
	}
	v, _, err := h.Service.Snapshot(c.Request.Context(), a.WorkspaceID(), w.ID, a.UserID(), models.WorkflowVersionDoc{Name: request.Name, Tag: request.Tag, Description: request.Description}, nil)
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(201, gin.H{"message": "Version created successfully", "version": v})
}
func (h *WorkspaceWorkflowHandler) UpdateVersion(c *gin.Context) {
	w, a, ok := h.parent(c)
	if !ok {
		return
	}
	number, _ := strconv.Atoi(c.Param("version"))
	var request struct {
		Name        *string `json:"name"`
		Tag         *string `json:"tag"`
		Description *string `json:"description"`
	}
	if !workflowBody(c, &request) {
		return
	}
	fields := bson.M{}
	if request.Name != nil {
		fields["name"] = *request.Name
	}
	if request.Tag != nil {
		fields["tag"] = *request.Tag
	}
	if request.Description != nil {
		fields["description"] = *request.Description
	}
	v, err := h.Service.VersionMetadata(c.Request.Context(), a.WorkspaceID(), w.ID, number, fields)
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(200, gin.H{"message": "Version updated successfully", "version": v})
}
func (h *WorkspaceWorkflowHandler) Restore(c *gin.Context) {
	w, a, ok := h.parent(c)
	if !ok {
		return
	}
	number, _ := strconv.Atoi(c.Param("version"))
	v, updated, err := h.Service.Snapshot(c.Request.Context(), a.WorkspaceID(), w.ID, a.UserID(), models.WorkflowVersionDoc{}, &number)
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(200, gin.H{"message": "Version restored successfully", "version": v, "workflow": updated})
}
func (h *WorkspaceWorkflowHandler) Compare(c *gin.Context) {
	w, _, ok := h.parent(c)
	if !ok {
		return
	}
	from, _ := strconv.Atoi(c.Query("v1"))
	to, _ := strconv.Atoi(c.Query("v2"))
	a, err := findWorkspaceVersion(w, from)
	if err != nil {
		workflowError(c, err)
		return
	}
	b, err := findWorkspaceVersion(w, to)
	if err != nil {
		workflowError(c, err)
		return
	}
	c.JSON(200, services.CompareVersionDocuments(a, b))
}
