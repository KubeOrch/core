package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var ErrExtensionForbidden = errors.New("current unrestricted workspace membership required")
var ErrExtensionInvalid = errors.New("invalid extension request")
var ErrExtensionHistoryFull = errors.New("extension operation history is full")

type ExtensionStore interface {
	List(context.Context, primitive.ObjectID) ([]models.WorkspaceExtension, error)
	Legacy(context.Context, primitive.ObjectID) ([]models.WorkspaceExtension, error)
	Find(context.Context, primitive.ObjectID, string) (models.WorkspaceExtension, error)
	FindOriginal(context.Context, primitive.ObjectID, primitive.ObjectID, string) (models.WorkspaceExtension, error)
	Insert(context.Context, models.WorkspaceExtension) error
	Update(context.Context, models.WorkspaceExtension, int64, models.ExtensionReceipt) error
	Migrate(context.Context, models.WorkspaceExtension, int64, models.ExtensionReceipt) error
}
type ExtensionMemberships interface {
	FindMembership(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error)
	AcquireBuildPublicationPolicy(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID) error
	ReleaseBuildPublicationPolicy(context.Context, primitive.ObjectID, primitive.ObjectID) error
}
type WorkspaceExtensionService struct {
	Store       ExtensionStore
	Memberships ExtensionMemberships
}
type ExtensionScope struct{ WorkspaceID, UserID primitive.ObjectID }
type ExtensionResponse struct {
	models.Plugin
	PreferenceID string     `json:"preferenceId,omitempty"`
	Enabled      bool       `json:"enabled"`
	Revision     int64      `json:"revision"`
	EnabledAt    *time.Time `json:"enabledAt,omitempty"`
}
type LegacyExtensionResponse struct {
	ID        primitive.ObjectID  `json:"id"`
	UserID    primitive.ObjectID  `json:"userId"`
	PluginID  string              `json:"pluginId"`
	Status    models.PluginStatus `json:"status"`
	Revision  int64               `json:"revision"`
	UpdatedAt time.Time           `json:"updatedAt"`
}
type ExtensionMutation struct {
	Extension ExtensionResponse
	Replayed  bool
}

func (s *WorkspaceExtensionService) authorize(ctx context.Context, scope ExtensionScope, manage bool) error {
	if scope.WorkspaceID.IsZero() || scope.UserID.IsZero() || s.Memberships == nil {
		return ErrExtensionForbidden
	}
	m, found, err := s.Memberships.FindMembership(ctx, scope.WorkspaceID, scope.UserID)
	if err != nil {
		return err
	}
	if !found || m.ID.IsZero() || m.WorkspaceID != scope.WorkspaceID || m.UserID != scope.UserID || m.Status != models.MembershipStatusActive || !m.Role.IsValid() || m.AccessScope != nil || manage && !m.Role.CanManageMembers() {
		return ErrExtensionForbidden
	}
	return nil
}
func (s *WorkspaceExtensionService) begin(ctx context.Context, scope ExtensionScope) (context.Context, func(error), error) {
	ctx, cancel := context.WithTimeout(ctx, repositories.ExtensionOperationTimeout)
	if err := s.authorize(ctx, scope, true); err != nil {
		cancel()
		return ctx, nil, err
	}
	claim := primitive.NewObjectID()
	if err := s.Memberships.AcquireBuildPublicationPolicy(ctx, scope.WorkspaceID, scope.UserID, claim); err != nil {
		cancel()
		if errors.Is(err, repositories.ErrBuildPublicationConflict) {
			err = models.ErrExtensionConflict
		}
		return ctx, nil, err
	}
	return ctx, func(outcome error) {
		defer cancel()
		// Ambiguous writes retain the policy claim until its Mongo-clock expiry.
		// Releasing early could admit a membership edit while the server still
		// owns a timed-out or disconnected atomic write.
		definitive := outcome == nil || errors.Is(outcome, models.ErrExtensionConflict) || errors.Is(outcome, models.ErrExtensionNotFound) || errors.Is(outcome, models.ErrExtensionUnavailable) || errors.Is(outcome, ErrExtensionInvalid) || errors.Is(outcome, ErrExtensionHistoryFull)
		if ctx.Err() != nil || !definitive {
			return
		}
		cleanup, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		_ = s.Memberships.ReleaseBuildPublicationPolicy(cleanup, scope.WorkspaceID, claim)
	}, nil
}
func extensionPlugin(id string) (models.Plugin, bool) {
	for _, plugin := range models.BuiltInPlugins {
		if plugin.ID == id {
			return plugin, true
		}
	}
	return models.Plugin{}, false
}
func extensionDTO(plugin models.Plugin, row models.WorkspaceExtension) ExtensionResponse {
	result := ExtensionResponse{Plugin: plugin, Enabled: row.Status == models.PluginStatusEnabled, Revision: row.Revision}
	if !row.ID.IsZero() {
		result.PreferenceID = row.ID.Hex()
	}
	if result.Enabled && !row.EnabledAt.IsZero() {
		at := row.EnabledAt
		result.EnabledAt = &at
	}
	return result
}
func validExtensionRow(row models.WorkspaceExtension) bool {
	_, known := extensionPlugin(row.PluginID)
	if !known || row.ID.IsZero() || row.UserID.IsZero() || row.Revision < 0 || row.Revision > 1<<53-1 || !row.WorkspaceID.IsZero() && row.Revision == 0 || (row.Status != models.PluginStatusEnabled && row.Status != models.PluginStatusDisabled) || len(row.Receipts) > 128 {
		return false
	}
	seen := map[string]bool{}
	for _, receipt := range row.Receipts {
		if !validExtensionReceipt(receipt, row.Revision) || seen[receipt.Key] {
			return false
		}
		seen[receipt.Key] = true
	}
	if row.MigrationReceipt != nil && (!validExtensionReceipt(*row.MigrationReceipt, row.Revision) || row.MigrationReceipt.ActorID != row.UserID || seen[row.MigrationReceipt.Key]) {
		return false
	}
	return true
}
func validExtensionReceipt(receipt models.ExtensionReceipt, revision int64) bool {
	key, keyErr := hex.DecodeString(receipt.Key)
	digest, digestErr := hex.DecodeString(receipt.Digest)
	return keyErr == nil && digestErr == nil && len(key) == 32 && len(digest) == 32 && !receipt.ActorID.IsZero() && receipt.Revision > 0 && receipt.Revision <= revision && !receipt.UpdatedAt.IsZero()
}

func (s *WorkspaceExtensionService) List(ctx context.Context, scope ExtensionScope) ([]ExtensionResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, repositories.ExtensionOperationTimeout)
	defer cancel()
	if err := s.authorize(ctx, scope, false); err != nil {
		return nil, err
	}
	rows, err := s.Store.List(ctx, scope.WorkspaceID)
	if err != nil {
		return nil, err
	}
	byPlugin := map[string]models.WorkspaceExtension{}
	for _, row := range rows {
		if row.WorkspaceID != scope.WorkspaceID || !validExtensionRow(row) {
			return nil, models.ErrExtensionUnavailable
		}
		if _, duplicate := byPlugin[row.PluginID]; duplicate {
			return nil, models.ErrExtensionUnavailable
		}
		byPlugin[row.PluginID] = row
	}
	result := make([]ExtensionResponse, 0, len(models.BuiltInPlugins))
	for _, plugin := range models.BuiltInPlugins {
		result = append(result, extensionDTO(plugin, byPlugin[plugin.ID]))
	}
	// Read authorization is checked again after the bounded database read.
	if err = s.authorize(ctx, scope, false); err != nil {
		return nil, err
	}
	return result, nil
}
func (s *WorkspaceExtensionService) Legacy(ctx context.Context, scope ExtensionScope) ([]LegacyExtensionResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, repositories.ExtensionOperationTimeout)
	defer cancel()
	if err := s.authorize(ctx, scope, true); err != nil {
		return nil, err
	}
	rows, err := s.Store.Legacy(ctx, scope.UserID)
	if err != nil {
		return nil, err
	}
	result := []LegacyExtensionResponse{}
	for _, row := range rows {
		if row.UserID != scope.UserID || !row.WorkspaceID.IsZero() || row.ID.IsZero() || row.Revision < 0 || (row.Status != models.PluginStatusEnabled && row.Status != models.PluginStatusDisabled) || len(row.PluginID) > 128 || row.PluginID == "" || row.MigrationReceipt != nil {
			return nil, models.ErrExtensionUnavailable
		}
		result = append(result, LegacyExtensionResponse{row.ID, row.UserID, row.PluginID, row.Status, row.Revision, row.UpdatedAt})
	}
	if err = s.authorize(ctx, scope, true); err != nil {
		return nil, err
	}
	return result, nil
}
func extensionOperation(key string, scope ExtensionScope, plugin, operation string, revision int64, enabled bool, legacy primitive.ObjectID) (string, string, error) {
	id, err := uuid.Parse(key)
	if err != nil || id == uuid.Nil || id.String() != key || revision < 0 || revision > 1<<53-2 {
		return "", "", ErrExtensionInvalid
	}
	raw, _ := json.Marshal(struct {
		Workspace, Actor, Plugin, Operation, Legacy string
		Revision                                    int64
		Enabled                                     bool
	}{scope.WorkspaceID.Hex(), scope.UserID.Hex(), plugin, operation, legacy.Hex(), revision, enabled})
	digest := sha256.Sum256(raw)
	keyHash := sha256.Sum256([]byte(key))
	return hex.EncodeToString(keyHash[:]), hex.EncodeToString(digest[:]), nil
}
func extensionReplay(plugin models.Plugin, row models.WorkspaceExtension, receipt models.ExtensionReceipt, key, digest string, actor primitive.ObjectID) (ExtensionMutation, bool, error) {
	if receipt.Key != key {
		return ExtensionMutation{}, false, nil
	}
	if receipt.Digest != digest || receipt.ActorID != actor {
		return ExtensionMutation{}, true, models.ErrExtensionConflict
	}
	row.Revision = receipt.Revision
	row.Status = models.PluginStatusDisabled
	if receipt.Enabled {
		row.Status = models.PluginStatusEnabled
	}
	row.EnabledAt = receipt.EnabledAt
	return ExtensionMutation{extensionDTO(plugin, row), true}, true, nil
}
func (s *WorkspaceExtensionService) Set(ctx context.Context, scope ExtensionScope, pluginID, key string, expected int64, enabled bool) (_ ExtensionMutation, outcome error) {
	plugin, known := extensionPlugin(pluginID)
	if !known {
		return ExtensionMutation{}, models.ErrExtensionNotFound
	}
	keyHash, digest, err := extensionOperation(key, scope, pluginID, "set", expected, enabled, primitive.NilObjectID)
	if err != nil {
		return ExtensionMutation{}, err
	}
	ctx, release, err := s.begin(ctx, scope)
	if err != nil {
		return ExtensionMutation{}, err
	}
	defer func() { release(outcome) }()
	row, err := s.Store.Find(ctx, scope.WorkspaceID, pluginID)
	absent := errors.Is(err, models.ErrExtensionNotFound)
	if err != nil && !absent {
		return ExtensionMutation{}, err
	}
	if !absent {
		if !validExtensionRow(row) || row.WorkspaceID != scope.WorkspaceID {
			return ExtensionMutation{}, models.ErrExtensionUnavailable
		}
		for _, receipt := range row.Receipts {
			if result, found, err := extensionReplay(plugin, row, receipt, keyHash, digest, scope.UserID); found {
				return result, err
			}
		}
		if row.MigrationReceipt != nil && row.MigrationReceipt.Key == keyHash {
			return ExtensionMutation{}, models.ErrExtensionConflict
		}
		if len(row.Receipts) >= 128 {
			return ExtensionMutation{}, ErrExtensionHistoryFull
		}
	}
	if row.Revision != expected || absent && expected != 0 {
		return ExtensionMutation{}, models.ErrExtensionConflict
	}
	if absent {
		row = models.WorkspaceExtension{ID: primitive.NewObjectID(), WorkspaceID: scope.WorkspaceID, UserID: scope.UserID, PluginID: pluginID}
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	row.Revision = expected + 1
	row.UpdatedAt = now
	row.Status = models.PluginStatusDisabled
	row.EnabledAt = time.Time{}
	if enabled {
		row.Status = models.PluginStatusEnabled
		row.EnabledAt = now
	}
	receipt := models.ExtensionReceipt{Key: keyHash, Digest: digest, ActorID: scope.UserID, Revision: row.Revision, Enabled: enabled, EnabledAt: row.EnabledAt, UpdatedAt: now}
	if absent {
		row.Receipts = []models.ExtensionReceipt{receipt}
		err = s.Store.Insert(ctx, row)
	} else {
		err = s.Store.Update(ctx, row, expected, receipt)
	}
	if err != nil {
		return ExtensionMutation{}, err
	}
	return ExtensionMutation{Extension: extensionDTO(plugin, row)}, nil
}
func (s *WorkspaceExtensionService) Migrate(ctx context.Context, scope ExtensionScope, pluginID, key string, legacy primitive.ObjectID, expected int64) (_ ExtensionMutation, outcome error) {
	plugin, known := extensionPlugin(pluginID)
	if !known || legacy.IsZero() {
		return ExtensionMutation{}, models.ErrExtensionNotFound
	}
	keyHash, digest, err := extensionOperation(key, scope, pluginID, "migrate", expected, false, legacy)
	if err != nil {
		return ExtensionMutation{}, err
	}
	ctx, release, err := s.begin(ctx, scope)
	if err != nil {
		return ExtensionMutation{}, err
	}
	defer func() { release(outcome) }()
	row, err := s.Store.FindOriginal(ctx, scope.UserID, legacy, pluginID)
	if err != nil {
		return ExtensionMutation{}, err
	}
	if !validExtensionRow(row) {
		return ExtensionMutation{}, models.ErrExtensionUnavailable
	}
	if !row.WorkspaceID.IsZero() {
		if row.WorkspaceID != scope.WorkspaceID || row.MigrationReceipt == nil {
			return ExtensionMutation{}, models.ErrExtensionNotFound
		}
		if result, found, err := extensionReplay(plugin, row, *row.MigrationReceipt, keyHash, digest, scope.UserID); found {
			return result, err
		}
		return ExtensionMutation{}, models.ErrExtensionConflict
	}
	if row.Revision != expected || row.MigrationReceipt != nil {
		return ExtensionMutation{}, models.ErrExtensionConflict
	}
	if _, err = s.Store.Find(ctx, scope.WorkspaceID, pluginID); !errors.Is(err, models.ErrExtensionNotFound) {
		if err == nil {
			err = models.ErrExtensionConflict
		}
		return ExtensionMutation{}, err
	}
	row.WorkspaceID = scope.WorkspaceID
	row.Revision = expected + 1
	row.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	receipt := models.ExtensionReceipt{Key: keyHash, Digest: digest, ActorID: scope.UserID, Revision: row.Revision, Enabled: row.Status == models.PluginStatusEnabled, EnabledAt: row.EnabledAt, UpdatedAt: row.UpdatedAt}
	if err = s.Store.Migrate(ctx, row, expected, receipt); err != nil {
		return ExtensionMutation{}, err
	}
	return ExtensionMutation{Extension: extensionDTO(plugin, row)}, nil
}
