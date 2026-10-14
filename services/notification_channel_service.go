package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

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
	s := NewNotificationChannelService(repositories.NewNotificationChannelRepository(), cipher)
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
	return "notification:v1:" + ch.ID.Hex() + ":" + ch.UserID.Hex() + ":" + ch.WorkspaceID.Hex() + ":" + string(ch.Type)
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
	ch, err := s.store.Find(ctx, scope, id)
	return channelDTO(ch), err
}
func (s *NotificationChannelService) List(ctx context.Context, scope NotificationChannelScope) ([]NotificationChannelResponse, error) {
	rows, err := s.store.List(ctx, scope)
	result := make([]NotificationChannelResponse, 0, len(rows))
	for _, ch := range rows {
		result = append(result, channelDTO(ch))
	}
	return result, err
}
func (s *NotificationChannelService) Create(ctx context.Context, scope NotificationChannelScope, key string, req NotificationChannelRequest) (NotificationChannelResponse, error) {
	if scope.UserID.IsZero() || len(key) < 8 || len(key) > 128 || validateChannel(req) != nil || req.Config == nil {
		return NotificationChannelResponse{}, ErrChannelInvalid
	}
	digest := sha256.Sum256([]byte("notification-create:" + scope.WorkspaceID.Hex() + ":" + scope.UserID.Hex() + ":" + key))
	var id primitive.ObjectID
	copy(id[:], digest[:12])
	ch := models.NotificationChannel{ID: id, WorkspaceID: scope.WorkspaceID, UserID: scope.UserID, Name: strings.TrimSpace(req.Name), Type: req.Type, Enabled: true, Revision: 1, CreatedAt: time.Now().UTC().Truncate(time.Millisecond), UpdatedAt: time.Now().UTC().Truncate(time.Millisecond)}
	if req.Enabled != nil {
		ch.Enabled = *req.Enabled
	}
	if err := validateNotificationConfig(req.Type, req.Config); err != nil {
		return NotificationChannelResponse{}, err
	}
	sealed, err := s.seal(ch, req.Config)
	if err != nil {
		return NotificationChannelResponse{}, err
	}
	ch.EncryptedConfig = sealed
	req.Name = strings.TrimSpace(req.Name)
	raw, _ := json.Marshal(req)
	hash := sha256.Sum256(raw)
	snapshot, _ := json.Marshal(channelDTO(ch))
	ch.CreateReceipt, err = s.cipher.Encrypt(map[string]string{"binding": channelCreateBinding(ch), "hash": hex.EncodeToString(hash[:]), "response": string(snapshot)})
	if err != nil {
		return NotificationChannelResponse{}, ErrChannelEncryption
	}
	if err = s.store.Insert(ctx, ch); err != nil {
		existing, findErr := s.store.Find(ctx, scope, id)
		if findErr != nil {
			return NotificationChannelResponse{}, err
		}
		receipt, decErr := s.decrypt.Decrypt(existing.CreateReceipt)
		if decErr != nil || receipt["binding"] != channelCreateBinding(existing) || receipt["hash"] != hex.EncodeToString(hash[:]) {
			return NotificationChannelResponse{}, ErrChannelConflict
		}
		var original NotificationChannelResponse
		if json.Unmarshal([]byte(receipt["response"]), &original) != nil {
			return NotificationChannelResponse{}, ErrChannelConflict
		}
		original.CreateReplayed = true
		return original, nil
	}
	return channelDTO(ch), nil
}
func (s *NotificationChannelService) Update(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64, req NotificationChannelRequest) (NotificationChannelResponse, error) {
	ch, err := s.store.Find(ctx, scope, id)
	if err != nil {
		return NotificationChannelResponse{}, err
	}
	if ch.Revision != revision {
		return NotificationChannelResponse{}, ErrChannelConflict
	}
	if validateChannel(req) != nil {
		return NotificationChannelResponse{}, ErrChannelInvalid
	}
	if req.Config == nil {
		if req.Type != ch.Type {
			return NotificationChannelResponse{}, ErrChannelInvalid
		}
		if _, err = s.open(ch); err != nil {
			return NotificationChannelResponse{}, err
		}
	} else {
		if err = validateNotificationConfig(req.Type, req.Config); err != nil {
			return NotificationChannelResponse{}, err
		}
		ch.Type = req.Type
		ch.EncryptedConfig, err = s.seal(ch, req.Config)
		if err != nil {
			return NotificationChannelResponse{}, err
		}
	}
	ch.Config = nil
	ch.Name = strings.TrimSpace(req.Name)
	if req.Enabled != nil {
		ch.Enabled = *req.Enabled
	}
	ch.Revision++
	ch.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	if err = s.store.Swap(ctx, scope, revision, ch); err != nil {
		return NotificationChannelResponse{}, err
	}
	return channelDTO(ch), nil
}
func (s *NotificationChannelService) Revoke(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64) error {
	ch, err := s.store.Find(ctx, scope, id)
	if err != nil {
		return err
	}
	if ch.Revision != revision {
		return ErrChannelConflict
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	ch.RevokedAt = &now
	ch.Enabled = false
	ch.Config = nil
	ch.EncryptedConfig = ""
	ch.CreateReceipt = ""
	ch.Revision++
	ch.UpdatedAt = now
	return s.store.Swap(ctx, scope, revision, ch)
}

// Migrate is a one-record atomic ownership transfer. It never reads legacy
// credentials and requires the original owner's complete replacement config.
func (s *NotificationChannelService) Migrate(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64, req NotificationChannelRequest) (NotificationChannelResponse, error) {
	if scope.WorkspaceID.IsZero() || req.Config == nil || validateChannel(req) != nil {
		return NotificationChannelResponse{}, ErrChannelInvalid
	}
	legacy := NotificationChannelScope{UserID: scope.UserID}
	ch, err := s.store.Find(ctx, legacy, id)
	if err != nil {
		return NotificationChannelResponse{}, err
	}
	if ch.Revision != revision {
		return NotificationChannelResponse{}, ErrChannelConflict
	}
	if err = validateNotificationConfig(req.Type, req.Config); err != nil {
		return NotificationChannelResponse{}, err
	}
	ch.WorkspaceID = scope.WorkspaceID
	ch.Name = strings.TrimSpace(req.Name)
	ch.Type = req.Type
	ch.Config = nil
	ch.CreateReceipt = ""
	ch.Enabled = false
	if req.Enabled != nil {
		ch.Enabled = *req.Enabled
	}
	ch.EncryptedConfig, err = s.seal(ch, req.Config)
	if err != nil {
		return NotificationChannelResponse{}, err
	}
	ch.Revision++
	ch.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	if err = s.store.Swap(ctx, legacy, revision, ch); err != nil {
		return NotificationChannelResponse{}, err
	}
	return channelDTO(ch), nil
}
func (s *NotificationChannelService) Test(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64, key string) error {
	if len(key) < 8 || len(key) > 128 {
		return ErrChannelInvalid
	}
	event := &models.AlertEvent{RuleName: "Test Alert", RuleType: models.AlertRuleTypeCluster, Severity: models.AlertSeverityInfo, Message: "This is a test notification from KubeOrch", FiredAt: time.Now().UTC().Truncate(time.Millisecond)}
	return s.deliver(ctx, scope, id, revision, "test:"+scope.UserID.Hex()+":"+key, event)
}
func (s *NotificationChannelService) deliver(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64, receipt string, event *models.AlertEvent) error {
	// The Mongo claim serializes all servers against rotation, revocation and
	// migration. Its 30-second lease outlives the hard 10-second HTTP deadline.
	token := uuid.NewString()
	digest := sha256.Sum256([]byte(receipt))
	claimUntil := time.Now().Add(30 * time.Second)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ch, err := s.store.Claim(ctx, scope, id, revision, token, hex.EncodeToString(digest[:]), claimUntil)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.store.Release(cleanup, id, token)
	}()
	values, err := s.open(ch)
	if err != nil {
		return err
	}
	ch.Config = values
	if err = validateNotificationConfig(ch.Type, values); err != nil {
		return err
	}
	// A stalled goroutine may not start a send after its claim deadline.
	if ctx.Err() != nil || !time.Now().Before(claimUntil.Add(-10*time.Second)) {
		return ErrChannelConflict
	}
	if err = s.sender.dispatchToChannel(ctx, &ch, event); err != nil {
		return ErrChannelDelivery
	}
	return nil
}
func (s *NotificationChannelService) deliverLegacy(ctx context.Context, owner primitive.ObjectID, id primitive.ObjectID, event *models.AlertEvent) error {
	scope := NotificationChannelScope{UserID: owner}
	ch, err := s.store.Find(ctx, scope, id)
	if err != nil {
		return err
	}
	if s.legacySource == nil {
		return ErrAlertSourceUnauthorized
	}
	release, err := s.legacySource(ctx, owner, event.RuleType, map[string]interface{}{"workflow_id": event.WorkflowID, "cluster_id": event.ClusterID, "cluster_name": event.ClusterName})
	if err != nil {
		return err
	}
	defer release()
	return s.deliver(ctx, scope, id, ch.Revision, fmt.Sprintf("event:%s", event.ID.Hex()), event)
}

type automaticNotificationChannelStore interface {
	ClaimAutomaticDelivery(context.Context, NotificationChannelScope, primitive.ObjectID, int64, string) (models.NotificationChannel, error)
}

// deliverAutomatic is only called after the scoped alert outbox permanently
// consumes one event/channel/revision attempt. It intentionally has no retry,
// and leaves configuration revision unchanged for later distinct source UIDs.
func (s *NotificationChannelService) deliverAutomatic(parent context.Context, scope NotificationChannelScope, id primitive.ObjectID, revision int64, event *models.AlertEvent) error {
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
