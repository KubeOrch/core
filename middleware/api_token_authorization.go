package middleware

import (
	"context"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"strings"
)

// APITokenResourceResolver resolves a resource's environment within a workspace.
// Implementations must query with workspaceID as part of every lookup and return
// ok=false for missing, ambiguous, or unsupported attribution.
type APITokenResourceResolver interface {
	ResolveApplicationEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error)
	ResolveArtifactEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error)
	ResolveReleaseEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error)
	ResolvePlanEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error)
}

// APITokenAuthorizationMiddleware is fail-closed: new routes require an explicit scope.
// It runs after active membership resolution, before any handler or last-used write.
func APITokenAuthorizationMiddleware(recorders ...services.AuditRecorder) gin.HandlerFunc {
	return APITokenAuthorizationMiddlewareWithResolver(nil, recorders...)
}

func APITokenAuthorizationMiddlewareWithResolver(resolver APITokenResourceResolver, recorders ...services.AuditRecorder) gin.HandlerFunc {
	return func(c *gin.Context) {
		value, token := c.Get("apiTokenIdentity")
		if !token {
			c.Next()
			return
		}
		identity, ok := value.(models.APIToken)
		if !ok || identity.ID.IsZero() || identity.WorkspaceID.IsZero() {
			api.AbortProblem(c, 401, "invalid_token", "Invalid token", "The bearer token is invalid or expired.")
			return
		}
		a, ok := WorkspaceAuthorizationFromContext(c.Request.Context())
		if !ok || a.WorkspaceID() != identity.WorkspaceID {
			api.AbortProblem(c, 404, "resource_not_found", "Resource not found", "The requested resource was not found.")
			return
		}
		scope := APITokenRouteScope(c.FullPath(), c.Request.Method)
		if scope == "" {
			api.AbortProblem(c, 403, "token_operation_forbidden", "Operation forbidden", "API tokens cannot access this operation.")
			return
		}
		allowed := false
		for _, candidate := range identity.Scopes {
			if candidate == scope {
				allowed = true
			}
		}
		if !allowed {
			api.AbortProblem(c, 403, "insufficient_scope", "Insufficient scope", "The API token lacks the required scope.")
			return
		}
		if !a.Role().AllowsScope(scope) {
			api.AbortProblem(c, 403, "insufficient_role", "Insufficient role", "The current workspace role does not permit this action.")
			return
		}
		// An environment-restricted credential is allowed only when the route proves
		// attribution through a canonical environment or workspace-scoped resolver.
		if len(identity.EnvironmentIDs) > 0 && !scopeAttributedByHandler(c) {
			environment, resolved := resolveTokenEnvironment(c, resolver)
			allowed = resolved && tokenEnvironmentAllowed(identity, environment)
			if !allowed {
				api.AbortProblem(c, 403, "environment_restricted", "Environment restricted", "This operation is outside the token environment restriction.")
				return
			}
		}
		authenticator, _ := c.Get("apiTokenAuthenticator")
		if authenticator == nil || authenticator.(BetaTokenAuthenticator).MarkUsed(c.Request.Context(), identity) != nil {
			api.AbortProblem(c, 401, "invalid_token", "Invalid token", "The bearer token is invalid or expired.")
			return
		}
		if len(recorders) == 1 {
			event := models.AuditEvent{WorkspaceID: identity.WorkspaceID, ActorID: identity.UserID, TokenID: identity.ID, OperationID: primitive.NewObjectID(), RequestID: api.RequestID(c), Action: "api_token.authenticated", Outcome: "succeeded"}
			if err := recorders[0].Record(c.Request.Context(), event); err != nil {
				api.AbortProblem(c, 503, "audit_unavailable", "Audit unavailable", "The request could not be audited.")
				return
			}
		}
		c.Next()
	}
}

func tokenEnvironmentAllowed(identity models.APIToken, environment primitive.ObjectID) bool {
	for _, id := range identity.EnvironmentIDs {
		if id == environment.Hex() {
			return true
		}
	}
	return false
}

func resolveTokenEnvironment(c *gin.Context, resolver APITokenResourceResolver) (primitive.ObjectID, bool) {
	workspace, ok := WorkspaceAuthorizationFromContext(c.Request.Context())
	if !ok {
		return primitive.NilObjectID, false
	}
	parse := func(name string) (primitive.ObjectID, bool) {
		id, err := primitive.ObjectIDFromHex(c.Param(name))
		return id, err == nil
	}
	ctx := c.Request.Context()
	resolve := func(fn func() (primitive.ObjectID, bool, error)) (primitive.ObjectID, bool) {
		id, ok, err := fn()
		return id, ok && err == nil
	}
	switch c.FullPath() {
	case "/v1/api/workspaces/:workspaceId/environments/:environmentId":
		id, ok := parse("environmentId")
		return id, ok
	case "/v1/api/workspaces/:workspaceId/applications/:applicationId", "/v1/api/workspaces/:workspaceId/applications/:applicationId/releases", "/v1/api/workspaces/:workspaceId/applications/:applicationId/manifests", "/v1/api/workspaces/:workspaceId/applications/:applicationId/costs":
		if resolver == nil {
			return primitive.NilObjectID, false
		}
		id, ok := parse("applicationId")
		if !ok {
			return primitive.NilObjectID, false
		}
		return resolve(func() (primitive.ObjectID, bool, error) {
			return resolver.ResolveApplicationEnvironment(ctx, workspace.WorkspaceID(), id)
		})
	case "/v1/api/workspaces/:workspaceId/artifacts/:artifactId":
		if resolver == nil {
			return primitive.NilObjectID, false
		}
		id, ok := parse("artifactId")
		if !ok {
			return primitive.NilObjectID, false
		}
		return resolve(func() (primitive.ObjectID, bool, error) {
			return resolver.ResolveArtifactEnvironment(ctx, workspace.WorkspaceID(), id)
		})
	case "/v1/api/workspaces/:workspaceId/applications/:applicationId/releases/:releaseId":
		if resolver == nil {
			return primitive.NilObjectID, false
		}
		aid, aok := parse("applicationId")
		rid, rok := parse("releaseId")
		if !aok || !rok {
			return primitive.NilObjectID, false
		}
		return resolve(func() (primitive.ObjectID, bool, error) {
			return resolver.ResolveReleaseEnvironment(ctx, workspace.WorkspaceID(), aid, rid)
		})
	case "/v1/api/workspaces/:workspaceId/plans/:planId", "/v1/api/workspaces/:workspaceId/plans/:planId/approval-requests", "/v1/api/workspaces/:workspaceId/plans/:planId/decisions":
		if resolver == nil {
			return primitive.NilObjectID, false
		}
		id, ok := parse("planId")
		if !ok {
			return primitive.NilObjectID, false
		}
		return resolve(func() (primitive.ObjectID, bool, error) {
			return resolver.ResolvePlanEnvironment(ctx, workspace.WorkspaceID(), id)
		})
	default:
		return primitive.NilObjectID, false
	}
}
func APITokenRouteScope(path, method string) string {
	if !strings.HasPrefix(path, "/v1/api/workspaces/:workspaceId") {
		return ""
	}
	suffix := strings.TrimPrefix(path, "/v1/api/workspaces/:workspaceId")
	scopes := map[string]string{
		"GET /agent-registrations/:registrationId/rollouts/deployments/:resourceId": "agents:rollouts:read",
		"GET /agent-registrations/:registrationId/events":                           "agents:events:read", "GET /agent-registrations/:registrationId/logs": "agents:logs:read",
		"GET /applications/:applicationId/context": "context:read", "GET /applications/:applicationId/explain": "insights:read", "GET /applications/:applicationId/diagnose": "insights:read",
		"GET ": "workspaces:read", "PATCH ": "workspaces:write",
		"GET /members": "memberships:read", "POST /members": "memberships:write", "PATCH /members/:memberId": "memberships:write", "DELETE /members/:memberId": "memberships:write",
		"GET /environments": "environments:read", "POST /environments": "environments:write", "GET /environments/:environmentId": "environments:read", "PATCH /environments/:environmentId": "environments:write",
		"GET /applications": "applications:read", "POST /applications": "applications:write", "GET /applications/:applicationId": "applications:read", "PATCH /applications/:applicationId": "applications:write", "DELETE /applications/:applicationId": "applications:write",
		"GET /applications/:applicationId/manifests": "applications:read", "GET /applications/:applicationId/costs": "costs:read",
		"GET /artifacts": "artifacts:read", "POST /artifacts": "artifacts:write", "GET /artifacts/:artifactId": "artifacts:read",
		"GET /applications/:applicationId/releases": "releases:read", "POST /applications/:applicationId/releases": "releases:write", "GET /applications/:applicationId/releases/:releaseId": "releases:read",
		"GET /plans": "plans:read", "POST /plans": "plans:write", "GET /plans/:planId": "plans:read", "POST /plans/:planId/approval-requests": "plans:write", "POST /plans/:planId/decisions": "plans:approve",
		"GET /audit-events":                     "audit:read",
		"PATCH /members/:memberId/access-scope": "memberships:write",
		"GET /clusters":                         "clusters:read", "GET /clusters/:clusterId": "clusters:read", "GET /clusters/:clusterId/resources": "resources:read", "GET /clusters/:clusterId/resources/:resourceId": "resources:read", "POST /clusters/:clusterId/disconnect": "clusters:write",
		"GET /integrations": "integrations:read", "GET /integrations/:integrationId": "integrations:read", "POST /integrations": "integrations:write",
		"PATCH /integrations/:integrationId": "integrations:write", "POST /integrations/:integrationId/test": "integrations:write", "DELETE /integrations/:integrationId": "integrations:write",
		"GET /integrations/:integrationId/opencost": "integrations:read", "GET /integrations/:integrationId/costs": "costs:read",
		"POST /agent-registrations": "agents:write", "POST /agent-registrations/:registrationId/revoke": "agents:write",
		"POST /agent-registrations/:registrationId/installation-preview": "agents:write",
	}
	return scopes[method+" "+suffix]
}

// SessionIdentityOnly excludes tokens from workspace bootstrap and token lifecycle.
func SessionIdentityOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, ok := c.Get("apiTokenId"); ok {
			api.AbortProblem(c, 403, "session_required", "Session required", "Use an interactive user session for this operation.")
			return
		}
		c.Next()
	}
}

func scopeAttributedByHandler(c *gin.Context) bool {
	if !c.GetBool("resourceScopeEnforced") {
		return false
	}
	suffix := strings.TrimPrefix(c.FullPath(), "/v1/api/workspaces/:workspaceId")
	if c.Request.Method == "GET" && (suffix == "/agent-registrations/:registrationId/events" || suffix == "/agent-registrations/:registrationId/logs" || suffix == "/agent-registrations/:registrationId/rollouts/deployments/:resourceId") {
		return true
	}
	return suffix == "/environments" && c.Request.Method == "GET" || suffix == "/applications" || suffix == "/clusters" || strings.HasPrefix(suffix, "/clusters/") || c.Request.Method == "GET" && (suffix == "/applications/:applicationId/context" || suffix == "/applications/:applicationId/explain" || suffix == "/applications/:applicationId/diagnose")
}
