package handlers

import (
	"context"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"testing"
)

type handlerContextStore struct{ app models.Application }

func (s handlerContextStore) GetApplication(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Application, error) {
	return &s.app, nil
}
func (s handlerContextStore) GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error) {
	return &models.Environment{ID: s.app.EnvironmentID, WorkspaceID: s.app.WorkspaceID}, nil
}
func TestContextReadAuditFailureDisclosesNoContext(t *testing.T) {
	w, u, id, e := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	store := handlerContextStore{models.Application{ID: id, WorkspaceID: w, EnvironmentID: e, Name: "must-not-disclose", DesiredState: map[string]any{}}}
	audit := &auditRecorderStub{failAt: 1}
	h := &ReadOnlyContextHandler{Service: services.NewReadOnlyContextService(store, nil), Audit: audit}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("userID", u.Hex()) })
	members := stubWorkspaceMembershipResolver{find: func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive}, true, nil
	}}
	r.GET("/v1/api/workspaces/:workspaceId/applications/:applicationId/context", middleware.WorkspaceAuthorizationMiddleware(members), middleware.WorkspaceRoleMiddleware(), h.Context)
	out := httptest.NewRecorder()
	r.ServeHTTP(out, httptest.NewRequest("GET", "/v1/api/workspaces/"+w.Hex()+"/applications/"+id.Hex()+"/context", nil))
	require.Equal(t, 503, out.Code, out.Body.String())
	require.NotContains(t, out.Body.String(), "must-not-disclose")
	require.NotContains(t, out.Body.String(), "kubeorch.context.v1")
	require.Len(t, audit.events, 1)
	require.Equal(t, id, audit.events[0].ResourceID)
	require.Equal(t, "application.context_read", audit.events[0].Action)
}
