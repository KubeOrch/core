package middleware

import (
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"strings"
)

// APITokenAuthorizationMiddleware is fail-closed: new routes require an explicit scope.
// It runs after active membership resolution, before any handler or last-used write.
func APITokenAuthorizationMiddleware(recorders ...services.AuditRecorder) gin.HandlerFunc {
	return func(c *gin.Context) {
		value, token := c.Get("apiTokenIdentity")
		if !token {
			c.Next()
			return
		}
		identity := value.(models.APIToken)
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
		if strings.HasSuffix(scope, ":write") && (strings.HasPrefix(scope, "workspaces:") || strings.HasPrefix(scope, "memberships:")) && !a.Role().CanManageMembers() {
			api.AbortProblem(c, 403, "insufficient_role", "Insufficient role", "The current workspace role does not permit this action.")
			return
		}
		if (scope == "plans:approve" || scope == "audit:read") && !a.Role().CanManageMembers() {
			api.AbortProblem(c, 403, "insufficient_role", "Insufficient role", "The current workspace role does not permit this action.")
			return
		}
		// An environment-restricted credential is allowed only where the route itself proves attribution.
		// Workspace-wide lists and resources without a canonical environment route are denied.
		if len(identity.EnvironmentIDs) > 0 {
			allowed = false
			environment := c.Param("environmentId")
			if strings.HasSuffix(c.FullPath(), "/environments/:environmentId") {
				for _, id := range identity.EnvironmentIDs {
					if id == environment {
						allowed = true
					}
				}
			}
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
func APITokenRouteScope(path, method string) string {
	if !strings.HasPrefix(path, "/v1/api/workspaces/:workspaceId") {
		return ""
	}
	suffix := strings.TrimPrefix(path, "/v1/api/workspaces/:workspaceId")
	scopes := map[string]string{
		"GET ": "workspaces:read", "PATCH ": "workspaces:write",
		"GET /members": "memberships:read", "POST /members": "memberships:write", "PATCH /members/:memberId": "memberships:write", "DELETE /members/:memberId": "memberships:write",
		"GET /environments": "environments:read", "POST /environments": "environments:write", "GET /environments/:environmentId": "environments:read", "PATCH /environments/:environmentId": "environments:write",
		"GET /applications": "applications:read", "POST /applications": "applications:write", "GET /applications/:applicationId": "applications:read", "PATCH /applications/:applicationId": "applications:write", "DELETE /applications/:applicationId": "applications:write",
		"GET /artifacts": "artifacts:read", "POST /artifacts": "artifacts:write", "GET /artifacts/:artifactId": "artifacts:read",
		"GET /applications/:applicationId/releases": "releases:read", "POST /applications/:applicationId/releases": "releases:write", "GET /applications/:applicationId/releases/:releaseId": "releases:read",
		"GET /plans": "plans:read", "POST /plans": "plans:write", "GET /plans/:planId": "plans:read", "POST /plans/:planId/approval-requests": "plans:write", "POST /plans/:planId/decisions": "plans:approve",
		"GET /audit-events": "audit:read",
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
