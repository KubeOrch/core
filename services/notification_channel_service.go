package services

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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
	ErrChannelNotFound   = models.ErrNotificationChannelNotFound
	ErrChannelConflict   = models.ErrNotificationChannelConflict
	ErrChannelInvalid    = errors.New("invalid notification channel")
	ErrChannelEncryption = errors.New("notification encryption unavailable")
	ErrChannelLegacy     = errors.New("notification credentials require replacement")
	ErrChannelDelivery   = errors.New("notification delivery failed")
)

type NotificationChannelScope = models.NotificationChannelScope
type NotificationChannelRequest struct {
	Name    string                         `json:"name"`
	Type    models.NotificationChannelType `json:"type"`
	Config  map[string]interface{}         `json:"config"`
	Enabled *bool                          `json:"enabled"`
}
type NotificationChannelResponse struct {
	CreateReplayed                bool                           `json:"-"`
	ID                            primitive.ObjectID             `json:"id"`
	UserID                        primitive.ObjectID             `json:"userId"`
	WorkspaceID                   string                         `json:"workspaceId,omitempty"`
	Name                          string                         `json:"name"`
	Type                          models.NotificationChannelType `json:"type"`
	Enabled                       bool                           `json:"enabled"`
	Revision                      int64                          `json:"revision"`
	CredentialsConfigured         bool                           `json:"credentialsConfigured"`
	RequiresCredentialReplacement bool                           `json:"requiresCredentialReplacement"`
	CreatedAt                     time.Time                      `json:"createdAt"`
	UpdatedAt                     time.Time                      `json:"updatedAt"`
}
type NotificationChannelStore interface {
	Insert(context.Context, models.NotificationChannel) error
	Find(context.Context, NotificationChannelScope, primitive.ObjectID) (models.NotificationChannel, error)
	List(context.Context, NotificationChannelScope) ([]models.NotificationChannel, error)
	Swap(context.Context, NotificationChannelScope, int64, models.NotificationChannel) error
	Claim(context.Context, NotificationChannelScope, primitive.ObjectID, int64, string, string, time.Time) (models.NotificationChannel, error)
	Release(context.Context, primitive.ObjectID, string) error
}
type NotificationChannelService struct {
	store        NotificationChannelStore
	cipher       CredentialCipher
	decrypt      CredentialDecryptor
	sender       *AlertService
	Memberships  credentialMembershipReader
	legacySource func(context.Context, primitive.ObjectID, models.AlertRuleType, map[string]interface{}) (func(), error)
}

func NewNotificationChannelService(store NotificationChannelStore, cipher CredentialCipher) *NotificationChannelService {
	d, _ := cipher.(CredentialDecryptor)
	return &NotificationChannelService{store: store, cipher: cipher, decrypt: d, sender: &AlertService{}}
}
func newConfiguredNotificationChannels() *NotificationChannelService {
	var cipher CredentialCipher = UnconfiguredCredentialCipher{}
	if key := config.GetEncryptionKey(); key != "" {
		digest := sha256.Sum256([]byte(key))
		cipher, _ = NewAESCredentialCipher(digest[:])
	}
	s := NewNotificationChannelService(nil, cipher)
	if database.GetDB() != nil {
		s.store = repositories.NewNotificationChannelRepository()
		s.Memberships = repositories.NewWorkspaceRepository()
	}
	s.legacySource = acquireLegacyAlertSource
	return s
}
func channelDTO(ch models.NotificationChannel) NotificationChannelResponse {
	workspaceID := ""
	if !ch.WorkspaceID.IsZero() {
		workspaceID = ch.WorkspaceID.Hex()
	}
	replace := ch.EncryptedConfig == "" || len(ch.Config) > 0
	return NotificationChannelResponse{ID: ch.ID, UserID: ch.UserID, WorkspaceID: workspaceID, Name: ch.Name, Type: ch.Type, Enabled: ch.Enabled, Revision: ch.Revision, CredentialsConfigured: !replace, RequiresCredentialReplacement: replace, CreatedAt: ch.CreatedAt, UpdatedAt: ch.UpdatedAt}
}
func channelBinding(ch models.NotificationChannel) string {
	binding := "notification:v1:" + ch.ID.Hex() + ":" + ch.UserID.Hex() + ":" + ch.WorkspaceID.Hex() + ":" + string(ch.Type)
	if ch.SchemaVersion == 2 {
		binding += ":credential-v2:" + strconv.FormatInt(ch.CredentialRevision, 10)
	}
	return binding
}
func channelCreateBinding(ch models.NotificationChannel) string {
	return "notification-create:v1:" + ch.ID.Hex() + ":" + ch.UserID.Hex() + ":" + ch.WorkspaceID.Hex()
}
func (s *NotificationChannelService) seal(ch models.NotificationChannel, values map[string]interface{}) (string, error) {
	if s.cipher == nil || s.decrypt == nil {
		return "", ErrChannelEncryption
	}
	raw, err := json.Marshal(values)
	if err != nil || len(raw) > 32*1024 {
		return "", ErrChannelInvalid
	}
	sealed, err := s.cipher.Encrypt(map[string]string{"binding": channelBinding(ch), "config": string(raw)})
	if err != nil || sealed == "" {
		return "", ErrChannelEncryption
	}
	return sealed, nil
}
func (s *NotificationChannelService) open(ch models.NotificationChannel) (map[string]interface{}, error) {
	if ch.EncryptedConfig == "" || len(ch.Config) > 0 {
		return nil, ErrChannelLegacy
	}
	if s.decrypt == nil {
		return nil, ErrChannelEncryption
	}
	values, err := s.decrypt.Decrypt(ch.EncryptedConfig)
	if err != nil || values["binding"] != channelBinding(ch) {
		return nil, ErrChannelEncryption
	}
	var result map[string]interface{}
	if json.Unmarshal([]byte(values["config"]), &result) != nil {
		return nil, ErrChannelEncryption
	}
	return result, nil
}
func validateChannel(req NotificationChannelRequest) error {
	if strings.TrimSpace(req.Name) == "" || len(req.Name) > 120 {
		return ErrChannelInvalid
	}
	switch req.Type {
	case models.NotifChannelSlack, models.NotifChannelDiscord, models.NotifChannelTelegram, models.NotifChannelPagerDuty, models.NotifChannelTeams, models.NotifChannelWebhook:
	default:
		return ErrChannelInvalid
	}
	return nil
}
func (s *NotificationChannelService) Get(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID) (NotificationChannelResponse, error) {
	return NotificationChannelResponse{}, ErrCredentialManagementRetired
}
func (s *NotificationChannelService) List(ctx context.Context, scope NotificationChannelScope) ([]NotificationChannelResponse, error) {
	return nil, ErrCredentialManagementRetired
}
func (s *NotificationChannelService) Create(ctx context.Context, scope NotificationChannelScope, key string, req NotificationChannelRequest) (NotificationChannelResponse, error) {
	return NotificationChannelResponse{}, ErrCredentialManagementRetired
}
func (s *NotificationChannelService) Update(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64, req NotificationChannelRequest) (NotificationChannelResponse, error) {
	return NotificationChannelResponse{}, ErrCredentialManagementRetired
}
func (s *NotificationChannelService) Revoke(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64) error {
	return ErrCredentialManagementRetired
}

// Migrate is a one-record atomic ownership transfer. It never reads legacy
// credentials and requires the original owner's complete replacement config.
func (s *NotificationChannelService) Migrate(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64, req NotificationChannelRequest) (NotificationChannelResponse, error) {
	return NotificationChannelResponse{}, ErrCredentialManagementRetired
}
func (s *NotificationChannelService) Test(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64, key string) error {
	return ErrCredentialManagementRetired
}
func (s *NotificationChannelService) deliver(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64, receipt string, event *models.AlertEvent) error {
	return ErrCredentialManagementRetired
}
func (s *NotificationChannelService) deliverLegacy(ctx context.Context, owner primitive.ObjectID, id primitive.ObjectID, event *models.AlertEvent) error {
	return ErrAlertSourceUnauthorized
}

type automaticNotificationChannelStore interface {
	ClaimAutomaticDelivery(context.Context, NotificationChannelScope, primitive.ObjectID, int64, string) (models.NotificationChannel, error)
}

// deliverAutomatic is only called after the scoped alert outbox permanently
// consumes one event/channel/revision attempt. It intentionally has no retry,
// and leaves configuration revision unchanged for later distinct source UIDs.
func (s *NotificationChannelService) deliverAutomatic(parent context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64, event *models.AlertEvent) error {
	if err := currentCredentialConsumer(parent, s.Memberships, scope); err != nil {
		return err
	}
	store, ok := s.store.(automaticNotificationChannelStore)
	if !ok || scope.WorkspaceID.IsZero() || scope.UserID.IsZero() || event == nil || event.ID.IsZero() || s.sender == nil {
		return ErrChannelDelivery
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	token := uuid.NewString()
	started := time.Now()
	ch, err := store.ClaimAutomaticDelivery(ctx, scope, id, revision, token)
	if err != nil {
		return err
	}
	defer func() {
		// A cancelled send may still be finishing at the provider. Keep the
		// Mongo fence through expiry rather than permit an early credential swap.
		if ctx.Err() != nil {
			return
		}
		cleanup, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		_ = s.store.Release(cleanup, id, token)
	}()
	if ch.ID != id || ch.WorkspaceID != scope.WorkspaceID || ch.Revision != revision || !ch.Enabled || ch.RevokedAt != nil {
		return ErrChannelConflict
	}
	if err = s.validateConsumer(ch, scope, id, revision); err != nil {
		return err
	}
	if err = currentCredentialConsumer(ctx, s.Memberships, scope); err != nil {
		return err
	}
	values, err := s.open(ch)
	if err != nil {
		return err
	}
	ch.Config = values
	if err = validateNotificationConfig(ch.Type, values); err != nil {
		return err
	}
	// The elapsed bound is independent of Core/Mongo wall-clock skew and keeps
	// a delayed goroutine from beginning an HTTP send after its source deadline.
	if ctx.Err() != nil || time.Since(started) >= 10*time.Second {
		return ErrChannelConflict
	}
	if err = s.sender.dispatchToChannel(ctx, &ch, event); err != nil {
		return ErrChannelDelivery
	}
	return nil
}
