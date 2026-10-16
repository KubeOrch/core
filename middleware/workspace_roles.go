package middleware

import (
	"net/http"

	"github.com/KubeOrch/core/pkg/api"
	"github.com/gin-gonic/gin"
)

// WorkspaceOperationScope binds the authorization policy to the matched route
// template. Caller-controlled URLs, body fields, and query parameters cannot
// select a policy. Every new scoped Beta operation must be registered here.
func WorkspaceOperationScope(method, path string) (string, bool) {
	key := method + " " + path
	scope, ok := workspaceOperationScopes[key]
	return scope, ok
}

var workspaceOperationScopes = map[string]string{
	"GET /v1/api/workspaces/:workspaceId/direct-clusters":                                     "direct-clusters:read",
	"POST /v1/api/workspaces/:workspaceId/direct-clusters":                                    "direct-clusters:manage",
	"GET /v1/api/workspaces/:workspaceId/direct-clusters/:clusterId":                          "direct-clusters:read",
	"PATCH /v1/api/workspaces/:workspaceId/direct-clusters/:clusterId":                        "direct-clusters:manage",
	"POST /v1/api/workspaces/:workspaceId/direct-clusters/:clusterId/rotate":                  "direct-clusters:manage",
	"POST /v1/api/workspaces/:workspaceId/direct-clusters/:clusterId/revoke":                  "direct-clusters:manage",
	"GET /v1/api/workspaces/:workspaceId/direct-clusters/:clusterId/resources":                "direct-clusters:read",
	"GET /v1/api/workspaces/:workspaceId/direct-clusters/legacy/clusters":                     "direct-clusters:legacy",
	"GET /v1/api/workspaces/:workspaceId/direct-clusters/legacy/resources":                    "direct-clusters:legacy",
	"POST /v1/api/workspaces/:workspaceId/direct-clusters/legacy/clusters/:legacyId/migrate":  "direct-clusters:manage",
	"POST /v1/api/workspaces/:workspaceId/direct-clusters/legacy/clusters/:legacyId/archive":  "direct-clusters:legacy",
	"POST /v1/api/workspaces/:workspaceId/direct-clusters/legacy/resources/:legacyId/archive": "direct-clusters:legacy",
	"GET /v1/api/workspaces/:workspaceId/inbox/items":                                         "inbox:self",
	"GET /v1/api/workspaces/:workspaceId/inbox/follows":                                       "inbox:self",
	"PUT /v1/api/workspaces/:workspaceId/inbox/follows/:ruleId":                               "inbox:self",
	"POST /v1/api/workspaces/:workspaceId/inbox/items/:eventId/read":                          "inbox:self",
	"POST /v1/api/workspaces/:workspaceId/inbox/mark-all-read":                                "inbox:self",
	"POST /v1/api/workspaces/:workspaceId/inbox/pause":                                        "inbox:self",
	"GET /v1/api/workspaces/:workspaceId/inbox/legacy":                                        "inbox:self",
	"POST /v1/api/workspaces/:workspaceId/inbox/legacy/:legacyId/archive":                     "inbox:self",
	"GET /v1/api/workspaces/:workspaceId/alerts/rules":                                        "alerts:read",
	"POST /v1/api/workspaces/:workspaceId/alerts/rules":                                       "alerts:manage",
	"GET /v1/api/workspaces/:workspaceId/alerts/rules/legacy":                                 "alerts:manage",
	"POST /v1/api/workspaces/:workspaceId/alerts/rules/migrate":                               "alerts:manage",
	"GET /v1/api/workspaces/:workspaceId/alerts/rules/:ruleId":                                "alerts:read",
	"PUT /v1/api/workspaces/:workspaceId/alerts/rules/:ruleId":                                "alerts:manage",
	"DELETE /v1/api/workspaces/:workspaceId/alerts/rules/:ruleId":                             "alerts:manage",
	"GET /v1/api/workspaces/:workspaceId/alerts/events":                                       "alerts:read",
	"GET /v1/api/workspaces/:workspaceId/alerts/events/:eventId":                              "alerts:read",
	"POST /v1/api/workspaces/:workspaceId/alerts/events/:eventId/acknowledge":                 "alerts:manage",
	"POST /v1/api/workspaces/:workspaceId/alerts/events/:eventId/resolve":                     "alerts:manage",

	"GET /v1/api/workspaces/:workspaceId/imports":                   "imports:read",
	"POST /v1/api/workspaces/:workspaceId/imports":                  "imports:manage",
	"GET /v1/api/workspaces/:workspaceId/imports/legacy":            "imports:manage",
	"POST /v1/api/workspaces/:workspaceId/imports/migrate":          "imports:manage",
	"GET /v1/api/workspaces/:workspaceId/imports/:importId":         "imports:read",
	"POST /v1/api/workspaces/:workspaceId/imports/:importId/cancel": "imports:manage",
	"POST /v1/api/workspaces/:workspaceId/imports/:importId/draft":  "imports:manage",

	"GET /v1/api/workspaces/:workspaceId/extensions":                                           "extensions:read",
	"GET /v1/api/workspaces/:workspaceId/extensions/legacy":                                    "extensions:manage",
	"PUT /v1/api/workspaces/:workspaceId/extensions/:pluginId":                                 "extensions:manage",
	"POST /v1/api/workspaces/:workspaceId/extensions/migrate":                                  "extensions:manage",
	"GET /v1/api/workspaces/:workspaceId/templates":                                            "extensions:read",
	"GET /v1/api/workspaces/:workspaceId/registries":                                           "registries:manage",
	"POST /v1/api/workspaces/:workspaceId/registries":                                          "registries:manage",
	"GET /v1/api/workspaces/:workspaceId/registries/legacy":                                    "registries:manage",
	"POST /v1/api/workspaces/:workspaceId/registries/migrate":                                  "registries:manage",
	"GET /v1/api/workspaces/:workspaceId/registries/:id":                                       "registries:manage",
	"PUT /v1/api/workspaces/:workspaceId/registries/:id":                                       "registries:manage",
	"DELETE /v1/api/workspaces/:workspaceId/registries/:id":                                    "registries:manage",
	"POST /v1/api/workspaces/:workspaceId/registries/:id/test":                                 "registries:manage",
	"GET /v1/api/workspaces/:workspaceId/applications/:applicationId/context":                  "context:read",
	"GET /v1/api/workspaces/:workspaceId/applications/:applicationId/explain":                  "insights:read",
	"GET /v1/api/workspaces/:workspaceId/applications/:applicationId/diagnose":                 "insights:read",
	"PATCH /v1/api/workspaces/:workspaceId/members/:memberId/access-scope":                     "memberships:write",
	"GET /v1/api/workspaces/:workspaceId/clusters":                                             "clusters:read",
	"GET /v1/api/workspaces/:workspaceId/clusters/:clusterId":                                  "clusters:read",
	"GET /v1/api/workspaces/:workspaceId/clusters/:clusterId/resources":                        "resources:read",
	"GET /v1/api/workspaces/:workspaceId/clusters/:clusterId/resources/:resourceId":            "resources:read",
	"POST /v1/api/workspaces/:workspaceId/clusters/:clusterId/disconnect":                      "clusters:write",
	"GET /v1/api/workspaces/:workspaceId/applications/:applicationId/builds":                   "builds:read",
	"POST /v1/api/workspaces/:workspaceId/applications/:applicationId/builds":                  "builds:write",
	"GET /v1/api/workspaces/:workspaceId/applications/:applicationId/builds/:buildId":          "builds:read",
	"POST /v1/api/workspaces/:workspaceId/applications/:applicationId/builds/:buildId/cancel":  "builds:write",
	"POST /v1/api/workspaces/:workspaceId/applications/:applicationId/builds/:buildId/publish": "builds:write",

	"GET /v1/api/workspaces/:workspaceId/notification-channels":                                        "notifications:manage",
	"POST /v1/api/workspaces/:workspaceId/notification-channels":                                       "notifications:manage",
	"GET /v1/api/workspaces/:workspaceId/notification-channels/legacy":                                 "notifications:manage",
	"POST /v1/api/workspaces/:workspaceId/notification-channels/migrate":                               "notifications:manage",
	"GET /v1/api/workspaces/:workspaceId/notification-channels/:id":                                    "notifications:manage",
	"PUT /v1/api/workspaces/:workspaceId/notification-channels/:id":                                    "notifications:manage",
	"DELETE /v1/api/workspaces/:workspaceId/notification-channels/:id":                                 "notifications:manage",
	"POST /v1/api/workspaces/:workspaceId/notification-channels/:id/test":                              "notifications:manage",
	"GET /v1/api/workspaces/:workspaceId/workflows":                                                    "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflows/legacy":                                             "workflows:legacy",
	"POST /v1/api/workspaces/:workspaceId/workflows":                                                   "workflows:write",
	"POST /v1/api/workspaces/:workspaceId/workflows/migrate":                                           "workflows:write",
	"GET /v1/api/workspaces/:workspaceId/workflows/:id":                                                "workflows:read",
	"PUT /v1/api/workspaces/:workspaceId/workflows/:id":                                                "workflows:write",
	"DELETE /v1/api/workspaces/:workspaceId/workflows/:id":                                             "workflows:write",
	"POST /v1/api/workspaces/:workspaceId/workflows/:id/clone":                                         "workflows:write",
	"PUT /v1/api/workspaces/:workspaceId/workflows/:id/status":                                         "workflows:write",
	"POST /v1/api/workspaces/:workspaceId/workflows/:id/save":                                          "workflows:write",
	"POST /v1/api/workspaces/:workspaceId/workflows/:id/run":                                           "workflows:write",
	"GET /v1/api/workspaces/:workspaceId/workflows/:id/runs":                                           "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflows/:id/status/stream":                                  "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflows/:id/nodes/:nodeId/diagnostics":                      "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflows/:id/nodes/:nodeId/fix-template/:fixType":            "workflows:read",
	"POST /v1/api/workspaces/:workspaceId/workflows/:id/nodes/:nodeId/fix":                             "workflows:write",
	"GET /v1/api/workspaces/:workspaceId/workflows/:id/versions":                                       "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflows/:id/versions/compare":                               "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflows/:id/versions/:version":                              "workflows:read",
	"POST /v1/api/workspaces/:workspaceId/workflows/:id/versions":                                      "workflows:write",
	"PUT /v1/api/workspaces/:workspaceId/workflows/:id/versions/:version":                              "workflows:write",
	"POST /v1/api/workspaces/:workspaceId/workflows/:id/versions/:version/restore":                     "workflows:write",
	"GET /v1/api/workspaces/:workspaceId/workflow-definitions":                                         "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflow-definitions/legacy":                                  "workflows:legacy",
	"POST /v1/api/workspaces/:workspaceId/workflow-definitions/legacy/:id/archive":                     "workflows:legacy",
	"POST /v1/api/workspaces/:workspaceId/workflow-definitions":                                        "workflows:write",
	"POST /v1/api/workspaces/:workspaceId/workflow-definitions/migrate":                                "workflows:write",
	"GET /v1/api/workspaces/:workspaceId/workflow-definitions/:id":                                     "workflows:read",
	"PUT /v1/api/workspaces/:workspaceId/workflow-definitions/:id":                                     "workflows:write",
	"DELETE /v1/api/workspaces/:workspaceId/workflow-definitions/:id":                                  "workflows:write",
	"POST /v1/api/workspaces/:workspaceId/workflow-definitions/:id/clone":                              "workflows:write",
	"PUT /v1/api/workspaces/:workspaceId/workflow-definitions/:id/status":                              "workflows:write",
	"POST /v1/api/workspaces/:workspaceId/workflow-definitions/:id/save":                               "workflows:write",
	"POST /v1/api/workspaces/:workspaceId/workflow-definitions/:id/run":                                "workflows:write",
	"GET /v1/api/workspaces/:workspaceId/workflow-definitions/:id/runs":                                "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflow-definitions/:id/status/stream":                       "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflow-definitions/:id/nodes/:nodeId/diagnostics":           "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflow-definitions/:id/nodes/:nodeId/fix-template/:fixType": "workflows:read",
	"POST /v1/api/workspaces/:workspaceId/workflow-definitions/:id/nodes/:nodeId/fix":                  "workflows:write",
	"GET /v1/api/workspaces/:workspaceId/workflow-definitions/:id/versions":                            "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflow-definitions/:id/versions/compare":                    "workflows:read",
	"GET /v1/api/workspaces/:workspaceId/workflow-definitions/:id/versions/:version":                   "workflows:read",
	"POST /v1/api/workspaces/:workspaceId/workflow-definitions/:id/versions":                           "workflows:write",
	"PUT /v1/api/workspaces/:workspaceId/workflow-definitions/:id/versions/:version":                   "workflows:write",
	"POST /v1/api/workspaces/:workspaceId/workflow-definitions/:id/versions/:version/restore":          "workflows:write",
	"GET /v1/api/workspaces/:workspaceId":                                                              "workspaces:read",
	"PATCH /v1/api/workspaces/:workspaceId":                                                            "workspaces:write",
	"GET /v1/api/workspaces/:workspaceId/members":                                                      "memberships:read",
	"POST /v1/api/workspaces/:workspaceId/members":                                                     "memberships:write",
	"PATCH /v1/api/workspaces/:workspaceId/members/:memberId":                                          "memberships:write",
	"DELETE /v1/api/workspaces/:workspaceId/members/:memberId":                                         "memberships:write",
	"GET /v1/api/workspaces/:workspaceId/audit-events":                                                 "audit:read",
	"GET /v1/api/workspaces/:workspaceId/integrations":                                                 "integrations:read",
	"GET /v1/api/workspaces/:workspaceId/integrations/:integrationId":                                  "integrations:read",
	"GET /v1/api/workspaces/:workspaceId/integrations/:integrationId/opencost":                         "integrations:read",
	"GET /v1/api/workspaces/:workspaceId/integrations/:integrationId/costs":                            "costs:read",
	"POST /v1/api/workspaces/:workspaceId/integrations":                                                "integrations:write",
	"PATCH /v1/api/workspaces/:workspaceId/integrations/:integrationId":                                "integrations:write",
	"POST /v1/api/workspaces/:workspaceId/integrations/:integrationId/test":                            "integrations:write",
	"DELETE /v1/api/workspaces/:workspaceId/integrations/:integrationId":                               "integrations:write",
	"POST /v1/api/workspaces/:workspaceId/agent-registrations":                                         "agents:write",
	"POST /v1/api/workspaces/:workspaceId/agent-registrations/:registrationId/installation-preview":    "agents:write",
	"POST /v1/api/workspaces/:workspaceId/agent-registrations/:registrationId/revoke":                  "agents:write",
	"GET /v1/api/workspaces/:workspaceId/environments":                                                 "environments:read",
	"POST /v1/api/workspaces/:workspaceId/environments":                                                "environments:write",
	"GET /v1/api/workspaces/:workspaceId/environments/:environmentId":                                  "environments:read",
	"PATCH /v1/api/workspaces/:workspaceId/environments/:environmentId":                                "environments:write",
	"GET /v1/api/workspaces/:workspaceId/applications":                                                 "applications:read",
	"POST /v1/api/workspaces/:workspaceId/applications":                                                "applications:write",
	"GET /v1/api/workspaces/:workspaceId/applications/:applicationId":                                  "applications:read",
	"PATCH /v1/api/workspaces/:workspaceId/applications/:applicationId":                                "applications:write",
	"DELETE /v1/api/workspaces/:workspaceId/applications/:applicationId":                               "applications:write",
	"GET /v1/api/workspaces/:workspaceId/artifacts":                                                    "artifacts:read",
	"POST /v1/api/workspaces/:workspaceId/artifacts":                                                   "artifacts:write",
	"GET /v1/api/workspaces/:workspaceId/artifacts/:artifactId":                                        "artifacts:read",
	"GET /v1/api/workspaces/:workspaceId/applications/:applicationId/releases":                         "releases:read",
	"POST /v1/api/workspaces/:workspaceId/applications/:applicationId/releases":                        "releases:write",
	"GET /v1/api/workspaces/:workspaceId/applications/:applicationId/releases/:releaseId":              "releases:read",
	"GET /v1/api/workspaces/:workspaceId/plans":                                                        "plans:read",
	"POST /v1/api/workspaces/:workspaceId/plans":                                                       "plans:write",
	"GET /v1/api/workspaces/:workspaceId/plans/:planId":                                                "plans:read",
	"POST /v1/api/workspaces/:workspaceId/plans/:planId/approval-requests":                             "plans:write",
	"POST /v1/api/workspaces/:workspaceId/plans/:planId/decisions":                                     "plans:approve",
	"GET /v1/api/workspaces/:workspaceId/api-tokens":                                                   "tokens:manage-self",
	"POST /v1/api/workspaces/:workspaceId/api-tokens":                                                  "tokens:manage-self",
	"POST /v1/api/workspaces/:workspaceId/api-tokens/:tokenId/rotate":                                  "tokens:manage-self",
	"POST /v1/api/workspaces/:workspaceId/api-tokens/:tokenId/revoke":                                  "tokens:manage-self",
	"GET /v1/api/workspaces/:workspaceId/applications/:applicationId/manifests":                        "applications:read",
	"GET /v1/api/workspaces/:workspaceId/applications/:applicationId/costs":                            "costs:read",
}

// WorkspaceRoleMiddleware must run after canonical membership lookup and before
// token last-used writes, authentication audit, and mutation audit wrappers.
func WorkspaceRoleMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		auth, ok := WorkspaceAuthorizationFromContext(c.Request.Context())
		if !ok {
			api.AbortProblem(c, http.StatusNotFound, "resource_not_found", "Resource not found", "The requested resource was not found.")
			return
		}
		scope, known := WorkspaceOperationScope(c.Request.Method, c.FullPath())
		if !known || !auth.Role().AllowsScope(scope) || (scope == "integrations:write" && !auth.Role().CanManageMembers()) {
			api.AbortProblem(c, http.StatusForbidden, "permission_denied", "Permission denied", "The current workspace role does not permit this operation.")
			return
		}
		c.Next()
	}
}
