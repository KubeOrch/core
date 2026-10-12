package handlers

import (
	"context"
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAgentInstallationPreviewScopeAndSecretRedaction(t *testing.T) {
	workspace, environment := primitive.NewObjectID(), primitive.NewObjectID()
	store := services.NewMemoryAgentStore()
	s := services.NewAgentRegistrationService(store)
	r, secret, err := s.CreateScopedContext(context.Background(), workspace, environment, "observed", "agent", []string{"observe"}, []models.AgentResource{{Version: "v1", Resource: "pods"}})
	require.NoError(t, err)
	input := agentInstallationRequest{Endpoint: "https://agent.example.test/v1", ReleaseName: "kubeorch", InstallationNamespace: "agent-install", ImageRepository: "registry.example.test/team/agent", ImageDigest: "sha256:" + strings.Repeat("a", 64), TLSSecretName: "agent-tls", EnrollmentSecretName: "agent-enrollment", ControlPlaneCIDRs: []string{"192.0.2.1/32"}, ControlPlanePort: 443, KubeAPICIDRs: []string{"192.0.2.2/32"}, KubeAPIPort: 6443}
	for _, role := range []models.MembershipRole{models.MembershipRoleOwner, models.MembershipRoleAdmin, models.MembershipRoleOperator, models.MembershipRoleViewer} {
		router := agentManagementRouter(s, role, nil)
		body, _ := json.Marshal(input)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/api/workspaces/"+workspace.Hex()+"/agent-registrations/"+r.ID.Hex()+"/installation-preview", strings.NewReader(string(body))))
		if role.CanManageMembers() {
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), "agent-tls")
			require.Contains(t, w.Body.String(), "observed")
			require.NotContains(t, w.Body.String(), secret)
			require.NotContains(t, w.Body.String(), "ClusterRole")
			require.NotContains(t, w.Body.String(), "secrets")
		} else {
			require.Equal(t, 403, w.Code)
		}
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	}
	stored, _ := store.GetRegistration(r.ID)
	stored.Capabilities = []string{"resources.read"}
	require.NoError(t, store.PutRegistration(stored))
	router := agentManagementRouter(s, models.MembershipRoleOwner, nil)
	body, _ := json.Marshal(input)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("POST", "/api/workspaces/"+workspace.Hex()+"/agent-registrations/"+r.ID.Hex()+"/installation-preview", strings.NewReader(string(body))))
	require.Equal(t, 400, w.Code)
	require.Contains(t, w.Body.String(), "observe_capability_required")
}
