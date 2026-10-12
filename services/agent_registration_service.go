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
	ConsumeEnrollment(primitive.ObjectID, string, time.Time) (models.AgentRegistration, bool)
	AuthenticateSession(primitive.ObjectID, string) (models.AgentSession, bool)
}
type agentRevoker interface {
	RevokeRegistration(primitive.ObjectID, time.Time) bool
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
func (s *MemoryAgentStore) ConsumeEnrollment(id primitive.ObjectID, hash string, now time.Time) (models.AgentRegistration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.registrations[id]
	if !ok || r.Status != models.AgentPending || !r.EnrollmentExpiresAt.After(now) || !secureSecretEqual(r.SecretHash, hash) {
		return models.AgentRegistration{}, false
	}
	r.SecretHash = ""
	r.Status = models.AgentActive
	r.UpdatedAt = now
	s.registrations[id] = r
	return r, true
}
func (s *MemoryAgentStore) AuthenticateSession(id primitive.ObjectID, credential string) (models.AgentSession, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.sessions[id]
	if !ok || !secureSecretEqual(v.CredentialHash, credential) {
		return models.AgentSession{}, false
	}
	return v, true
}
func (s *MemoryAgentStore) RevokeRegistration(id primitive.ObjectID, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.registrations[id]
	if !ok || r.Status == models.AgentRevoked {
		return false
	}
	r.Status = models.AgentRevoked
	r.RevokedAt = &now
	r.UpdatedAt = now
	s.registrations[id] = r
	for sid, v := range s.sessions {
		if v.RegistrationID == id {
			v.RevokedAt = &now
			s.sessions[sid] = v
		}
	}
	return true
}

type AgentRegistrationService struct {
	store      AgentStore
	now        func() time.Time
	sessionTTL time.Duration
}

func NewAgentRegistrationService(store AgentStore) *AgentRegistrationService {
	return &AgentRegistrationService{store: store, now: time.Now, sessionTTL: 5 * time.Minute}
}
func (s *AgentRegistrationService) Create(workspace, environment primitive.ObjectID, namespace, name string, caps []string) (models.AgentRegistration, string, error) {
	if workspace == primitive.NilObjectID || len(caps) == 0 || len(namespace) > 253 || strings.ContainsAny(namespace, " /\\") {
		return models.AgentRegistration{}, "", ErrAgentCapability
	}
	allowedCaps := map[string]bool{"observe": true, "logs": true, "metrics": true, "resources.read": true}
	for _, cap := range caps {
		if !allowedCaps[cap] {
			return models.AgentRegistration{}, "", ErrAgentCapability
		}
	}
	secretBytes := make([]byte, 32)
	if _, e := rand.Read(secretBytes); e != nil {
		return models.AgentRegistration{}, "", e
	}
	secret := hex.EncodeToString(secretBytes)
	now := s.now()
	r := models.AgentRegistration{ID: primitive.NewObjectID(), WorkspaceID: workspace, EnvironmentID: environment, Namespace: namespace, Name: name, Status: models.AgentPending, Capabilities: append([]string(nil), caps...), SecretHash: hashAgentSecret(secret), EnrollmentExpiresAt: now.Add(15 * time.Minute), CreatedAt: now, UpdatedAt: now}
	s.store.PutRegistration(r)
	return r, secret, nil
}
func (s *AgentRegistrationService) Enroll(id primitive.ObjectID, secret string) (models.AgentSession, error) {
	sess, _, err := s.enroll(id, secret)
	return sess, err
}
func (s *AgentRegistrationService) enroll(id primitive.ObjectID, secret string) (models.AgentSession, string, error) {
	now := s.now()
	r, ok := s.store.ConsumeEnrollment(id, secret, now)
	if !ok {
		return models.AgentSession{}, "", ErrAgentNotFound
	}
	credentialBytes := make([]byte, 32)
	if _, err := rand.Read(credentialBytes); err != nil {
		return models.AgentSession{}, "", err
	}
	credential := hex.EncodeToString(credentialBytes)
	session := models.AgentSession{ID: primitive.NewObjectID(), RegistrationID: id, WorkspaceID: r.WorkspaceID, Capabilities: append([]string(nil), r.Capabilities...), CredentialHash: hashAgentSecret(credential), ExpiresAt: now.Add(s.sessionTTL), LastHeartbeat: now}
	s.store.PutSession(session)
	return session, credential, nil
}
func (s *AgentRegistrationService) EnrollCredential(id primitive.ObjectID, secret string) (models.AgentSession, string, error) {
	return s.enroll(id, secret)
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
func (s *AgentRegistrationService) HeartbeatAuthenticated(id primitive.ObjectID, credential string, seq uint64) (models.AgentSession, error) {
	if _, ok := s.store.AuthenticateSession(id, credential); !ok {
		return models.AgentSession{}, ErrAgentNotFound
	}
	return s.Heartbeat(id, seq)
}
func (s *AgentRegistrationService) Revoke(id primitive.ObjectID) error {
	if revoker, ok := s.store.(agentRevoker); ok {
		if !revoker.RevokeRegistration(id, s.now()) {
			return ErrAgentNotFound
		}
		return nil
	}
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
func HashAgentSecret(secret string) string { return hashAgentSecret(secret) }
func secureSecretEqual(hash, secret string) bool {
	return subtle.ConstantTimeCompare([]byte(hashAgentSecret(secret)), []byte(hash)) == 1
}
