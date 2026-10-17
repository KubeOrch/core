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
}

// ResourceScopeMiddleware applies the same current grants to sessions and tokens.
// An explicit route catalogue prevents newly added unattributed endpoints from
// accidentally becoming available to restricted callers.
func ResourceScopeMiddleware(resolver ResourceScopeResolver) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set("resourceScopeEnforced", true)
		a, ok := WorkspaceAuthorizationFromContext(c.Request.Context())
		if !ok {
			api.AbortProblem(c, 404, "resource_not_found", "Resource not found", "The requested resource was not found.")
			return
		}
		if !a.Restricted() {
			c.Next()
			return
		}
		deny := func() {
			api.AbortProblem(c, 403, "resource_scope_restricted", "Resource scope restricted", "This operation is outside the current environment and namespace grants.")
		}
		suffix := strings.TrimPrefix(c.FullPath(), "/v1/api/workspaces/:workspaceId")
		if c.Request.Method == "GET" && (suffix == "/agent-registrations/:registrationId/events" || suffix == "/agent-registrations/:registrationId/logs" || suffix == "/agent-registrations/:registrationId/rollouts/deployments/:resourceId") {
			c.Next()
			return
		}
		// The finite saved-definition service proves the current parent and
		// every historical namespace under the exact membership policy fence.
		if workflowNamespaceOperation(c.Request.Method, suffix) {
			c.Next()
			return
		}
		if c.Request.Method == "GET" && (suffix == "/direct-clusters" || suffix == "/direct-clusters/:clusterId" || suffix == "/direct-clusters/:clusterId/resources") {
			c.Next()
			return
		}
		// Personal inbox handlers prove current namespace grants for every rule
		// and item. Pausing affects only the caller; legacy rows remain excluded.
		inboxSelf := c.Request.Method == "GET" && (suffix == "/inbox/items" || suffix == "/inbox/follows") || c.Request.Method == "PUT" && suffix == "/inbox/follows/:ruleId" || c.Request.Method == "POST" && (suffix == "/inbox/items/:eventId/read" || suffix == "/inbox/mark-all-read" || suffix == "/inbox/pause")
		if inboxSelf {
			c.Next()
			return
		}
		// Finite alert reads prove current canonical environment/namespace in the handler.
		if c.Request.Method == "GET" && (suffix == "/alerts/rules" || suffix == "/alerts/rules/:ruleId" || suffix == "/alerts/events" || suffix == "/alerts/events/:eventId") {
			c.Next()
			return
		}
		// Import reads perform current environment and namespace proof in the handler.
		if c.Request.Method == "GET" && (suffix == "/imports" || suffix == "/imports/:importId") {
			c.Next()
			return
		}
		// Inventory handlers prove registration and each resource's namespace.
		if c.Request.Method == "GET" && (suffix == "/clusters" || suffix == "/clusters/:clusterId" || suffix == "/clusters/:clusterId/resources" || suffix == "/clusters/:clusterId/resources/:resourceId") {
			c.Next()
			return
		}
		tokenLifecycle := suffix == "/api-tokens" && (c.Request.Method == "GET" || c.Request.Method == "POST") || (suffix == "/api-tokens/:tokenId/rotate" || suffix == "/api-tokens/:tokenId/revoke") && c.Request.Method == "POST"
		if suffix == "" && c.Request.Method == "GET" || tokenLifecycle {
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
			if err != nil || app == nil || app.ID != id || app.WorkspaceID != a.workspaceID || !a.AllowsApplicationState(app.EnvironmentID, app.ID, app.DesiredState) {
				return false
			}
			c.Request = c.Request.WithContext(models.WithApplicationAuthorization(c.Request.Context(), *app))
			return true
		}
		switch {
		case (suffix == "/applications/:applicationId/builds" || suffix == "/applications/:applicationId/builds/:buildId") && c.Request.Method == "GET":
			if !allowedApplication(parse(c.Param("applicationId"))) {
				deny()
				return
			}
		case suffix == "/environments/:environmentId" && (c.Request.Method == "GET" || c.Request.Method == "PATCH"):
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
			if _, present := request.DesiredState["applicationId"]; present {
				deny()
				return
			}
			id := parse(request.EnvironmentID)
			env, err := resolver.GetEnvironment(c.Request.Context(), a.workspaceID, id)
			if err != nil || env == nil || env.ID != id || env.WorkspaceID != a.workspaceID || !a.AllowsDesiredState(id, request.DesiredState) {
				deny()
				return
			}
		case suffix == "/applications/:applicationId" && (c.Request.Method == "GET" || c.Request.Method == "PATCH" || c.Request.Method == "DELETE") || (suffix == "/applications/:applicationId/manifests" || suffix == "/applications/:applicationId/context" || suffix == "/applications/:applicationId/explain" || suffix == "/applications/:applicationId/diagnose") && c.Request.Method == "GET":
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
					if err != nil || app == nil || app.ID != id || app.WorkspaceID != a.workspaceID || !a.AllowsApplicationState(app.EnvironmentID, app.ID, request.DesiredState.Value) {
						deny()
						return
					}
				}
			}
		default:
			// Artifacts, plan evidence, integrations, audit and agent lifecycle
			// lack complete namespace attribution and remain unavailable under restriction.
			deny()
			return
		}
		c.Next()
	}
}
func workflowNamespaceOperation(method, path string) bool {
	switch method + " " + path {
	case "GET /workflow-definitions", "POST /workflow-definitions", "GET /workflow-definitions/:id", "PUT /workflow-definitions/:id", "DELETE /workflow-definitions/:id", "POST /workflow-definitions/:id/clone", "POST /workflow-definitions/:id/save", "PUT /workflow-definitions/:id/status", "GET /workflow-definitions/:id/runs", "POST /workflow-definitions/:id/run", "GET /workflow-definitions/:id/status/stream", "GET /workflow-definitions/:id/nodes/:nodeId/diagnostics", "GET /workflow-definitions/:id/nodes/:nodeId/fix-template/:fixType", "POST /workflow-definitions/:id/nodes/:nodeId/fix", "GET /workflow-definitions/:id/versions", "GET /workflow-definitions/:id/versions/compare", "GET /workflow-definitions/:id/versions/:version", "POST /workflow-definitions/:id/versions", "PUT /workflow-definitions/:id/versions/:version", "POST /workflow-definitions/:id/versions/:version/restore":
		return true
	default:
		return false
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
