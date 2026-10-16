package services

import (
	"context"
	"crypto/sha256"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/KubeOrch/core/database"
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
}

func NewWorkspaceRegistryService(store WorkspaceRegistryStore, cipher CredentialCipher) *WorkspaceRegistryService {
	d, _ := cipher.(CredentialDecryptor)
	return &WorkspaceRegistryService{store: store, cipher: cipher, decrypt: d, authorize: func(context.Context, models.RegistryScope) error { return ErrRegistryActor }}
}
func configuredWorkspaceRegistries() *WorkspaceRegistryService {
	var cipher CredentialCipher = UnconfiguredCredentialCipher{}
	if key := config.GetEncryptionKey(); key != "" {
		digest := sha256.Sum256([]byte(key))
		cipher, _ = NewAESCredentialCipher(digest[:])
	}
	s := NewWorkspaceRegistryService(nil, cipher)
	if database.GetDB() == nil {
		return s
	}
	s.store = repositories.NewWorkspaceRegistryRepository()
	s.authorize = func(ctx context.Context, scope models.RegistryScope) error {
		if scope.UserID.IsZero() || scope.WorkspaceID.IsZero() {
			return ErrRegistryActor
		}
		member, found, err := repositories.NewWorkspaceRepository().FindMembership(ctx, scope.WorkspaceID, scope.UserID)
		if err != nil || !found || member.ID.IsZero() || member.WorkspaceID != scope.WorkspaceID || member.UserID != scope.UserID || member.Status != models.MembershipStatusActive || !member.Role.CanManageMembers() || member.AccessScope != nil {
			return ErrRegistryActor
		}
		return nil
	}
	return s
}

func GetWorkspaceRegistryService() *WorkspaceRegistryService {
	return configuredWorkspaceRegistries()
}
func registryBinding(row models.WorkspaceRegistry) string {
	binding := "registry:v1:" + row.ID.Hex() + ":" + row.CreatedBy.Hex() + ":" + row.WorkspaceID.Hex() + ":" + string(row.RegistryType) + ":" + row.RegistryURL
	if row.SchemaVersion == 2 {
		binding += ":credential-v2:" + strconv.FormatInt(row.CredentialRevision, 10)
	}
	return binding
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
	return nil, ErrCredentialManagementRetired
}
func (s *WorkspaceRegistryService) Get(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID) (WorkspaceRegistryResponse, error) {
	return WorkspaceRegistryResponse{}, ErrCredentialManagementRetired
}
func (s *WorkspaceRegistryService) Create(ctx context.Context, scope models.RegistryScope, key string, req WorkspaceRegistryRequest) (WorkspaceRegistryResponse, error) {
	return WorkspaceRegistryResponse{}, ErrCredentialManagementRetired
}
func (s *WorkspaceRegistryService) Update(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID, revision int64, req WorkspaceRegistryRequest) (WorkspaceRegistryResponse, error) {
	return WorkspaceRegistryResponse{}, ErrCredentialManagementRetired
}
func (s *WorkspaceRegistryService) Migrate(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID, revision int64, req WorkspaceRegistryRequest) (WorkspaceRegistryResponse, error) {
	return WorkspaceRegistryResponse{}, ErrCredentialManagementRetired
}
func (s *WorkspaceRegistryService) Revoke(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID, revision int64) error {
	return ErrCredentialManagementRetired
}
func (s *WorkspaceRegistryService) Test(ctx context.Context, scope models.RegistryScope, id primitive.ObjectID, revision int64, key string) error {
	return ErrCredentialManagementRetired
}
func (s *WorkspaceRegistryService) WithBuildRegistry(ctx context.Context, workspaceID, actorID primitive.ObjectID, ref models.BuildCredentialReference, callback func(context.Context, RegistryBuildCredential) error) error {
	id, valid := ref.RegistryID()
	if !valid || workspaceID.IsZero() || actorID.IsZero() || callback == nil || s == nil || s.authorize == nil || s.store == nil {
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
		if ctx.Err() != nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.store.Release(cleanup, id, token, "", false)
	}()
	if err = s.authorize(ctx, scope); err != nil {
		return err
	}
	if err = s.validateConsumer(row, scope, id, ref.Revision); err != nil {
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
