package services

import (
	"context"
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
	PutRegistration(models.AgentRegistration) error
	GetRegistration(primitive.ObjectID) (models.AgentRegistration, bool)
	PutSession(models.AgentSession) error
	GetSession(primitive.ObjectID) (models.AgentSession, bool)
	UpdateSession(models.AgentSession) error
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
func (s *MemoryAgentStore) PutRegistration(v models.AgentRegistration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registrations[v.ID] = v
	return nil
}
func (s *MemoryAgentStore) GetRegistration(id primitive.ObjectID) (models.AgentRegistration, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.registrations[id]
	return v, ok
}
func (s *MemoryAgentStore) PutSession(v models.AgentSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[v.ID] = v
	return nil
}
func (s *MemoryAgentStore) GetSession(id primitive.ObjectID) (models.AgentSession, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.sessions[id]
	return v, ok
}
func (s *MemoryAgentStore) UpdateSession(v models.AgentSession) error { return s.PutSession(v) }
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
	return s.CreateContext(context.Background(), workspace, environment, namespace, name, caps)
}
func (s *AgentRegistrationService) CreateContext(ctx context.Context, workspace, environment primitive.ObjectID, namespace, name string, caps []string) (models.AgentRegistration, string, error) {
	return s.CreateScopedContext(ctx, workspace, environment, namespace, name, caps, nil)
}
func (s *AgentRegistrationService) CreateScopedContext(ctx context.Context, workspace, environment primitive.ObjectID, namespace, name string, caps []string, resources []models.AgentResource) (models.AgentRegistration, string, error) {
	if strings.TrimSpace(name) == "" || len(name) > 128 || len(caps) > 32 {
		return models.AgentRegistration{}, "", ErrAgentCapability
	}
	if resources != nil {
		if environment == primitive.NilObjectID || !ValidAgentNamespace(namespace) || len(resources) == 0 || len(resources) > 13 {
			return models.AgentRegistration{}, "", ErrAgentCapability
		}
		seen := map[models.AgentResource]bool{}
		for _, resource := range resources {
			allowed := false
			for _, supported := range models.Stage1AgentResources() {
				if resource == supported {
					allowed = true
					break
				}
			}
			if !allowed || resource.Resource == "secrets" || seen[resource] {
				return models.AgentRegistration{}, "", ErrAgentCapability
			}
			seen[resource] = true
		}
	}
	if workspace == primitive.NilObjectID || len(caps) == 0 || len(namespace) > 253 || strings.ContainsAny(namespace, " /\\") {
		return models.AgentRegistration{}, "", ErrAgentCapability
	}
	allowedCaps := map[string]bool{"observe": true, "logs": true, "metrics": true, "resources.read": true, models.AgentCostCapability: true, models.AgentEventsCapability: true, models.AgentLogsCapability: true, models.AgentRolloutCapability: true}
	for _, cap := range caps {
		if !allowedCaps[cap] {
			return models.AgentRegistration{}, "", ErrAgentCapability
		}
	}
	if observationContains(caps, models.AgentEventsCapability) || observationContains(caps, models.AgentLogsCapability) {
		if !observationContains(caps, "observe") || environment.IsZero() || !ValidAgentNamespace(namespace) || len(resources) == 0 {
			return models.AgentRegistration{}, "", ErrAgentCapability
		}
		pods, jobs := false, false
		for _, resource := range resources {
			if resource.Version == "v1" && resource.Resource == "pods" && resource.Group == "" {
				pods = true
			}
			if resource.Version == "v1" && resource.Resource == "jobs" && resource.Group == "batch" {
				jobs = true
			}
		}
		if observationContains(caps, models.AgentLogsCapability) && !pods || observationContains(caps, models.AgentEventsCapability) && !pods && !jobs {
			return models.AgentRegistration{}, "", ErrAgentCapability
		}
	}
	secretBytes := make([]byte, 32)
	if observationContains(caps, models.AgentRolloutCapability) {
		if !observationContains(caps, "observe") || environment.IsZero() || !ValidAgentNamespace(namespace) || len(resources) == 0 {
			return models.AgentRegistration{}, "", ErrAgentCapability
		}
		for _, grant := range models.RolloutResources() {
			found := false
			for _, r := range resources {
				if r == grant {
					found = true
				}
			}
			if !found {
				return models.AgentRegistration{}, "", ErrAgentCapability
			}
		}
	}
	if _, e := rand.Read(secretBytes); e != nil {
		return models.AgentRegistration{}, "", e
	}
	secret := hex.EncodeToString(secretBytes)
	now := s.now()
	r := models.AgentRegistration{ID: primitive.NewObjectID(), WorkspaceID: workspace, EnvironmentID: environment, Namespace: namespace, Name: name, Status: models.AgentPending, Capabilities: append([]string(nil), caps...), SecretHash: hashAgentSecret(secret), EnrollmentExpiresAt: now.Add(15 * time.Minute), CreatedAt: now, UpdatedAt: now}
	r.Resources = append([]models.AgentResource(nil), resources...)
	p, err := s.persistence()
	if err != nil {
		return models.AgentRegistration{}, "", err
	}
	if err := p.CreateRegistrationContext(ctx, r); err != nil {
		var quota *models.WorkspaceQuotaExceeded
		if errors.As(err, &quota) || errors.Is(err, models.ErrWorkspaceQuotaUnavailable) || errors.Is(err, models.ErrWorkspaceQuotaConflict) {
			return models.AgentRegistration{}, "", err
		}
		return models.AgentRegistration{}, "", ErrAgentPersistence
	}
	return r, secret, nil
}
func (s *AgentRegistrationService) Enroll(id primitive.ObjectID, secret string) (models.AgentSession, error) {
	sess, _, err := s.enroll(id, secret)
	return sess, err
}
func (s *AgentRegistrationService) enroll(id primitive.ObjectID, secret string) (models.AgentSession, string, error) {
	return s.EnrollCredentialContext(context.Background(), id, secret)
}
func (s *AgentRegistrationService) EnrollCredentialContext(ctx context.Context, id primitive.ObjectID, secret string) (models.AgentSession, string, error) {
	now := s.now()
	credentialBytes := make([]byte, 32)
	if _, err := rand.Read(credentialBytes); err != nil {
		return models.AgentSession{}, "", err
	}
	credential := hex.EncodeToString(credentialBytes)
	p, err := s.persistence()
	if err != nil {
		return models.AgentSession{}, "", err
	}
	r, ok, err := p.ConsumeEnrollmentContext(ctx, id, secret, now)
	if err != nil {
		return models.AgentSession{}, "", ErrAgentPersistence
	}
	if !ok {
		return models.AgentSession{}, "", ErrAgentNotFound
	}
	session := s.sessionForRegistration(r, credential, now)
	if err := p.CreateSessionContext(ctx, session); err != nil {
		return models.AgentSession{}, "", ErrAgentPersistence
	}
	if ok, err := p.SwapActiveSessionContext(ctx, id, primitive.NilObjectID, session.ID, now); err != nil || !ok {
		if err != nil {
			return models.AgentSession{}, "", ErrAgentPersistence
		}
		return models.AgentSession{}, "", ErrAgentRevoked
	}
	current, found, err := p.LookupRegistrationContext(ctx, id)
	if err != nil {
		return models.AgentSession{}, "", ErrAgentPersistence
	}
	if !found || current.Status != models.AgentActive {
		return models.AgentSession{}, "", ErrAgentRevoked
	}
	if current.CurrentSessionID != session.ID {
		return models.AgentSession{}, "", ErrAgentReplay
	}
	return session, credential, nil
}
func (s *AgentRegistrationService) EnrollCredential(id primitive.ObjectID, secret string) (models.AgentSession, string, error) {
	return s.enroll(id, secret)
}
func (s *AgentRegistrationService) Heartbeat(id primitive.ObjectID, seq uint64) (models.AgentSession, error) {
	return s.HeartbeatContext(context.Background(), id, seq)
}
func (s *AgentRegistrationService) HeartbeatContext(ctx context.Context, id primitive.ObjectID, seq uint64) (models.AgentSession, error) {
	p, err := s.persistence()
	if err != nil {
		return models.AgentSession{}, err
	}
	sess, ok, err := p.LookupSessionContext(ctx, id)
	if err != nil {
		return sess, ErrAgentPersistence
	}
	if !ok {
		return sess, ErrAgentNotFound
	}
	r, ok, err := p.LookupRegistrationContext(ctx, sess.RegistrationID)
	if err != nil {
		return sess, ErrAgentPersistence
	}
	if !ok {
		return sess, ErrAgentNotFound
	}
	now := s.now()
	if r.Status == models.AgentRevoked || sess.RevokedAt != nil || (r.CurrentSessionID != primitive.NilObjectID && r.CurrentSessionID != sess.ID) {
		return sess, ErrAgentRevoked
	}
	if !sess.ExpiresAt.After(now) {
		return sess, ErrAgentExpired
	}
	if seq <= sess.LastSequence {
		return sess, ErrAgentReplay
	}
	updated, ok, err := p.AdvanceSessionContext(ctx, id, seq, now, now.Add(s.sessionTTL))
	if err != nil {
		return models.AgentSession{}, ErrAgentPersistence
	}
	if !ok {
		return models.AgentSession{}, ErrAgentReplay
	}
	updated.Resources = effectiveAgentResources(updated.Resources, r.Resources)
	updated.Capabilities = effectiveAgentCapabilities(updated.Capabilities, r.Capabilities)
	return updated, nil
}
func (s *AgentRegistrationService) HeartbeatAuthenticated(id primitive.ObjectID, credential string, seq uint64) (models.AgentSession, error) {
	if _, ok := s.store.AuthenticateSession(id, credential); !ok {
		return models.AgentSession{}, ErrAgentNotFound
	}
	return s.Heartbeat(id, seq)
}

// HeartbeatMTLS binds the bearer session to the independently verified
// certificate registration identity. No certificate or bearer is logged.
func (s *AgentRegistrationService) HeartbeatMTLS(id, registration primitive.ObjectID, credential string, seq uint64) (models.AgentSession, error) {
	return s.HeartbeatMTLSContext(context.Background(), id, registration, credential, seq)
}
func (s *AgentRegistrationService) HeartbeatMTLSContext(ctx context.Context, id, registration primitive.ObjectID, credential string, seq uint64) (models.AgentSession, error) {
	_, _, err := s.AuthorizeSessionContext(ctx, id, registration, credential)
	if err != nil {
		return models.AgentSession{}, err
	}
	return s.HeartbeatContext(ctx, id, seq)
}
func (s *AgentRegistrationService) Revoke(id primitive.ObjectID) error {
	r, ok := s.store.GetRegistration(id)
	if !ok {
		return ErrAgentNotFound
	}
	return s.RevokeScopedContext(context.Background(), r.WorkspaceID, id)
}
func (s *AgentRegistrationService) RevokeScopedContext(ctx context.Context, workspace, id primitive.ObjectID) error {
	p, err := s.persistence()
	if err != nil {
		return err
	}
	ok, err := p.RevokeRegistrationContext(ctx, workspace, id, s.now())
	if errors.Is(err, models.ErrAgentSourceBusy) {
		return models.ErrAgentSourceBusy
	}
	if err != nil {
		return ErrAgentPersistence
	}
	if !ok {
		return ErrAgentNotFound
	}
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
	if r.Status == models.AgentRevoked || sess.RevokedAt != nil || (r.CurrentSessionID != primitive.NilObjectID && r.CurrentSessionID != sess.ID) {
		return sess, ErrAgentRevoked
	}
	if !sess.ExpiresAt.After(now) || !e.ExpiresAt.After(now) || e.IssuedAt.After(now.Add(time.Minute)) {
		return sess, ErrAgentExpired
	}
	if e.Sequence <= sess.LastSequence {
		return sess, ErrAgentReplay
	}
	allowed := false
	for _, c := range effectiveAgentCapabilities(sess.Capabilities, r.Capabilities) {
		if c == e.Capability {
			allowed = true
			break
		}
	}
	if !allowed {
		return sess, ErrAgentCapability
	}
	p, err := s.persistence()
	if err != nil {
		return sess, err
	}
	updated, ok, err := p.AdvanceSessionContext(context.Background(), id, e.Sequence, now, sess.ExpiresAt)
	if err != nil {
		return models.AgentSession{}, ErrAgentPersistence
	}
	if !ok {
		return models.AgentSession{}, ErrAgentReplay
	}
	return updated, nil
}
func hashAgentSecret(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}
func HashAgentSecret(secret string) string { return hashAgentSecret(secret) }
func secureSecretEqual(hash, secret string) bool {
	return subtle.ConstantTimeCompare([]byte(hashAgentSecret(secret)), []byte(hash)) == 1
}
