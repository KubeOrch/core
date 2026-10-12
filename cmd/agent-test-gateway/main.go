//go:build integration

// A disposable acceptance fixture, excluded from normal/release builds. It
// serves the real mTLS router backed by process-local stores; never deploy it.
package main

import (
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/agenttransport"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/routes"
	"github.com/KubeOrch/core/services"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	id, err := primitive.ObjectIDFromHex(os.Getenv("FIXTURE_REGISTRATION_ID"))
	if err != nil {
		panic("invalid fixture ID")
	}
	secret, err := os.ReadFile("/fixture/enrollment-token")
	if err != nil {
		panic("fixture secret unavailable")
	}
	store := services.NewMemoryAgentStore()
	now := time.Now()
	if err = store.PutRegistration(models.AgentRegistration{ID: id, WorkspaceID: primitive.NewObjectID(), EnvironmentID: primitive.NewObjectID(), Namespace: os.Getenv("FIXTURE_NAMESPACE"), Name: "acceptance", Status: models.AgentPending, Capabilities: []string{"observe"}, Resources: []models.AgentResource{{Version: "v1", Resource: "configmaps"}}, SecretHash: services.HashAgentSecret(strings.TrimSpace(string(secret))), EnrollmentExpiresAt: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now}); err != nil {
		panic("registration fixture unavailable")
	}
	conf, err := agenttransport.ServerTLSConfig("/fixture/server.crt", "/fixture/server.key", "/fixture/ca.crt")
	if err != nil {
		panic("fixture TLS unavailable")
	}
	observations := services.NewAgentObservationService(store, repositories.NewMemoryAgentObservationStore())
	s := &http.Server{Addr: ":8443", TLSConfig: conf, Handler: routes.NewAgentMTLSRouter(services.NewAgentRegistrationService(store), observations), ReadHeaderTimeout: 5 * time.Second}
	if err = s.ListenAndServeTLS("", ""); err != nil {
		panic("fixture server stopped")
	}
}
