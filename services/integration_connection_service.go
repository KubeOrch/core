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

// CredentialDecryptor is an optional read-side capability for adapters that
// need to make outbound requests using credentials stored on a connection.
// Keeping it separate from CredentialCipher preserves compatibility with
// callers that only provide an encrypt-on-write implementation.
type CredentialDecryptor interface {
	Decrypt(string) (map[string]string, error)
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
	for k := range values {
		if strings.TrimSpace(k) == "" {
			return "", ErrInvalidIntegration
		}
	}
	plain, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	return base64.RawStdEncoding.EncodeToString(append(nonce, c.aead.Seal(nil, nonce, plain, nil)...)), nil
}

func (c *AESCredentialCipher) Decrypt(encoded string) (map[string]string, error) {
	if strings.TrimSpace(encoded) == "" {
		return map[string]string{}, nil
	}
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	if len(raw) < c.aead.NonceSize() {
		return nil, errors.New("invalid encrypted integration credentials")
	}
	nonce, ciphertext := raw[:c.aead.NonceSize()], raw[c.aead.NonceSize():]
	plain, err := c.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, errors.New("invalid encrypted integration credentials")
	}
	values := map[string]string{}
	if len(plain) > 0 && plain[0] == '{' {
		if err := json.Unmarshal(plain, &values); err != nil {
			return nil, errors.New("invalid encrypted integration credentials")
		}
		return values, nil
	}
	for _, line := range strings.Split(string(plain), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) == "" {
			return nil, errors.New("invalid encrypted integration credentials")
		}
		values[key] = value
	}
	return values, nil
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
	store      IntegrationConnectionStore
	cipher     CredentialCipher
	adapters   map[string]IntegrationAdapter
	now        func() time.Time
	replayMu   sync.Mutex
	replay     map[string]integrationReplay
	agentCosts *AgentCostService
}

func NewIntegrationConnectionService(store IntegrationConnectionStore, cipher CredentialCipher, adapters ...IntegrationAdapter) *IntegrationConnectionService {
	m := map[string]IntegrationAdapter{}
	for _, a := range adapters {
		m[a.Provider()] = a
	}
	return &IntegrationConnectionService{store: store, cipher: cipher, adapters: m, now: func() time.Time { return time.Now().UTC() }, replay: map[string]integrationReplay{}}
}

func (s *IntegrationConnectionService) WithAgentCosts(a *AgentCostService) *IntegrationConnectionService {
	s.agentCosts = a
	return s
}
func (s *IntegrationConnectionService) Create(ctx context.Context, w, actor primitive.ObjectID, key string, r models.CreateIntegrationConnectionRequest) (models.IntegrationConnectionResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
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
		} else if !errors.Is(err, ErrIntegrationNotFound) {
			return models.IntegrationConnectionResponse{}, err
		}
	}
	r.Provider = strings.TrimSpace(r.Provider)
	r.Name = strings.TrimSpace(r.Name)
	if r.Provider == "" || len(r.Provider) > 80 || r.Name == "" || len(r.Name) > 120 {
		return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
	}
	transport := r.Transport
	if transport == "" {
		transport = "direct"
	}
	registration, environment := primitive.NilObjectID, primitive.NilObjectID
	var err error
	if transport == "agent" {
		registration, err = primitive.ObjectIDFromHex(r.AgentRegistrationID)
		if err != nil {
			return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
		}
		environment, err = primitive.ObjectIDFromHex(r.EnvironmentID)
		if err != nil || r.Provider != OpenCostProvider || s.agentCosts == nil {
			return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
		}
		if err = s.agentCosts.ValidateConnection(ctx, w, environment, registration, r.Credentials); err != nil {
			return models.IntegrationConnectionResponse{}, err
		}
		ctx = agentCostContext(ctx, w, environment, registration)
	} else if transport != "direct" || r.AgentRegistrationID != "" || r.EnvironmentID != "" {
		return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
	}
	enc, err := s.cipher.Encrypt(r.Credentials)
	if err != nil {
		return models.IntegrationConnectionResponse{}, err
	}
	now := s.now()
	status := models.IntegrationUnsupported
	caps, perms := []string{}, []string{}
	var lastCheckedAt *time.Time
	retryAfterSeconds := 0
	if a, ok := s.adapters[r.Provider]; ok {
		result, e := a.Check(ctx, r.Credentials)
		if e != nil {
			return models.IntegrationConnectionResponse{}, e
		}
		status = result.Status
		caps = append(caps, result.Capabilities...)
		perms = append(perms, result.Permissions...)
		lastCheckedAt = &now
		retryAfterSeconds = int(result.RetryAfter / time.Second)
		if retryAfterSeconds < 0 {
			retryAfterSeconds = 0
		}
		if retryAfterSeconds > 3600 {
			retryAfterSeconds = 3600
		}
	}
	item := models.IntegrationConnection{ID: primitive.NewObjectID(), WorkspaceID: w, CreatedBy: actor, IdempotencyKey: key, RequestHash: hash, Provider: r.Provider, Name: r.Name, Transport: transport, AgentRegistrationID: registration, EnvironmentID: environment, Status: status, Capabilities: caps, Permissions: perms, EncryptedCredentials: enc, CredentialConfigured: len(r.Credentials) > 0, LastCheckedAt: lastCheckedAt, RetryAfterSeconds: retryAfterSeconds, CreatedAt: now, UpdatedAt: now}
	if err := s.store.Insert(ctx, item); err != nil {
		if errors.Is(err, models.ErrDuplicateIntegrationCreationKey) {
			if persisted, ok := s.store.(IntegrationReplayStore); ok {
				prior, lookupErr := persisted.FindIdempotent(ctx, w, actor, key)
				if lookupErr != nil {
					return models.IntegrationConnectionResponse{}, lookupErr
				}
				if prior.RequestHash != hash {
					return models.IntegrationConnectionResponse{}, ErrInvalidIntegration
				}
				return prior.Response(), nil
			}
		}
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
