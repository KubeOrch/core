package services

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Receipt capacity is bounded per connection; stale revisions remain rejected
// after receipts expire, so expiry cannot repeat an already committed mutation.
const integrationReceiptLimit = 128

func (s *IntegrationConnectionService) Update(ctx context.Context, w, id, actor primitive.ObjectID, key string, revision int64, request models.UpdateIntegrationConnectionRequest) (models.IntegrationConnectionResponse, error) {
	return s.mutate(ctx, w, id, actor, key, revision, "update", request)
}
func (s *IntegrationConnectionService) Test(ctx context.Context, w, id, actor primitive.ObjectID, key string, revision int64) (models.IntegrationConnectionResponse, error) {
	return s.mutate(ctx, w, id, actor, key, revision, "test", models.UpdateIntegrationConnectionRequest{})
}
func (s *IntegrationConnectionService) Revoke(ctx context.Context, w, id, actor primitive.ObjectID, key string, revision int64) (models.IntegrationConnectionResponse, error) {
	return s.mutate(ctx, w, id, actor, key, revision, "revoke", models.UpdateIntegrationConnectionRequest{})
}

func (s *IntegrationConnectionService) mutate(ctx context.Context, w, id, actor primitive.ObjectID, key string, revision int64, action string, request models.UpdateIntegrationConnectionRequest) (models.IntegrationConnectionResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if strings.TrimSpace(key) == "" || len(key) > 128 || revision < 0 {
		return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
	}
	store, ok := s.store.(IntegrationLifecycleStore)
	if !ok {
		return models.IntegrationConnectionResponse{}, errors.New("integration lifecycle persistence unavailable")
	}
	item, err := s.store.Find(ctx, w, id)
	if err != nil {
		return models.IntegrationConnectionResponse{}, err
	}
	keyHash := fmt.Sprintf("%x", sha256.Sum256([]byte(actor.Hex()+":"+action+":"+key)))
	payload, _ := json.Marshal(struct {
		Revision           int64
		CredentialsPresent bool
		Request            models.UpdateIntegrationConnectionRequest
	}{revision, request.Credentials != nil, request})
	hash := fmt.Sprintf("%x", sha256.Sum256(payload))
	now := s.now()
	receipts := make([]models.IntegrationMutationReceipt, 0, len(item.MutationReceipts)+1)
	for _, receipt := range item.MutationReceipts {
		if !receipt.ExpiresAt.After(now) {
			continue
		}
		if receipt.KeyHash == keyHash {
			if receipt.RequestHash != hash {
				return models.IntegrationConnectionResponse{}, ErrIntegrationConflict
			}
			return item.Response(), nil
		}
		receipts = append(receipts, receipt)
	}
	if item.RevokedAt != nil {
		return models.IntegrationConnectionResponse{}, ErrIntegrationRevoked
	}
	if item.Revision != revision {
		return models.IntegrationConnectionResponse{}, ErrIntegrationConflict
	}
	if len(receipts) >= integrationReceiptLimit {
		return models.IntegrationConnectionResponse{}, ErrIntegrationMutationLimit
	}
	if action == "revoke" {
		item.RevokedAt = &now
		item.EncryptedCredentials = ""
		item.CredentialConfigured = false
		item.Status = models.IntegrationDisconnected
		item.Capabilities, item.Permissions = nil, nil
		item.RetryAfterSeconds = 0
	} else {
		if action == "update" {
			if request.Name == nil && request.Credentials == nil {
				return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
			}
			if request.Name != nil {
				name := strings.TrimSpace(*request.Name)
				if name == "" || len(name) > 120 {
					return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
				}
				item.Name = name
			}
		}
		if action == "test" || request.Credentials != nil {
			credentials := request.Credentials
			if credentials == nil {
				decryptor, ok := s.cipher.(CredentialDecryptor)
				if !ok {
					return models.IntegrationConnectionResponse{}, ErrOpenCostCredentialStore
				}
				credentials, err = decryptor.Decrypt(item.EncryptedCredentials)
				if err != nil {
					return models.IntegrationConnectionResponse{}, ErrOpenCostCredentialStore
				}
			} else {
				item.EncryptedCredentials, err = s.cipher.Encrypt(credentials)
				if err != nil {
					return models.IntegrationConnectionResponse{}, err
				}
				item.CredentialConfigured = len(credentials) > 0
			}
			if item.Transport == "agent" {
				if s.agentCosts == nil {
					return models.IntegrationConnectionResponse{}, ErrOpenCostInvalidConfig
				}
				if err := s.agentCosts.ValidateConnection(ctx, w, item.EnvironmentID, item.AgentRegistrationID, credentials); err != nil {
					return models.IntegrationConnectionResponse{}, err
				}
				ctx = agentCostConnectionContext(ctx, item)
			}
			if err := s.check(ctx, &item, credentials); err != nil {
				return models.IntegrationConnectionResponse{}, err
			}
		}
	}
	item.Revision++
	item.UpdatedAt = now
	item.MutationReceipts = append(receipts, models.IntegrationMutationReceipt{KeyHash: keyHash, RequestHash: hash, ExpiresAt: now.Add(24 * time.Hour)})
	if err := store.CompareAndSwap(ctx, revision, item); err != nil {
		if errors.Is(err, ErrIntegrationConflict) {
			// A same-request winner may have committed on another instance.
			current, readErr := s.store.Find(ctx, w, id)
			if readErr != nil {
				return models.IntegrationConnectionResponse{}, readErr
			}
			for _, receipt := range current.MutationReceipts {
				if receipt.KeyHash == keyHash && receipt.RequestHash == hash && receipt.ExpiresAt.After(now) {
					return current.Response(), nil
				}
			}
		}
		return models.IntegrationConnectionResponse{}, err
	}
	return item.Response(), nil
}

func (s *IntegrationConnectionService) check(ctx context.Context, item *models.IntegrationConnection, credentials map[string]string) error {
	item.Status = models.IntegrationUnsupported
	item.Capabilities, item.Permissions = nil, nil
	item.RetryAfterSeconds = 0
	adapter, ok := s.adapters[item.Provider]
	if !ok {
		return nil
	}
	result, err := adapter.Check(ctx, credentials)
	if errors.Is(err, ErrOpenCostInvalidConfig) {
		return ErrOpenCostInvalidConfig
	}
	now := s.now()
	item.LastCheckedAt = &now
	if err != nil {
		switch {
		case errors.Is(err, ErrOpenCostUnauthorized):
			item.Status = models.IntegrationUnauthorized
		case errors.Is(err, ErrOpenCostUnsupported):
			item.Status = models.IntegrationUnsupported
		case errors.Is(err, ErrOpenCostUnavailable):
			item.Status = models.IntegrationDegraded
		default:
			item.Status = models.IntegrationDisconnected
		}
		return nil
	}
	switch result.Status {
	case models.IntegrationHealthy, models.IntegrationDegraded, models.IntegrationDisconnected, models.IntegrationUnauthorized, models.IntegrationUnsupported:
		item.Status = result.Status
	default:
		item.Status = models.IntegrationDegraded
	}
	if item.Status == models.IntegrationHealthy || item.Status == models.IntegrationDegraded {
		item.Capabilities = safeIntegrationClaims(result.Capabilities)
		item.Permissions = safeIntegrationClaims(result.Permissions)
	}
	retry := int(result.RetryAfter / time.Second)
	if retry < 0 {
		retry = 0
	}
	if retry > 3600 {
		retry = 3600
	}
	item.RetryAfterSeconds = retry
	return nil
}

func safeIntegrationClaims(values []string) []string {
	out := []string{}
	for _, value := range values {
		if len(out) >= 64 || len(value) > 80 || value == "" {
			continue
		}
		valid := true
		for _, r := range value {
			allowed := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_:-./", r)
			if !allowed {
				valid = false
				break
			}
		}
		if valid {
			out = append(out, value)
		}
	}
	return out
}
