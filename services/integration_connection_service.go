package services

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"io"
	"strings"
	"sync"
	"time"
)

var ErrIntegrationNotFound = models.ErrIntegrationNotFound
var ErrInvalidIntegration = errors.New("invalid integration connection")

type IntegrationConnectionStore interface {
	Insert(context.Context, models.IntegrationConnection) error
	Find(context.Context, primitive.ObjectID, primitive.ObjectID) (models.IntegrationConnection, error)
	List(context.Context, primitive.ObjectID) ([]models.IntegrationConnection, error)
	Update(context.Context, models.IntegrationConnection) error
}
type IntegrationReplayStore interface {
	FindIdempotent(context.Context, primitive.ObjectID, primitive.ObjectID, string) (models.IntegrationConnection, error)
}
type CredentialCipher interface {
	Encrypt(map[string]string) (string, error)
}
type UnconfiguredCredentialCipher struct{}

func (UnconfiguredCredentialCipher) Encrypt(map[string]string) (string, error) {
	return "", errors.New("integration credential encryption is not configured")
}

type AESCredentialCipher struct{ aead cipher.AEAD }

func NewAESCredentialCipher(key []byte) (*AESCredentialCipher, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	return &AESCredentialCipher{aead: a}, nil
}
func (c *AESCredentialCipher) Encrypt(values map[string]string) (string, error) {
	if len(values) == 0 {
		return "", nil
	}
	plain := []byte{}
	for k, v := range values {
		if strings.TrimSpace(k) == "" {
			return "", ErrInvalidIntegration
		}
		plain = append(plain, []byte(fmt.Sprintf("%s=%s\n", k, v))...)
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	return base64.RawStdEncoding.EncodeToString(append(nonce, c.aead.Seal(nil, nonce, plain, nil)...)), nil
}

type IntegrationAdapter interface {
	Provider() string
	Check(context.Context, map[string]string) (IntegrationCheckResult, error)
}
type IntegrationCheckResult struct {
	Status       models.IntegrationStatus
	Capabilities []string
	Permissions  []string
	RetryAfter   time.Duration
}
type FakeIntegrationAdapter struct {
	ProviderName string
	Result       IntegrationCheckResult
}

func (f FakeIntegrationAdapter) Provider() string { return f.ProviderName }
func (f FakeIntegrationAdapter) Check(context.Context, map[string]string) (IntegrationCheckResult, error) {
	if f.Result.Status == "" {
		f.Result.Status = models.IntegrationHealthy
	}
	return f.Result, nil
}

type integrationReplay struct {
	hash     string
	response models.IntegrationConnectionResponse
}
type IntegrationConnectionService struct {
	store    IntegrationConnectionStore
	cipher   CredentialCipher
	adapters map[string]IntegrationAdapter
	now      func() time.Time
	replayMu sync.Mutex
	replay   map[string]integrationReplay
}

func NewIntegrationConnectionService(store IntegrationConnectionStore, cipher CredentialCipher, adapters ...IntegrationAdapter) *IntegrationConnectionService {
	m := map[string]IntegrationAdapter{}
	for _, a := range adapters {
		m[a.Provider()] = a
	}
	return &IntegrationConnectionService{store: store, cipher: cipher, adapters: m, now: func() time.Time { return time.Now().UTC() }, replay: map[string]integrationReplay{}}
}
func (s *IntegrationConnectionService) Create(ctx context.Context, w, actor primitive.ObjectID, key string, r models.CreateIntegrationConnectionRequest) (models.IntegrationConnectionResponse, error) {
	payload, _ := json.Marshal(r)
	hash := fmt.Sprintf("%x", sha256.Sum256(payload))
	replayKey := w.Hex() + ":" + actor.Hex() + ":" + key
	s.replayMu.Lock()
	if prior, ok := s.replay[replayKey]; ok {
		s.replayMu.Unlock()
		if prior.hash != hash {
			return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
		}
		return prior.response, nil
	}
	s.replayMu.Unlock()
	if persisted, ok := s.store.(IntegrationReplayStore); ok {
		if prior, err := persisted.FindIdempotent(ctx, w, actor, key); err == nil {
			response := prior.Response()
			if prior.RequestHash != hash {
				return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
			}
			s.replayMu.Lock()
			s.replay[replayKey] = integrationReplay{hash: hash, response: response}
			s.replayMu.Unlock()
			return response, nil
		}
	}
	r.Provider = strings.TrimSpace(r.Provider)
	r.Name = strings.TrimSpace(r.Name)
	if r.Provider == "" || len(r.Provider) > 80 || r.Name == "" || len(r.Name) > 120 {
		return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
	}
	enc, err := s.cipher.Encrypt(r.Credentials)
	if err != nil {
		return models.IntegrationConnectionResponse{}, err
	}
	now := s.now()
	status := models.IntegrationUnsupported
	caps, perms := []string{}, []string{}
	if a, ok := s.adapters[r.Provider]; ok {
		result, e := a.Check(ctx, r.Credentials)
		if e != nil {
			return models.IntegrationConnectionResponse{}, e
		}
		status = result.Status
		caps = append(caps, result.Capabilities...)
		perms = append(perms, result.Permissions...)
	}
	item := models.IntegrationConnection{ID: primitive.NewObjectID(), WorkspaceID: w, CreatedBy: actor, IdempotencyKey: key, RequestHash: hash, Provider: r.Provider, Name: r.Name, Status: status, Capabilities: caps, Permissions: perms, EncryptedCredentials: enc, CredentialConfigured: len(r.Credentials) > 0, CreatedAt: now, UpdatedAt: now}
	if err := s.store.Insert(ctx, item); err != nil {
		return models.IntegrationConnectionResponse{}, err
	}
	response := item.Response()
	s.replayMu.Lock()
	s.replay[replayKey] = integrationReplay{hash: hash, response: response}
	s.replayMu.Unlock()
	return response, nil
}
func (s *IntegrationConnectionService) Get(ctx context.Context, w, id primitive.ObjectID) (models.IntegrationConnectionResponse, error) {
	i, e := s.store.Find(ctx, w, id)
	if e != nil {
		return models.IntegrationConnectionResponse{}, e
	}
	return i.Response(), nil
}
func (s *IntegrationConnectionService) List(ctx context.Context, w primitive.ObjectID) (models.IntegrationConnectionListResponse, error) {
	items, e := s.store.List(ctx, w)
	if e != nil {
		return models.IntegrationConnectionListResponse{}, e
	}
	r := models.IntegrationConnectionListResponse{Items: make([]models.IntegrationConnectionResponse, 0, len(items))}
	for _, i := range items {
		r.Items = append(r.Items, i.Response())
	}
	return r, nil
}
