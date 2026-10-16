package services

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var ErrCredentialManagementRetired = errors.New("credential management retired; use explicit workspace credential operations")

type credentialMembershipReader interface {
	FindMembership(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error)
}

type credentialConsumerPolicyKey struct{}
type credentialConsumerPolicy struct {
	Member models.Membership
	Active atomic.Bool
}

// Only the alert service's successful shared policy acquisition mints this
// private proof. The channel service checks it without acquiring a nested claim.
func withCredentialConsumerPolicy(ctx context.Context, member models.Membership) (context.Context, func()) {
	proof := &credentialConsumerPolicy{Member: member}
	proof.Active.Store(true)
	return context.WithValue(ctx, credentialConsumerPolicyKey{}, proof), func() { proof.Active.Store(false) }
}

func currentCredentialConsumer(ctx context.Context, memberships credentialMembershipReader, scope NotificationChannelScope) error {
	proof, ok := ctx.Value(credentialConsumerPolicyKey{}).(*credentialConsumerPolicy)
	if !ok || proof == nil || !proof.Active.Load() || ctx.Err() != nil || memberships == nil || scope.UserID.IsZero() || scope.WorkspaceID.IsZero() {
		return ErrCredentialAuthorization
	}
	m, found, err := memberships.FindMembership(ctx, scope.WorkspaceID, scope.UserID)
	if err != nil || !found || m.ID.IsZero() || m.ID != proof.Member.ID || m.WorkspaceID != scope.WorkspaceID || m.UserID != scope.UserID || m.Status != models.MembershipStatusActive || !m.Role.CanManageMembers() || m.AccessScope != nil || m.Role != proof.Member.Role || m.AccessScopeRevision != proof.Member.AccessScopeRevision {
		return ErrCredentialAuthorization
	}
	return nil
}

func (s *NotificationChannelService) validateConsumer(ch models.NotificationChannel, scope NotificationChannelScope, id primitive.ObjectID, revision int64) error {
	if id.IsZero() || ch.ID != id || scope.WorkspaceID.IsZero() || ch.WorkspaceID != scope.WorkspaceID || ch.UserID.IsZero() || ch.Revision != revision || revision < 1 || revision >= 1<<53 || ch.RevokedAt != nil || ch.EncryptedConfig == "" || len(ch.EncryptedConfig) > 64<<10 || len(ch.Config) != 0 || ch.Name == "" || !validDirectDate(ch.CreatedAt) || !validDirectDate(ch.UpdatedAt) || ch.UpdatedAt.Before(ch.CreatedAt) || validateChannel(NotificationChannelRequest{Name: ch.Name, Type: ch.Type}) != nil {
		return ErrChannelConflict
	}
	if ch.SchemaVersion == 0 {
		// Explicit preupgrade compatibility is only for an already attributed,
		// encrypted row at its exact captured revision. No plaintext/unassigned
		// fallback, automatic migration, or management read is provided.
		if ch.CredentialRevision != 0 || ch.BaseRevision != 0 || len(ch.CredentialReceipts) != 0 {
			return ErrChannelConflict
		}
		return nil
	}
	if ch.SchemaVersion != 2 {
		return ErrChannelConflict
	}
	encoded, err := bson.Marshal(ch)
	if err != nil {
		return ErrChannelEncryption
	}
	var row models.WorkspaceCredentialDocument
	if bson.Unmarshal(encoded, &row) != nil {
		return ErrChannelEncryption
	}
	safe := WorkspaceCredentialService{Kind: CredentialNotification, Cipher: s.cipher, Decryptor: s.decrypt}
	return safe.validate(row)
}

func (s *NotificationChannelService) getForAlert(ctx context.Context, scope NotificationChannelScope, id primitive.ObjectID) (NotificationChannelResponse, error) {
	if err := currentCredentialConsumer(ctx, s.Memberships, scope); err != nil {
		return NotificationChannelResponse{}, err
	}
	if s.store == nil {
		return NotificationChannelResponse{}, ErrChannelDelivery
	}
	ch, err := s.store.Find(ctx, scope, id)
	if err != nil {
		return NotificationChannelResponse{}, err
	}
	if err = s.validateConsumer(ch, scope, id, ch.Revision); err != nil {
		return NotificationChannelResponse{}, err
	}
	return channelDTO(ch), nil
}

func (s *WorkspaceRegistryService) validateConsumer(row models.WorkspaceRegistry, scope models.RegistryScope, id primitive.ObjectID, revision int64) error {
	if id.IsZero() || row.ID != id || scope.WorkspaceID.IsZero() || row.WorkspaceID != scope.WorkspaceID || row.CreatedBy.IsZero() || row.Revision != revision || revision < 1 || revision >= 1<<53 || row.RevokedAt != nil || row.EncryptedConfig == "" || len(row.EncryptedConfig) > 64<<10 || row.Credentials != nil || row.Name == "" || !validDirectDate(row.CreatedAt) || !validDirectDate(row.UpdatedAt) || row.UpdatedAt.Before(row.CreatedAt) || safeLegacyRegistryOrigin(row.RegistryType, row.RegistryURL) != row.RegistryURL {
		return models.ErrRegistryConflict
	}
	if row.SchemaVersion == 0 {
		if row.CredentialRevision != 0 || row.BaseRevision != 0 || len(row.CredentialReceipts) != 0 {
			return models.ErrRegistryConflict
		}
		return nil
	}
	if row.SchemaVersion != 2 {
		return models.ErrRegistryConflict
	}
	encoded, err := bson.Marshal(row)
	if err != nil {
		return ErrRegistryEncryption
	}
	var document models.WorkspaceCredentialDocument
	if bson.Unmarshal(encoded, &document) != nil {
		return ErrRegistryEncryption
	}
	safe := WorkspaceCredentialService{Kind: CredentialRegistry, Cipher: s.cipher, Decryptor: s.decrypt}
	return safe.validate(document)
}

func credentialClaimPresent(token string, until time.Time) bool {
	return token != "" || !until.IsZero()
}
