package handlers

import (
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
)

type APITokenHandler struct{ service *services.APITokenService }

func NewAPITokenHandler(s *services.APITokenService) *APITokenHandler { return &APITokenHandler{s} }
func (h *APITokenHandler) Create(c *gin.Context) {
	a, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	var r models.CreateAPITokenRequest
	if !decodeRequest(c, &r) {
		return
	}
	for _, scope := range r.Scopes {
		if !a.Role().AllowsScope(scope) {
			api.WriteProblem(c, 403, "insufficient_role", "Insufficient role", "Cannot grant a scope beyond your current workspace role.")
			return
		}
	}
	if a.Restricted() {
		for _, raw := range r.EnvironmentIDs {
			env, err := primitive.ObjectIDFromHex(raw)
			if err != nil || !a.AllowsEnvironment(env) {
				api.WriteProblem(c, 403, "resource_scope_restricted", "Resource scope restricted", "Token grants must fit the current membership.")
				return
			}
			for _, ns := range r.Namespaces {
				if !a.AllowsNamespace(env, ns) {
					api.WriteProblem(c, 403, "resource_scope_restricted", "Resource scope restricted", "Token grants must fit the current membership.")
					return
				}
			}
		}
	}
	response, err := h.service.Create(c.Request.Context(), a.WorkspaceID(), a.UserID(), r)
	if err != nil {
		tokenProblem(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, response)
}
func (h *APITokenHandler) List(c *gin.Context) {
	a, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	limit, cursor, ok := pagination(c)
	if !ok {
		return
	}
	response, err := h.service.List(c.Request.Context(), a.WorkspaceID(), a.UserID(), a.Role(), limit, cursor)
	if err != nil {
		tokenProblem(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, response)
}
func (h *APITokenHandler) Rotate(c *gin.Context) {
	a, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("tokenId"))
	if err != nil {
		tokenProblem(c, repositories.ErrAPITokenNotFound)
		return
	}
	response, err := h.service.RotateForRole(c.Request.Context(), a.WorkspaceID(), a.UserID(), id, a.Role())
	if err != nil {
		tokenProblem(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, response)
}
func (h *APITokenHandler) Revoke(c *gin.Context) {
	a, ok := workspaceRequestAuthorization(c)
	if !ok {
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("tokenId"))
	if err != nil {
		tokenProblem(c, repositories.ErrAPITokenNotFound)
		return
	}
	if err = h.service.Revoke(c.Request.Context(), a.WorkspaceID(), a.UserID(), id, a.Role()); err != nil {
		tokenProblem(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
func tokenProblem(c *gin.Context, err error) {
	if quotaProblem(c, err) {
		return
	}
	switch {
	case errors.Is(err, models.ErrAgentEvidenceBusy):
		api.WriteProblem(c, 409, "agent_evidence_busy", "Agent evidence policy busy", "Retry after the finite Agent evidence read completes.")
	case errors.Is(err, services.ErrInvalidAPITokenRequest):
		api.WriteProblem(c, 400, "invalid_request", "Invalid token request", "Provide a name, unique supported scopes, and an expiry within one year.")
	case errors.Is(err, repositories.ErrAPITokenNotFound):
		api.WriteProblem(c, 404, "resource_not_found", "Resource not found", "The requested resource was not found.")
	case errors.Is(err, services.ErrAPITokenForbidden):
		api.WriteProblem(c, 403, "token_operation_forbidden", "Operation forbidden", "The current workspace role cannot perform this token operation.")
	case errors.Is(err, repositories.ErrInvalidCursor):
		api.WriteProblem(c, 400, "invalid_pagination", "Invalid pagination", "The cursor is invalid for this collection.")
	default:
		api.WriteProblem(c, 500, "internal_error", "Internal server error", "The request could not be completed.")
	}
}
