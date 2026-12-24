package handlers

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/agenttransport"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestRealMTLSObservationEnrollmentGrantRedactionReplayAndRevocation(t *testing.T) {
	agents := services.NewMemoryAgentStore()
	registrationService := services.NewAgentRegistrationService(agents)
	reg, secret, err := registrationService.Create(primitive.NewObjectID(), primitive.NewObjectID(), "team-a", "observe", []string{"observe"})
	require.NoError(t, err)
	roots, serverCert, clientCert := agentTLSFixtures(t, agenttransport.IdentityPrefix+reg.ID.Hex())
	observations := services.NewAgentObservationService(agents, repositories.NewMemoryAgentObservationStore())
	router := gin.New()
	h := NewAgentRegistrationHandler(registrationService)
	observationHandler := NewAgentObservationHandler(observations, agenttransport.RegistrationIdentity)
	router.POST("/v1/api/agent-registrations/:registrationId/enroll", h.Enroll)
	router.POST("/v1/api/agent-sessions/:sessionId/observations", observationHandler.Ingest)
	server := httptest.NewUnstartedServer(router)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCert}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	server.StartTLS()
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{clientCert}}}}
	post := func(path, bearer string, body any) (int, []byte) {
		encoded, _ := json.Marshal(body)
		request, err := http.NewRequest("POST", server.URL+path, bytes.NewReader(encoded))
		require.NoError(t, err)
		request.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		response, err := client.Do(request)
		require.NoError(t, err)
		defer func() { _ = response.Body.Close() }()
		raw, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		return response.StatusCode, raw
	}
	code, raw := post("/v1/api/agent-registrations/"+reg.ID.Hex()+"/enroll", "", map[string]string{"secret": secret})
	require.Equal(t, 200, code, string(raw))
	var enrolled struct {
		Session    models.AgentSession `json:"session"`
		Credential string              `json:"credential"`
	}
	require.NoError(t, json.Unmarshal(raw, &enrolled))
	require.Equal(t, reg.EnvironmentID, enrolled.Session.EnvironmentID)
	require.Equal(t, "team-a", enrolled.Session.Namespace)
	require.NotEmpty(t, enrolled.Session.Resources)
	batch := models.AgentObservationBatch{WorkspaceID: reg.WorkspaceID.Hex(), EnvironmentID: reg.EnvironmentID.Hex(), Capability: "observe", Sequence: 1, Snapshot: true, Events: []models.AgentObservationEvent{{Type: "ADDED", Object: models.AgentObservedObject{GroupVersion: "v1", Resource: "secrets", Namespace: "team-a", Name: "database", Fields: map[string]any{"data": map[string]any{"arbitrary": "sensitive-value"}, "phase": "Running"}}}}}
	path := "/v1/api/agent-sessions/" + enrolled.Session.ID.Hex() + "/observations"
	code, raw = post(path, enrolled.Credential, batch)
	require.Equal(t, 200, code, string(raw))
	require.NotContains(t, string(raw), enrolled.Credential)
	state, err := observations.Get(t.Context(), reg.WorkspaceID, reg.EnvironmentID, reg.ID)
	require.NoError(t, err)
	encoded, _ := json.Marshal(state)
	require.False(t, strings.Contains(string(encoded), "sensitive-value"))
	code, _ = post(path, enrolled.Credential, batch)
	require.Equal(t, 409, code)
	batch.Sequence = 2
	batch.Events[0].Object.Namespace = "team-b"
	code, _ = post(path, enrolled.Credential, batch)
	require.Equal(t, 403, code)
	require.NoError(t, registrationService.Revoke(reg.ID))
	batch.Events = nil
	code, _ = post(path, enrolled.Credential, batch)
	require.Equal(t, 401, code)
}
