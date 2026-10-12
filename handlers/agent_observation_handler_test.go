package handlers_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KubeOrch/core/handlers"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestObservationRouteRequiresVerifiedIdentityAndBearerAndStrictBody(t *testing.T) {
	agents := services.NewMemoryAgentStore()
	registrationService := services.NewAgentRegistrationService(agents)
	reg, secret, err := registrationService.Create(primitive.NewObjectID(), primitive.NewObjectID(), "team-a", "test", []string{"observe"})
	if err != nil {
		t.Fatal(err)
	}
	session, credential, err := registrationService.EnrollCredential(reg.ID, secret)
	if err != nil {
		t.Fatal(err)
	}
	service := services.NewAgentObservationService(agents, repositories.NewMemoryAgentObservationStore())
	batch := models.AgentObservationBatch{WorkspaceID: reg.WorkspaceID.Hex(), EnvironmentID: reg.EnvironmentID.Hex(), Capability: "observe", Sequence: 1, Snapshot: true}
	body, _ := json.Marshal(batch)
	for _, tc := range []struct {
		name       string
		verify     handlers.AgentObservationIdentityVerifier
		credential string
		body       []byte
		status     int
	}{
		{"missing cert", nil, credential, body, 401},
		{"unverified cert", func(*http.Request) (primitive.ObjectID, error) {
			return primitive.NilObjectID, errors.New("unverified")
		}, credential, body, 401},
		{"wrong cert", func(*http.Request) (primitive.ObjectID, error) { return primitive.NewObjectID(), nil }, credential, body, 401},
		{"wrong bearer", func(*http.Request) (primitive.ObjectID, error) { return reg.ID, nil }, "wrong", body, 401},
		{"unknown payload", func(*http.Request) (primitive.ObjectID, error) { return reg.ID, nil }, credential, append(append([]byte(nil), body[:len(body)-1]...), []byte(`,"unknown":1}`)...), 400},
		{"valid", func(*http.Request) (primitive.ObjectID, error) { return reg.ID, nil }, credential, body, 200},
		{"replay", func(*http.Request) (primitive.ObjectID, error) { return reg.ID, nil }, credential, body, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			handler := handlers.NewAgentObservationHandler(service, tc.verify)
			router.POST("/agent-sessions/:sessionId/observations", handler.Ingest)
			request := httptest.NewRequest("POST", "/agent-sessions/"+session.ID.Hex()+"/observations", bytes.NewReader(tc.body))
			request.Header.Set("Authorization", "Bearer "+tc.credential)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("got %d expected %d: %s", response.Code, tc.status, response.Body.String())
			}
			if bytes.Contains(response.Body.Bytes(), []byte(credential)) {
				t.Fatal("credential echoed by response")
			}
		})
	}
}
