package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"io"
	"strings"
)

func normalizeNodes(value any) ([]map[string]any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var nodes []map[string]any
	err = json.Unmarshal(raw, &nodes)
	return nodes, err
}

type ResourceScopeResolver interface {
	GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error)
	GetApplication(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Application, error)
	ResolvePlanApplication(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Application, error)
}

// ResourceScopeMiddleware applies the same current grants to sessions and tokens.
// An explicit route catalogue prevents newly added unattributed endpoints from
// accidentally becoming available to restricted callers.
func ResourceScopeMiddleware(resolver ResourceScopeResolver) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set("resourceScopeEnforced", true)
		a, ok := WorkspaceAuthorizationFromContext(c.Request.Context())
		if !ok || !a.Restricted() {
			c.Next()
			return
		}
		deny := func() {
			api.AbortProblem(c, 403, "resource_scope_restricted", "Resource scope restricted", "This operation is outside the current environment and namespace grants.")
		}
		suffix := strings.TrimPrefix(c.FullPath(), "/v1/api/workspaces/:workspaceId")
		// Inventory handlers prove registration and each resource's namespace.
		if suffix == "/clusters" || strings.HasPrefix(suffix, "/clusters/") {
			c.Next()
			return
		}
		if suffix == "" && c.Request.Method == "GET" || strings.HasPrefix(suffix, "/api-tokens") {
			c.Next()
			return
		}
		if suffix == "/environments" && c.Request.Method == "GET" || suffix == "/applications" && c.Request.Method == "GET" {
			c.Next()
			return
		}
		parse := func(raw string) primitive.ObjectID { id, _ := primitive.ObjectIDFromHex(raw); return id }
		allowedApplication := func(id primitive.ObjectID) bool {
			if resolver == nil || id.IsZero() {
				return false
			}
			app, err := resolver.GetApplication(c.Request.Context(), a.workspaceID, id)
			return err == nil && app != nil && app.ID == id && app.WorkspaceID == a.workspaceID && a.AllowsDesiredState(app.EnvironmentID, app.DesiredState)
		}
		switch {
		case suffix == "/environments/:environmentId":
			id := parse(c.Param("environmentId"))
			if !a.AllowsEnvironment(id) {
				deny()
				return
			}
		case suffix == "/applications" && c.Request.Method == "POST":
			var request models.CreateApplicationRequest
			if !scopeRequestBody(c, &request) || resolver == nil {
				deny()
				return
			}
			id := parse(request.EnvironmentID)
			env, err := resolver.GetEnvironment(c.Request.Context(), a.workspaceID, id)
			if err != nil || env == nil || env.ID != id || env.WorkspaceID != a.workspaceID || !a.AllowsDesiredState(id, request.DesiredState) {
				deny()
				return
			}
		case strings.HasPrefix(suffix, "/applications/:applicationId"):
			// Cost attribution currently aggregates across namespaces: no partial totals.
			if strings.HasSuffix(suffix, "/costs") {
				deny()
				return
			}
			id := parse(c.Param("applicationId"))
			if !allowedApplication(id) {
				deny()
				return
			}
			if c.Request.Method == "PATCH" {
				var request models.UpdateApplicationRequest
				if !scopeRequestBody(c, &request) {
					deny()
					return
				}
				if request.DesiredState.Set {
					app, err := resolver.GetApplication(c.Request.Context(), a.workspaceID, id)
					if err != nil || app == nil || !a.AllowsDesiredState(app.EnvironmentID, request.DesiredState.Value) {
						deny()
						return
					}
				}
			}
		default:
			// Artifacts, plan evidence, integrations, audit, workflows and agent lifecycle
			// lack complete namespace attribution and remain unavailable under restriction.
			deny()
			return
		}
		c.Next()
	}
}
func scopeRequestBody(c *gin.Context, out any) bool {
	if c.Request.Body == nil {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 {
		return false
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
	return json.Unmarshal(raw, out) == nil
}
