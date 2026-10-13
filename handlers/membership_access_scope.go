package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
)

type membershipScopeApplication interface {
	SetMembershipAccessScope(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, *models.ResourceAccessScope, int64) (models.MembershipResponse, error)
}

func (h *WorkspaceHandler) SetMemberAccessScope(c *gin.Context) {
	a, member, ok := membershipRequestAuthorization(c)
	if !ok {
		return
	}
	if !a.Role().CanManageMembers() || a.Restricted() {
		api.AbortProblem(c, 403, "insufficient_permissions", "Insufficient permissions", "Only unrestricted workspace owners and admins can manage access grants.")
		return
	}
	var request struct {
		AccessScope      json.RawMessage `json:"accessScope"`
		ExpectedRevision *int64          `json:"expectedRevision"`
	}
	if !decodeRequest(c, &request) {
		return
	}
	if len(request.AccessScope) == 0 || request.ExpectedRevision == nil || *request.ExpectedRevision < 0 {
		api.WriteProblem(c, 400, "invalid_request", "Invalid request", "accessScope and expectedRevision are required; use null to restore unrestricted access.")
		return
	}
	var scope *models.ResourceAccessScope
	decoder := json.NewDecoder(bytes.NewReader(request.AccessScope))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&scope); err != nil {
		api.WriteProblem(c, 400, "invalid_request", "Invalid request", "Provide explicit environment and namespace grants.")
		return
	}
	service, ok := h.application.(membershipScopeApplication)
	if !ok {
		api.WriteProblem(c, 503, "scope_unavailable", "Scope unavailable", "Access grants cannot be updated.")
		return
	}
	result, err := service.SetMembershipAccessScope(c.Request.Context(), a.UserID(), a.WorkspaceID(), member, scope, *request.ExpectedRevision)
	if err != nil {
		h.writeError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, result)
}
