package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/utils/config"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var (
	ErrRegistryInvalid        = errors.New("invalid registry configuration")
	ErrRegistryEncryption     = errors.New("registry encryption unavailable")
	ErrRegistryLegacy         = errors.New("replace legacy registry credentials")
	ErrRegistryAuthentication = errors.New("registry authentication failed")
	ErrRegistryActor          = errors.New("current unrestricted workspace owner or admin required")
)

type WorkspaceRegistryRequest struct {
	Name         string              `json:"name"`
	RegistryType models.RegistryType `json:"registryType"`
	RegistryURL  string              `json:"registryUrl,omitempty"`
	Credentials  struct {
		Username string `json:"username"`
		Password string `json:"password"`
	} `json:"credentials"`
}
type WorkspaceRegistryResponse struct {
	CreateReplayed                bool                  `json:"-"`
	ID                            string                `json:"id"`
	WorkspaceID                   string                `json:"workspaceId,omitempty"`
	Name                          string                `json:"name"`
	RegistryType                  models.RegistryType   `json:"registryType"`
	RegistryURL                   string                `json:"registryUrl"`
	Status                        models.RegistryStatus `json:"status"`
	Revision                      int64                 `json:"revision"`
	IsDefault                     bool                  `json:"isDefault"`
	CredentialsConfigured         bool                  `json:"credentialsConfigured"`
	RequiresCredentialReplacement bool                  `json:"requiresCredentialReplacement"`
	LastCheck                     *time.Time            `json:"lastCheck,omitempty"`
	CreatedAt                     time.Time             `json:"createdAt"`
	UpdatedAt                     time.Time             `json:"updatedAt"`
}
type WorkspaceRegistryStore interface {
	Insert(context.Context, models.WorkspaceRegistry) error
	Find(context.Context, models.RegistryScope, primitive.ObjectID) (models.WorkspaceRegistry, error)
	List(context.Context, models.RegistryScope) ([]models.WorkspaceRegistry, error)
	Swap(context.Context, models.RegistryScope, int64, models.WorkspaceRegistry) error
	Claim(context.Context, models.RegistryScope, primitive.ObjectID, int64, string, string, bool) (models.WorkspaceRegistry, error)
	Release(context.Context, primitive.ObjectID, string, models.RegistryStatus, bool) error
}
type WorkspaceRegistryService struct {
	store     WorkspaceRegistryStore
	cipher    CredentialCipher
	decrypt   CredentialDecryptor
	authorize func(context.Context, models.RegistryScope) error
	probe     func(context.Context, models.WorkspaceRegistry, map[string]string) error
	policy    func(context.Context, models.RegistryScope) (func(), error)
}

func NewWorkspaceRegistryService(store WorkspaceRegistryStore, cipher CredentialCipher) *WorkspaceRegistryService {
	d, _ := cipher.(CredentialDecryptor)
	return &WorkspaceRegistryService{store: store, cipher: cipher, decrypt: d, authorize: func(_ context.Context, scope models.RegistryScope) error {
		if scope.UserID.IsZero() {
			return ErrRegistryActor
		}
		return nil
	}, probe: probeWorkspaceRegistry}
}
func configuredWorkspaceRegistries() *WorkspaceRegistryService {
	var cipher CredentialCipher = UnconfiguredCredentialCipher{}
	if key := config.GetEncryptionKey(); key != "" {
		digest := sha256.Sum256([]byte(key))
		cipher, _ = NewAESCredentialCipher(digest[:])
	}
	s := NewWorkspaceRegistryService(repositories.NewWorkspaceRegistryRepository(), cipher)
	s.authorize = func(ctx context.Context, scope models.RegistryScope) error {
		if scope.UserID.IsZero() {
			return ErrRegistryActor
		}
		if scope.WorkspaceID.IsZero() {
			return nil
		}
		member, found, err := repositories.NewWorkspaceRepository().FindMembership(ctx, scope.WorkspaceID, scope.UserID)
		if err != nil || !found || member.WorkspaceID != scope.WorkspaceID || member.UserID != scope.UserID || member.Status != models.MembershipStatusActive || !member.Role.CanManageMembers() || member.AccessScope != nil {
			return ErrRegistryActor
		}
		return nil
	}
	s.policy = func(ctx context.Context, scope models.RegistryScope) (func(), error) {
		if scope.WorkspaceID.IsZero() {
			return func() {}, nil
		}
		claim := primitive.NewObjectID()
		repo := repositories.NewWorkspaceRepository()
		if err := repo.AcquireBuildPublicationPolicy(ctx, scope.WorkspaceID, scope.UserID, claim); err != nil {
			if errors.Is(err, repositories.ErrBuildPublicationConflict) {
				return nil, models.ErrRegistryConflict
			}
			return nil, err
		}
		return func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = repo.ReleaseBuildPublicationPolicy(cleanup, scope.WorkspaceID, claim)
		}, nil
	}
	return s
}

// Every management mutation and test is a bounded current-policy critical
// section. A concurrent membership demotion cannot authorize a stale write.
func (s *WorkspaceRegistryService) begin(ctx context.Context, scope models.RegistryScope) (context.Context, func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	if err := s.authorize(ctx, scope); err != nil {
		cancel()
		return ctx, nil, err
	}
	release := func() {}
	if s.policy != nil {
		var err error
		release, err = s.policy(ctx, scope)
		if err != nil {
			cancel()
			return ctx, nil, err
		}
	}
	return ctx, func() { defer cancel(); release() }, nil
}

func GetWorkspaceRegistryService() *WorkspaceRegistryService {
	return configuredWorkspaceRegistries()
}
func registryBinding(row models.WorkspaceRegistry) string {
	return "registry:v1:" + row.ID.Hex() + ":" + row.CreatedBy.Hex() + ":" + row.WorkspaceID.Hex() + ":" + string(row.RegistryType) + ":" + row.RegistryURL
}
func registryReceiptBinding(row models.WorkspaceRegistry) string {
	return "registry-create:v1:" + row.ID.Hex() + ":" + row.CreatedBy.Hex() + ":" + row.WorkspaceID.Hex()
}
func workspaceRegistryDTO(row models.WorkspaceRegistry) WorkspaceRegistryResponse {
	w := ""
	if !row.WorkspaceID.IsZero() {
		w = row.WorkspaceID.Hex()
	}
	replace := row.EncryptedConfig == "" || row.Credentials != nil
	status := row.Status
	if replace {
		status = models.RegistryStatusUnknown
	}
	origin := row.RegistryURL
	// Legacy arbitrary URLs may contain embedded secrets. Only safe metadata is returned.
	if replace {
		origin = safeLegacyRegistryOrigin(row.RegistryType, row.RegistryURL)
	}
	dto := WorkspaceRegistryResponse{ID: row.ID.Hex(), WorkspaceID: w, Name: row.Name, RegistryType: row.RegistryType, RegistryURL: origin, Status: status, Revision: row.Revision, IsDefault: row.IsDefault, CredentialsConfigured: !replace, RequiresCredentialReplacement: replace, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	if !row.LastCheck.IsZero() {
		checked := row.LastCheck
		dto.LastCheck = &checked
	}
	return dto
}
func normalizeRegistryRequest(req WorkspaceRegistryRequest) (WorkspaceRegistryRequest, error) {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 120 || strings.ContainsAny(req.Name, "\r\n") || req.Credentials.Username == "" || len(req.Credentials.Username) > 256 || strings.ContainsAny(req.Credentials.Username, ":\r\n") || req.Credentials.Password == "" || len(req.Credentials.Password) > 8192 || strings.ContainsAny(req.Credentials.Password, "\r\n") {
		return req, ErrRegistryInvalid
	}
	switch req.RegistryType {
	case models.RegistryTypeDockerHub:
		if req.RegistryURL != "" && req.RegistryURL != "https://docker.io" {
			return req, ErrRegistryInvalid
		}
		req.RegistryURL = "https://docker.io"
	case models.RegistryTypeGHCR:
		if req.RegistryURL != "" && req.RegistryURL != "https://ghcr.io" {
			return req, ErrRegistryInvalid
		}
		req.RegistryURL = "https://ghcr.io"
	case models.RegistryTypeCustom:
		target, _, err := registryOriginPolicy(req.RegistryURL)
		if err != nil {
			return req, err
		}
		req.RegistryURL = target.String()
	default:
		return req, ErrRegistryInvalid
	}
	return req, nil
}
func (s *WorkspaceRegistryService) seal(row models.WorkspaceRegistry, req WorkspaceRegistryRequest) (string, error) {
	if s.cipher == nil || s.decrypt == nil {
		return "", ErrRegistryEncryption
	}
	sealed, err := s.cipher.Encrypt(map[string]string{"binding": registryBinding(row), "registryUrl": req.RegistryURL, "username": req.Credentials.Username, "password": req.Credentials.Password})
	if err != nil || sealed == "" {
		return "", ErrRegistryEncryption
	}
	return sealed, nil
}
func (s *WorkspaceRegistryService) open(row models.WorkspaceRegistry) (map[string]string, error) {
	if row.EncryptedConfig == "" || row.Credentials != nil {
		return nil, ErrRegistryLegacy
	}
	if s.decrypt == nil {
		return nil, ErrRegistryEncryption
	}
	values, err := s.decrypt.Decrypt(row.EncryptedConfig)
	if err != nil || values["binding"] != registryBinding(row) || values["registryUrl"] != row.RegistryURL || values["username"] == "" || values["password"] == "" {
		return nil, ErrRegistryEncryption
	}
	return values, nil
}
func (s *WorkspaceRegistryService) List(ctx context.Context, scope models.RegistryScope) ([]WorkspaceRegistryResponse, error) {
	if err := s.authorize(ctx, scope); err != nil {
		return nil, err
	}
	rows, err := s.store.List(ctx, scope)
	result := []WorkspaceRegistryResponse{}
	for _, row := range rows {
		result = append(result, workspaceRegistryDTO(row))
	}
	return result, err
}
func (s *WorkspaceRegistryService) Get(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID) (WorkspaceRegistryResponse, error) {
	if err := s.authorize(ctx, scope); err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	row, err := s.store.Find(ctx, scope, id)
	return workspaceRegistryDTO(row), err
}
func (s *WorkspaceRegistryService) Create(ctx context.Context, scope models.RegistryScope, key string, req WorkspaceRegistryRequest) (WorkspaceRegistryResponse, error) {
	ctx, releasePolicy, policyErr := s.begin(ctx, scope)
	if policyErr != nil {
		return WorkspaceRegistryResponse{}, policyErr
	}
	defer releasePolicy()
	if len(key) < 8 || len(key) > 128 {
		return WorkspaceRegistryResponse{}, ErrRegistryInvalid
	}
	req, err := normalizeRegistryRequest(req)
	if err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	hash := sha256.Sum256([]byte("registry-create:" + scope.WorkspaceID.Hex() + ":" + scope.UserID.Hex() + ":" + key))
	var id primitive.ObjectID
	copy(id[:], hash[:12])
	now := time.Now().UTC().Truncate(time.Millisecond)
	row := models.WorkspaceRegistry{ID: id, WorkspaceID: scope.WorkspaceID, CreatedBy: scope.UserID, Name: req.Name, RegistryType: req.RegistryType, RegistryURL: req.RegistryURL, Revision: 1, Status: models.RegistryStatusUnknown, CreatedAt: now, UpdatedAt: now}
	row.EncryptedConfig, err = s.seal(row, req)
	if err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	raw, _ := json.Marshal(req)
	requestHash := sha256.Sum256(raw)
	snapshot, _ := json.Marshal(workspaceRegistryDTO(row))
	row.CreateReceipt, err = s.cipher.Encrypt(map[string]string{"binding": registryReceiptBinding(row), "hash": hex.EncodeToString(requestHash[:]), "response": string(snapshot)})
	if err != nil {
		return WorkspaceRegistryResponse{}, ErrRegistryEncryption
	}
	if err = s.store.Insert(ctx, row); err != nil {
		existing, findErr := s.store.Find(ctx, scope, id)
		if findErr != nil {
			return WorkspaceRegistryResponse{}, err
		}
		receipt, decErr := s.decrypt.Decrypt(existing.CreateReceipt)
		if decErr != nil || receipt["binding"] != registryReceiptBinding(existing) || receipt["hash"] != hex.EncodeToString(requestHash[:]) {
			return WorkspaceRegistryResponse{}, models.ErrRegistryConflict
		}
		var original WorkspaceRegistryResponse
		if json.Unmarshal([]byte(receipt["response"]), &original) != nil {
			return WorkspaceRegistryResponse{}, models.ErrRegistryConflict
		}
		original.CreateReplayed = true
		return original, nil
	}
	return workspaceRegistryDTO(row), nil
}
func (s *WorkspaceRegistryService) Update(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID, revision int64, req WorkspaceRegistryRequest) (WorkspaceRegistryResponse, error) {
	ctx, releasePolicy, policyErr := s.begin(ctx, scope)
	if policyErr != nil {
		return WorkspaceRegistryResponse{}, policyErr
	}
	defer releasePolicy()
	req, err := normalizeRegistryRequest(req)
	if err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	row, err := s.store.Find(ctx, scope, id)
	if err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	if row.Revision != revision {
		return WorkspaceRegistryResponse{}, models.ErrRegistryConflict
	}
	row.Name = req.Name
	row.RegistryType = req.RegistryType
	row.RegistryURL = req.RegistryURL
	row.Credentials = nil
	row.Status = models.RegistryStatusUnknown
	row.Revision++
	row.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	row.EncryptedConfig, err = s.seal(row, req)
	if err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	if err = s.store.Swap(ctx, scope, revision, row); err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	return workspaceRegistryDTO(row), nil
}
func (s *WorkspaceRegistryService) Migrate(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID, revision int64, req WorkspaceRegistryRequest) (WorkspaceRegistryResponse, error) {
	if scope.WorkspaceID.IsZero() {
		return WorkspaceRegistryResponse{}, ErrRegistryInvalid
	}
	ctx, releasePolicy, policyErr := s.begin(ctx, scope)
	if policyErr != nil {
		return WorkspaceRegistryResponse{}, policyErr
	}
	defer releasePolicy()
	req, err := normalizeRegistryRequest(req)
	if err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	legacy := models.RegistryScope{UserID: scope.UserID}
	row, err := s.store.Find(ctx, legacy, id)
	if err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	if row.CreatedBy != scope.UserID || row.Revision != revision {
		return WorkspaceRegistryResponse{}, models.ErrRegistryConflict
	}
	row.WorkspaceID = scope.WorkspaceID
	row.Name = req.Name
	row.RegistryType = req.RegistryType
	row.RegistryURL = req.RegistryURL
	row.Credentials = nil
	row.CreateReceipt = ""
	row.IsDefault = false
	row.Status = models.RegistryStatusUnknown
	row.Revision++
	row.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	row.EncryptedConfig, err = s.seal(row, req)
	if err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	if err = s.store.Swap(ctx, legacy, revision, row); err != nil {
		return WorkspaceRegistryResponse{}, err
	}
	return workspaceRegistryDTO(row), nil
}
func (s *WorkspaceRegistryService) Revoke(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID, revision int64) error {
	ctx, releasePolicy, policyErr := s.begin(ctx, scope)
	if policyErr != nil {
		return policyErr
	}
	defer releasePolicy()
	row, err := s.store.Find(ctx, scope, id)
	if err != nil {
		return err
	}
	if row.Revision != revision {
		return models.ErrRegistryConflict
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	row.RevokedAt = &now
	row.Credentials = nil
	row.EncryptedConfig = ""
	row.CreateReceipt = ""
	row.IsDefault = false
	row.Status = models.RegistryStatusDisconnected
	row.Revision++
	row.UpdatedAt = now
	return s.store.Swap(ctx, scope, revision, row)
}
func (s *WorkspaceRegistryService) Test(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID, revision int64, key string) error {
	ctx, releasePolicy, policyErr := s.begin(ctx, scope)
	if policyErr != nil {
		return policyErr
	}
	defer releasePolicy()
	if len(key) < 8 || len(key) > 128 {
		return ErrRegistryInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	token := uuid.NewString()
	hash := sha256.Sum256([]byte(scope.UserID.Hex() + ":" + key))
	row, err := s.store.Claim(ctx, scope, id, revision, token, hex.EncodeToString(hash[:]), false)
	if err != nil {
		return err
	}
	status := models.RegistryStatusError
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.store.Release(cleanup, id, token, status, true)
	}()
	if err = s.authorize(ctx, scope); err != nil {
		return err
	}
	values, err := s.open(row)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return models.ErrRegistryConflict
	}
	if err = s.probe(ctx, row, values); err != nil {
		return ErrRegistryAuthentication
	}
	status = models.RegistryStatusConnected
	return nil
}
func (s *WorkspaceRegistryService) WithBuildRegistry(ctx context.Context, workspaceID, actorID primitive.ObjectID, ref models.BuildCredentialReference, callback func(context.Context, RegistryBuildCredential) error) error {
	id, valid := ref.RegistryID()
	if !valid || workspaceID.IsZero() || callback == nil {
		return ErrRegistryInvalid
	}
	scope := models.RegistryScope{WorkspaceID: workspaceID, UserID: actorID}
	if err := s.authorize(ctx, scope); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	token := uuid.NewString()
	row, err := s.store.Claim(ctx, scope, id, ref.Revision, token, "", true)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.store.Release(cleanup, id, token, "", false)
	}()
	if err = s.authorize(ctx, scope); err != nil {
		return err
	}
	values, err := s.open(row)
	if err != nil {
		return err
	}
	if row.RegistryType != models.RegistryTypeDockerHub && row.RegistryType != models.RegistryTypeGHCR && row.RegistryType != models.RegistryTypeCustom {
		return ErrRegistryInvalid
	}
	if row.RegistryType == models.RegistryTypeCustom {
		if _, _, err = registryOriginPolicy(row.RegistryURL); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return models.ErrRegistryConflict
	}
	if err = callback(ctx, RegistryBuildCredential{RegistryID: row.ID, Revision: row.Revision, Provider: row.RegistryType, Origin: row.RegistryURL, Username: values["username"], Password: values["password"]}); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.authorize(ctx, scope)
}
