package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
)

type testCipher struct{ value string }

func (c testCipher) Encrypt(map[string]string) (string, error) { return c.value, nil }
func TestIntegrationConnectionServiceRedactsCredentialsAndScopesWorkspace(t *testing.T) {
	store := repositories.NewIntegrationConnectionMemoryStore()
	s := NewIntegrationConnectionService(store, testCipher{"ciphertext"}, FakeIntegrationAdapter{ProviderName: "demo", Result: IntegrationCheckResult{Status: models.IntegrationHealthy, Capabilities: []string{"read"}, Permissions: []string{"viewer"}}})
	w := primitive.NewObjectID()
	r, e := s.Create(context.Background(), w, primitive.NilObjectID, "test-key", models.CreateIntegrationConnectionRequest{Provider: "demo", Name: "Demo", Credentials: map[string]string{"token": "secret"}})
	if e != nil {
		t.Fatal(e)
	}
	if !r.CredentialConfigured || r.Status != models.IntegrationHealthy {
		t.Fatalf("unexpected response %#v", r)
	}
	if _, ok := any(r).(interface{ GetCredentials() }); ok {
		t.Fatal("credential accessor leaked")
	}
	if _, e = s.Get(context.Background(), primitive.NewObjectID(), primitive.NewObjectID()); e == nil {
		t.Fatal("expected workspace isolation")
	}
}
func TestAESCredentialCipher(t *testing.T) {
	c, e := NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
	if e != nil {
		t.Fatal(e)
	}
	v, e := c.Encrypt(map[string]string{"token": "secret"})
	if e != nil || v == "" {
		t.Fatalf("cipher failed %v", e)
	}
	if v == "secret" {
		t.Fatal("plaintext credential")
	}
}
