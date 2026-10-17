package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/KubeOrch/core/utils/config"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

type WorkspaceBuildHandler struct {
	Service *services.WorkspaceBuildService
}

func buildRequest(raw []byte) (models.StartWorkspaceBuildRequest, error) {
	var req models.StartWorkspaceBuildRequest
	var fields map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF || json.Unmarshal(raw, &fields) != nil {
		return req, services.ErrInvalidBuildRequest
	}
	required := []string{"componentId", "sourceUrl", "sourceCommit", "registryCredential", "imageRepository", "expectedApplicationRevision"}
	allowed := map[string]bool{"componentId": true, "sourceUrl": true, "sourceCommit": true, "registryCredential": true, "imageRepository": true, "expectedApplicationRevision": true, "contextPath": true, "dockerfilePath": true}
	for key := range fields {
		if !allowed[key] {
			return req, services.ErrInvalidBuildRequest
		}
	}
	var credentialFields map[string]json.RawMessage
	if json.Unmarshal(fields["registryCredential"], &credentialFields) != nil {
		return req, services.ErrInvalidBuildRequest
	}
	for key, value := range credentialFields {
		if (key != "kind" && key != "id" && key != "revision") || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return req, services.ErrInvalidBuildRequest
		}
	}
	for _, key := range required {
		if v, ok := fields[key]; !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return req, services.ErrInvalidBuildRequest
		}
	}
	for _, v := range fields {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return req, services.ErrInvalidBuildRequest
		}
	}
	if err := rejectBuildDuplicateKeys(json.NewDecoder(bytes.NewReader(raw))); err != nil {
		return req, err
	}
	return req, nil
}
func rejectBuildDuplicateKeys(d *json.Decoder) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	delimiter, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			key, e := d.Token()
			if e != nil {
				return e
			}
			s, ok := key.(string)
			if !ok || seen[s] {
				return services.ErrInvalidBuildRequest
			}
			seen[s] = true
			if e = rejectBuildDuplicateKeys(d); e != nil {
				return e
			}
		}
	case '[':
		for d.More() {
			if err = rejectBuildDuplicateKeys(d); err != nil {
				return err
			}
		}
	default:
		return services.ErrInvalidBuildRequest
	}
	_, err = d.Token()
	return err
}
func (h *WorkspaceBuildHandler) Start(c *gin.Context) {
	if config.RequireCommunityExecution() != nil {
		h.fail(c, services.ErrBuildUnavailable)
		return
	}
	auth, app, ok := domainResourceAuthorization(c, "applicationId")
	if !ok {
		return
	}
	key, ok := requiredIdempotencyKey(c)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 16385))
	if err != nil || len(raw) > 16384 {
		h.fail(c, services.ErrInvalidBuildRequest)
		return
	}
	req, err := buildRequest(raw)
	if err != nil {
		h.fail(c, err)
		return
	}
	job, replayed, err := h.Service.Start(c.Request.Context(), auth, app, req, key)
	if err != nil {
		h.fail(c, err)
		return
	}
	if replayed {
		c.Header("Idempotency-Replayed", "true")
	}
	c.JSON(201, job)
}
func (h *WorkspaceBuildHandler) Get(c *gin.Context) {
	auth, app, ok := domainResourceAuthorization(c, "applicationId")
	if !ok {
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("buildId"))
	if err != nil {
		h.fail(c, mongo.ErrNoDocuments)
		return
	}
	job, err := h.Service.Get(c.Request.Context(), auth, app, id)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(200, job)
}
func (h *WorkspaceBuildHandler) List(c *gin.Context) {
	auth, app, ok := domainResourceAuthorization(c, "applicationId")
	if !ok {
		return
	}
	limit := 20
	before := primitive.NilObjectID
	for key, values := range c.Request.URL.Query() {
		if (key != "limit" && key != "cursor") || len(values) != 1 || values[0] == "" {
			h.fail(c, services.ErrInvalidBuildRequest)
			return
		}
	}
	if raw := c.Query("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 50 {
			h.fail(c, services.ErrInvalidBuildRequest)
			return
		}
		limit = value
	}
	if raw := c.Query("cursor"); raw != "" {
		id, err := primitive.ObjectIDFromHex(raw)
		if err != nil {
			h.fail(c, services.ErrInvalidBuildRequest)
			return
		}
		before = id
	}
	jobs, err := h.Service.List(c.Request.Context(), auth, app, limit+1, before)
	if err != nil {
		h.fail(c, err)
		return
	}
	var next *string
	if len(jobs) > limit {
		value := jobs[limit-1].ID.Hex()
		next = &value
		jobs = jobs[:limit]
	}
	c.JSON(200, gin.H{"items": jobs, "nextCursor": next})
}
func (h *WorkspaceBuildHandler) Cancel(c *gin.Context) {
	if config.RequireCommunityExecution() != nil {
		h.fail(c, services.ErrBuildUnavailable)
		return
	}
	auth, app, ok := domainResourceAuthorization(c, "applicationId")
	if !ok {
		return
	}
	revision, ok := buildActionRevision(c)
	if !ok {
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("buildId"))
	if err == nil {
		err = h.Service.Cancel(c.Request.Context(), auth, app, id, revision)
	}
	if err != nil {
		h.fail(c, err)
		return
	}
	job, err := h.Service.Get(c.Request.Context(), auth, app, id)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(202, job)
}
func (h *WorkspaceBuildHandler) Publish(c *gin.Context) {
	if config.RequireCommunityExecution() != nil {
		h.fail(c, services.ErrBuildUnavailable)
		return
	}
	auth, app, ok := domainResourceAuthorization(c, "applicationId")
	if !ok {
		return
	}
	revision, ok := buildActionRevision(c)
	if !ok {
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("buildId"))
	if err != nil {
		h.fail(c, mongo.ErrNoDocuments)
		return
	}
	job, err := h.Service.RetryPublication(c.Request.Context(), auth, app, id, revision)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(200, job)
}

func buildActionRevision(c *gin.Context) (int64, bool) {
	if c.Request.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 2))
		if err != nil || len(raw) != 0 {
			api.WriteProblem(c, 400, "invalid_build_request", "Invalid build request", "This action accepts an empty body only.")
			return 0, false
		}
	}
	header := c.GetHeader("If-Match")
	if len(c.Request.Header.Values("If-Match")) != 1 || !regexp.MustCompile(`^(?:[1-9][0-9]*|"[1-9][0-9]*")$`).MatchString(header) {
		api.WriteProblem(c, 428, "build_revision_required", "Build revision required", "Provide one current build revision in If-Match.")
		return 0, false
	}
	raw := strings.Trim(header, "\"")
	revision, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || revision < 1 {
		api.WriteProblem(c, 428, "build_revision_required", "Build revision required", "Provide the current build revision in If-Match.")
		return 0, false
	}
	return revision, true
}
func (h *WorkspaceBuildHandler) fail(c *gin.Context, err error) {
	if quotaProblem(c, err) {
		return
	}
	switch {
	case errors.Is(err, services.ErrBuildUnavailable):
		api.WriteProblem(c, 403, "build_unavailable", "Build unavailable", "Community execution and an explicitly configured confined build driver are required.")
	case errors.Is(err, services.ErrInvalidBuildRequest):
		api.WriteProblem(c, 400, "invalid_build_request", "Invalid build request", "Provide a saved workload component, exact application revision, pinned HTTPS source, bounded relative paths and stored registry reference.")
	case errors.Is(err, services.ErrBuildStateChanged):
		api.WriteProblem(c, 409, "build_state_changed", "Build state changed", "The application revision changed. Refresh its current definition before starting another build.")
	case errors.Is(err, services.ErrBuildAuthorization), errors.Is(err, mongo.ErrNoDocuments):
		api.WriteProblem(c, 404, "resource_not_found", "Resource not found", "The requested authorized build resource was not found.")
	case errors.Is(err, repositories.ErrBuildConflict):
		api.WriteProblem(c, 409, "build_conflict", "Build conflict", "The workspace already has active work or the build state has changed.")
	default:
		api.WriteProblem(c, http.StatusServiceUnavailable, "build_unavailable", "Build unavailable", "The build operation could not be completed.")
	}
}
