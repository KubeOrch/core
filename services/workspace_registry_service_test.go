package services

import (
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"strings"
	"testing"
)

func workspaceRegistryRequest(origin string) WorkspaceRegistryRequest {
	req := WorkspaceRegistryRequest{Name: "Registry fixture", RegistryType: models.RegistryTypeCustom, RegistryURL: origin}
	req.Credentials.Username = "private-registry-user"
	req.Credentials.Password = "private-registry-token"
	return req
}
func TestWorkspaceRegistryEncryptionBindsFullIdentityAndOrigin(t *testing.T) {
	cipher, err := NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
	require.NoError(t, err)
	s := NewWorkspaceRegistryService(nil, cipher)
	row := models.WorkspaceRegistry{ID: primitive.NewObjectID(), WorkspaceID: primitive.NewObjectID(), CreatedBy: primitive.NewObjectID(), RegistryType: models.RegistryTypeCustom, RegistryURL: "https://approved.example"}
	req := workspaceRegistryRequest(row.RegistryURL)
	row.EncryptedConfig, err = s.seal(row, req)
	require.NoError(t, err)
	values, err := s.open(row)
	require.NoError(t, err)
	require.Equal(t, req.Credentials.Password, values["password"])
	for _, mutate := range []func(*models.WorkspaceRegistry){func(r *models.WorkspaceRegistry) { r.ID = primitive.NewObjectID() }, func(r *models.WorkspaceRegistry) { r.WorkspaceID = primitive.NewObjectID() }, func(r *models.WorkspaceRegistry) { r.CreatedBy = primitive.NewObjectID() }, func(r *models.WorkspaceRegistry) { r.RegistryType = models.RegistryTypeGHCR }, func(r *models.WorkspaceRegistry) { r.RegistryURL = "https://other.example" }} {
		copied := row
		mutate(&copied)
		_, err = s.open(copied)
		require.ErrorIs(t, err, ErrRegistryEncryption)
	}
	raw, err := json.Marshal(workspaceRegistryDTO(row))
	require.NoError(t, err)
	require.NotContains(t, string(raw), req.Credentials.Username)
	require.NotContains(t, string(raw), req.Credentials.Password)
	require.NotContains(t, string(raw), "encryptedConfig")
	_, err = NewWorkspaceRegistryService(nil, UnconfiguredCredentialCipher{}).seal(row, req)
	require.ErrorIs(t, err, ErrRegistryEncryption)
	legacy := row
	legacy.Credentials = &models.RegistryCredentials{Password: "plaintext"}
	_, err = s.open(legacy)
	require.ErrorIs(t, err, ErrRegistryLegacy)
	legacy.RegistryURL = "https://user:password@example.com/?token=secret"
	require.Empty(t, workspaceRegistryDTO(legacy).RegistryURL)
}

func TestWorkspaceRegistryFailsClosedForUnapprovedOrUnsupportedInputs(t *testing.T) {
	t.Setenv("REGISTRY_ALLOWED_ORIGINS", "https://approved.example,http://127.0.0.1:12345")
	for _, origin := range []string{"https://user:pass@approved.example", "https://approved.example/?token=secret", "https://approved.example/v2/", "http://169.254.169.254", "https://unapproved.example", "https://approved.example?", "file:///secret", "https://approved.example/#secret"} {
		_, err := normalizeRegistryRequest(workspaceRegistryRequest(origin))
		require.ErrorIs(t, err, ErrRegistryInvalid, origin)
	}
	for _, kind := range []models.RegistryType{models.RegistryTypeGCR, models.RegistryTypeACR, models.RegistryTypeECR, "unknown"} {
		req := workspaceRegistryRequest("https://approved.example")
		req.RegistryType = kind
		_, err := normalizeRegistryRequest(req)
		require.ErrorIs(t, err, ErrRegistryInvalid)
	}
	req := workspaceRegistryRequest("https://approved.example")
	req.Credentials.Username = "user:spoof"
	_, err := normalizeRegistryRequest(req)
	require.ErrorIs(t, err, ErrRegistryInvalid)
	req = workspaceRegistryRequest("https://approved.example")
	req.Credentials.Password = strings.Repeat("x", 8193)
	_, err = normalizeRegistryRequest(req)
	require.ErrorIs(t, err, ErrRegistryInvalid)
}
