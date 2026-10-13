package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func workspaceRegistryMongo(t *testing.T) (*WorkspaceRegistryService, *mongo.Collection) {
	t.Helper()
	uri := os.Getenv("REGISTRY_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set REGISTRY_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("registry_test_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	cipher, err := NewAESCredentialCipher([]byte("01234567890123456789012345678901"))
	require.NoError(t, err)
	coll := db.Collection("registries")
	return NewWorkspaceRegistryService(repositories.NewWorkspaceRegistryRepositoryWithCollection(coll), cipher), coll
}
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
func TestWorkspaceRegistryMongoCASReplayTenantAndMigration(t *testing.T) {
	s, coll := workspaceRegistryMongo(t)
	origin := "http://127.0.0.1:12345"
	t.Setenv("REGISTRY_ALLOWED_ORIGINS", origin)
	scope := models.RegistryScope{WorkspaceID: primitive.NewObjectID(), UserID: primitive.NewObjectID()}
	req := workspaceRegistryRequest(origin)
	first, err := s.Create(t.Context(), scope, "registry-create-fixture", req)
	require.NoError(t, err)
	id, _ := primitive.ObjectIDFromHex(first.ID)
	var stored bson.M
	require.NoError(t, coll.FindOne(t.Context(), bson.M{"_id": id}).Decode(&stored))
	raw, err := bson.MarshalExtJSON(stored, false, false)
	require.NoError(t, err)
	require.NotContains(t, string(raw), req.Credentials.Username)
	require.NotContains(t, string(raw), req.Credentials.Password)
	require.NotContains(t, stored, "credentials")
	_, err = s.Get(t.Context(), models.RegistryScope{WorkspaceID: primitive.NewObjectID(), UserID: scope.UserID}, id)
	require.ErrorIs(t, err, models.ErrRegistryNotFound)
	_, err = s.Get(t.Context(), models.RegistryScope{UserID: scope.UserID}, id)
	require.ErrorIs(t, err, models.ErrRegistryNotFound)
	replayed, err := NewWorkspaceRegistryService(s.store, s.cipher).Create(t.Context(), scope, "registry-create-fixture", req)
	require.NoError(t, err)
	require.True(t, replayed.CreateReplayed)
	replayed.CreateReplayed = false
	require.Equal(t, first, replayed)
	changed := req
	changed.Credentials.Password = "rotated-registry-token"
	_, err = s.Create(t.Context(), scope, "registry-create-fixture", changed)
	require.ErrorIs(t, err, models.ErrRegistryConflict)
	updated, err := s.Update(t.Context(), scope, id, first.Revision, changed)
	require.NoError(t, err)
	require.EqualValues(t, 2, updated.Revision)
	var wg sync.WaitGroup
	outcomes := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Update(t.Context(), scope, id, updated.Revision, req)
			outcomes <- err
		}()
	}
	wg.Wait()
	close(outcomes)
	success, conflict := 0, 0
	for err := range outcomes {
		if err == nil {
			success++
		} else if errors.Is(err, models.ErrRegistryConflict) {
			conflict++
		} else {
			require.NoError(t, err)
		}
	}
	require.Equal(t, 1, success)
	require.Equal(t, 1, conflict)
	current, err := s.Get(t.Context(), scope, id)
	require.NoError(t, err)
	require.NoError(t, s.Revoke(t.Context(), scope, id, current.Revision))
	_, err = s.Create(t.Context(), scope, "registry-create-fixture", req)
	require.ErrorIs(t, err, models.ErrRegistryConflict)
	_, err = s.Get(t.Context(), scope, id)
	require.ErrorIs(t, err, models.ErrRegistryNotFound)
	legacyID := primitive.NewObjectID()
	_, err = coll.InsertOne(t.Context(), models.WorkspaceRegistry{ID: legacyID, CreatedBy: scope.UserID, Name: "Legacy", RegistryType: models.RegistryTypeCustom, RegistryURL: origin, Credentials: &models.RegistryCredentials{Password: "unsafe-legacy-secret"}, CreatedAt: time.Now()})
	require.NoError(t, err)
	_, err = s.Migrate(t.Context(), models.RegistryScope{WorkspaceID: scope.WorkspaceID, UserID: primitive.NewObjectID()}, legacyID, 0, req)
	require.ErrorIs(t, err, models.ErrRegistryNotFound)
	migrated, err := s.Migrate(t.Context(), scope, legacyID, 0, req)
	require.NoError(t, err)
	require.Equal(t, scope.WorkspaceID.Hex(), migrated.WorkspaceID)
	require.EqualValues(t, 1, migrated.Revision)
	_, err = s.Get(t.Context(), models.RegistryScope{UserID: scope.UserID}, legacyID)
	require.ErrorIs(t, err, models.ErrRegistryNotFound)
	_, err = s.Migrate(t.Context(), models.RegistryScope{WorkspaceID: primitive.NewObjectID(), UserID: scope.UserID}, legacyID, 1, req)
	require.ErrorIs(t, err, models.ErrRegistryNotFound)
	_, err = s.Update(t.Context(), models.RegistryScope{UserID: scope.UserID}, legacyID, 1, req)
	require.ErrorIs(t, err, models.ErrRegistryNotFound)
	require.NoError(t, coll.FindOne(t.Context(), bson.M{"_id": legacyID}).Decode(&stored))
	require.NotContains(t, stored, "credentials")
}
func TestWorkspaceRegistryMongoTestAndBuildClaimsFenceAllCoreInstances(t *testing.T) {
	s, _ := workspaceRegistryMongo(t)
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(401)
			return
		}
		if user != "private-registry-user" || password != "private-registry-token" {
			w.WriteHeader(401)
			return
		}
		close(started)
		<-release
		w.WriteHeader(500)
		_, _ = w.Write([]byte("private-registry-token"))
	}))
	defer server.Close()
	t.Setenv("REGISTRY_ALLOWED_ORIGINS", server.URL)
	scope := models.RegistryScope{WorkspaceID: primitive.NewObjectID(), UserID: primitive.NewObjectID()}
	req := workspaceRegistryRequest(server.URL)
	dto, err := s.Create(t.Context(), scope, "registry-test-claim-fixture", req)
	require.NoError(t, err)
	id, _ := primitive.ObjectIDFromHex(dto.ID)
	other := NewWorkspaceRegistryService(s.store, s.cipher)
	done := make(chan error, 1)
	go func() { done <- s.Test(t.Context(), scope, id, dto.Revision, "test-claim-fixture") }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("actual registry probe not started")
	}
	_, err = other.Update(t.Context(), scope, id, dto.Revision+1, req)
	require.ErrorIs(t, err, models.ErrRegistryConflict)
	require.ErrorIs(t, other.Revoke(t.Context(), scope, id, dto.Revision+1), models.ErrRegistryConflict)
	require.ErrorIs(t, other.Test(t.Context(), scope, id, dto.Revision+1, "different-test-key"), models.ErrRegistryConflict)
	close(release)
	err = <-done
	require.ErrorIs(t, err, ErrRegistryAuthentication)
	require.NotContains(t, err.Error(), req.Credentials.Password)
	require.ErrorIs(t, other.Test(t.Context(), scope, id, dto.Revision, "test-claim-fixture"), models.ErrRegistryConflict)
	require.ErrorIs(t, other.Test(t.Context(), scope, id, dto.Revision+1, "test-claim-fixture"), models.ErrRegistryConflict)
	current, err := s.Get(t.Context(), scope, id)
	require.NoError(t, err)
	require.EqualValues(t, 2, current.Revision)
	require.Equal(t, models.RegistryStatusError, current.Status)
	ref := models.BuildCredentialReference{Kind: "registry", ID: id.Hex(), Revision: current.Revision}
	inside := false
	err = s.WithBuildRegistry(t.Context(), scope.WorkspaceID, scope.UserID, ref, func(ctx context.Context, credential RegistryBuildCredential) error {
		inside = true
		require.Equal(t, req.Credentials.Password, credential.Password)
		require.Equal(t, current.Revision, credential.Revision)
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.LessOrEqual(t, time.Until(deadline), 10*time.Minute)
		_, err := other.Update(t.Context(), scope, id, current.Revision, req)
		require.ErrorIs(t, err, models.ErrRegistryConflict)
		require.ErrorIs(t, other.Revoke(t.Context(), scope, id, current.Revision), models.ErrRegistryConflict)
		return errors.New("fixture build failure")
	})
	require.True(t, inside)
	require.EqualError(t, err, "fixture build failure")
	_, err = s.Update(t.Context(), scope, id, current.Revision, req)
	require.NoError(t, err)
	err = s.WithBuildRegistry(t.Context(), scope.WorkspaceID, scope.UserID, ref, func(context.Context, RegistryBuildCredential) error {
		t.Fatal("stale reference reached callback")
		return nil
	})
	require.ErrorIs(t, err, models.ErrRegistryConflict)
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
