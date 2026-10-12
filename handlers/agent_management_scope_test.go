package handlers

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type agentEnvironmentStub struct{ environment *models.Environment }

func (s agentEnvironmentStub) GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error) {
	if s.environment == nil {
		return nil, errors.New("not found")
	}
	return s.environment, nil
}

func agentManagementRouter(svc *services.AgentRegistrationService, role models.MembershipRole, environment *models.Environment) *gin.Engine {
	r := gin.New()
	actor := primitive.NewObjectID()
	r.Use(func(c *gin.Context) { c.Set("userID", actor.Hex()) })
	h := NewAgentRegistrationHandler(svc)
	h.Environments = agentEnvironmentStub{environment}
	g := r.Group("/api/workspaces/:workspaceId")
	g.Use(middleware.WorkspaceAuthorizationMiddleware(stubWorkspaceMembershipResolver{find: func(_ context.Context, w, u primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: role, Status: models.MembershipStatusActive}, true, nil
	}}))
	g.POST("/agent-registrations", h.Create)
	g.POST("/agent-registrations/:registrationId/revoke", h.Revoke)
	g.POST("/agent-registrations/:registrationId/installation-preview", h.InstallationPreview)
	return r
}

func TestAgentManagementOwnerAdminOnlyAndCrossWorkspaceRevoke(t *testing.T) {
	for _, role := range []models.MembershipRole{models.MembershipRoleOwner, models.MembershipRoleAdmin, models.MembershipRoleOperator, models.MembershipRoleMember, models.MembershipRoleViewer} {
		t.Run(string(role), func(t *testing.T) {
			svc := services.NewAgentRegistrationService(services.NewMemoryAgentStore())
			workspace := primitive.NewObjectID()
			r := agentManagementRouter(svc, role, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("POST", "/api/workspaces/"+workspace.Hex()+"/agent-registrations", strings.NewReader(`{"name":"agent","namespace":"ns","capabilities":["observe"]}`)))
			expected := 403
			if role.CanManageMembers() {
				expected = 201
			}
			require.Equal(t, expected, w.Code, w.Body.String())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		})
	}
	store := services.NewMemoryAgentStore()
	svc := services.NewAgentRegistrationService(store)
	foreign, _, err := svc.Create(primitive.NewObjectID(), primitive.NilObjectID, "ns", "foreign", []string{"observe"})
	require.NoError(t, err)
	router := agentManagementRouter(svc, models.MembershipRoleAdmin, nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("POST", "/api/workspaces/"+primitive.NewObjectID().Hex()+"/agent-registrations/"+foreign.ID.Hex()+"/revoke", nil))
	require.Equal(t, 404, w.Code)
	stored, _ := store.GetRegistration(foreign.ID)
	require.Equal(t, models.AgentPending, stored.Status)
}

func TestAgentCreateRejectsForeignEnvironmentAndUnknownFields(t *testing.T) {
	workspace := primitive.NewObjectID()
	env := &models.Environment{ID: primitive.NewObjectID(), WorkspaceID: primitive.NewObjectID()}
	svc := services.NewAgentRegistrationService(services.NewMemoryAgentStore())
	router := agentManagementRouter(svc, models.MembershipRoleOwner, env)
	for _, tt := range []struct {
		body string
		code int
	}{{`{"name":"agent","namespace":"ns","capabilities":["observe"],"environmentId":"` + env.ID.Hex() + `"}`, 404}, {`{"name":"agent","namespace":"ns","capabilities":["observe"],"unknownSecret":"x"}`, 400}} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/api/workspaces/"+workspace.Hex()+"/agent-registrations", strings.NewReader(tt.body)))
		require.Equal(t, tt.code, w.Code, w.Body.String())
		require.Equal(t, "application/problem+json", w.Header().Get("Content-Type"))
	}
}
