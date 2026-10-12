package services

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"strings"
	"sync"
	"time"
)

var (
	ErrAgentNotFound   = errors.New("agent registration not found")
	ErrAgentRevoked    = errors.New("agent registration revoked")
	ErrAgentExpired    = errors.New("agent session expired")
	ErrAgentReplay     = errors.New("agent envelope replay")
	ErrAgentCapability = errors.New("agent capability denied")
)

type AgentStore interface {
	PutRegistration(models.AgentRegistration)
	GetRegistration(primitive.ObjectID) (models.AgentRegistration, bool)
	PutSession(models.AgentSession)
	GetSession(primitive.ObjectID) (models.AgentSession, bool)
	UpdateSession(models.AgentSession)
}
type MemoryAgentStore struct {
	mu            sync.RWMutex
	registrations map[primitive.ObjectID]models.AgentRegistration
	sessions      map[primitive.ObjectID]models.AgentSession
}

func NewMemoryAgentStore() *MemoryAgentStore {
	return &MemoryAgentStore{registrations: map[primitive.ObjectID]models.AgentRegistration{}, sessions: map[primitive.ObjectID]models.AgentSession{}}
}
func (s *MemoryAgentStore) PutRegistration(v models.AgentRegistration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registrations[v.ID] = v
}
func (s *MemoryAgentStore) GetRegistration(id primitive.ObjectID) (models.AgentRegistration, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.registrations[id]
	return v, ok
}
func (s *MemoryAgentStore) PutSession(v models.AgentSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[v.ID] = v
}
func (s *MemoryAgentStore) GetSession(id primitive.ObjectID) (models.AgentSession, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.sessions[id]
	return v, ok
}
func (s *MemoryAgentStore) UpdateSession(v models.AgentSession) { s.PutSession(v) }

type AgentRegistrationService struct {
	store      AgentStore
	now        func() time.Time
	sessionTTL time.Duration
}

func NewAgentRegistrationService(store AgentStore) *AgentRegistrationService {
	return &AgentRegistrationService{store: store, now: time.Now, sessionTTL: 5 * time.Minute}
}
func (s *AgentRegistrationService) Create(workspace, environment primitive.ObjectID, namespace, name string, caps []string) (models.AgentRegistration, string, error) {
	if len(caps) == 0 {
		return models.AgentRegistration{}, "", ErrAgentCapability
	}
	secretBytes := make([]byte, 32)
	if _, e := rand.Read(secretBytes); e != nil {
		return models.AgentRegistration{}, "", e
	}
	secret := hex.EncodeToString(secretBytes)
	now := s.now()
	r := models.AgentRegistration{ID: primitive.NewObjectID(), WorkspaceID: workspace, EnvironmentID: environment, Namespace: namespace, Name: name, Status: models.AgentPending, Capabilities: append([]string(nil), caps...), SecretHash: hashAgentSecret(secret), CreatedAt: now, UpdatedAt: now}
	s.store.PutRegistration(r)
	return r, secret, nil
}
func (s *AgentRegistrationService) Enroll(id primitive.ObjectID, secret string) (models.AgentSession, error) {
	r, ok := s.store.GetRegistration(id)
	if !ok {
		return models.AgentSession{}, ErrAgentNotFound
	}
	if r.Status == models.AgentRevoked {
		return models.AgentSession{}, ErrAgentRevoked
	}
	if !secureSecretEqual(r.SecretHash, secret) {
		return models.AgentSession{}, ErrAgentNotFound
	}
	now := s.now()
	session := models.AgentSession{ID: primitive.NewObjectID(), RegistrationID: id, WorkspaceID: r.WorkspaceID, Capabilities: append([]string(nil), r.Capabilities...), ExpiresAt: now.Add(s.sessionTTL), LastHeartbeat: now}
	s.store.PutSession(session)
	r.Status = models.AgentActive
	r.UpdatedAt = now
	s.store.PutRegistration(r)
	return session, nil
}
func (s *AgentRegistrationService) Heartbeat(id primitive.ObjectID, seq uint64) (models.AgentSession, error) {
	sess, ok := s.store.GetSession(id)
	if !ok {
		return sess, ErrAgentNotFound
	}
	r, ok := s.store.GetRegistration(sess.RegistrationID)
	if !ok {
		return sess, ErrAgentNotFound
	}
	now := s.now()
	if r.Status == models.AgentRevoked || sess.RevokedAt != nil {
		return sess, ErrAgentRevoked
	}
	if !sess.ExpiresAt.After(now) {
		return sess, ErrAgentExpired
	}
	if seq <= sess.LastSequence {
		return sess, ErrAgentReplay
	}
	sess.LastSequence = seq
	sess.LastHeartbeat = now
	sess.ExpiresAt = now.Add(s.sessionTTL)
	s.store.UpdateSession(sess)
	return sess, nil
}
func (s *AgentRegistrationService) Revoke(id primitive.ObjectID) error {
	r, ok := s.store.GetRegistration(id)
	if !ok {
		return ErrAgentNotFound
	}
	now := s.now()
	r.Status = models.AgentRevoked
	r.RevokedAt = &now
	r.UpdatedAt = now
	s.store.PutRegistration(r)
	return nil
}
func (s *AgentRegistrationService) ValidateCommand(e models.AgentCommandEnvelope) (models.AgentSession, error) {
	id, err := primitive.ObjectIDFromHex(strings.TrimSpace(e.SessionID))
	if err != nil {
		return models.AgentSession{}, ErrAgentNotFound
	}
	sess, ok := s.store.GetSession(id)
	if !ok {
		return sess, ErrAgentNotFound
	}
	r, ok := s.store.GetRegistration(sess.RegistrationID)
	if !ok {
		return sess, ErrAgentNotFound
	}
	now := s.now()
	if r.Status == models.AgentRevoked || sess.RevokedAt != nil {
		return sess, ErrAgentRevoked
	}
	if !sess.ExpiresAt.After(now) || !e.ExpiresAt.After(now) || e.IssuedAt.After(now.Add(time.Minute)) {
		return sess, ErrAgentExpired
	}
	if e.Sequence <= sess.LastSequence {
		return sess, ErrAgentReplay
	}
	allowed := false
	for _, c := range sess.Capabilities {
		if c == e.Capability {
			allowed = true
			break
		}
	}
	if !allowed {
		return sess, ErrAgentCapability
	}
	sess.LastSequence = e.Sequence
	s.store.UpdateSession(sess)
	return sess, nil
}
func hashAgentSecret(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}
func secureSecretEqual(hash, secret string) bool {
	return subtle.ConstantTimeCompare([]byte(hashAgentSecret(secret)), []byte(hash)) == 1
}
