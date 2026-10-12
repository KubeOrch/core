package services

import (
	"context"
	"errors"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// AgentPersistence is the context-aware, error-reporting mutation boundary.
// AgentStore's legacy setters are retained only for compatibility/test setup;
// service operations never use them.
type AgentPersistence interface {
	CreateRegistrationContext(context.Context, models.AgentRegistration) error
	LookupRegistrationContext(context.Context, primitive.ObjectID) (models.AgentRegistration, bool, error)
	CreateSessionContext(context.Context, models.AgentSession) error
	LookupSessionContext(context.Context, primitive.ObjectID) (models.AgentSession, bool, error)
	ConsumeEnrollmentContext(context.Context, primitive.ObjectID, string, time.Time) (models.AgentRegistration, bool, error)
	AuthenticateSessionContext(context.Context, primitive.ObjectID, string) (models.AgentSession, bool, error)
	AdvanceSessionContext(context.Context, primitive.ObjectID, uint64, time.Time, time.Time) (models.AgentSession, bool, error)
	RevokeRegistrationContext(context.Context, primitive.ObjectID, primitive.ObjectID, time.Time) (bool, error)
	SwapActiveSessionContext(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, time.Time) (bool, error)
}

var ErrAgentPersistence = errors.New("agent persistence unavailable")

func (s *AgentRegistrationService) persistence() (AgentPersistence, error) {
	p, ok := s.store.(AgentPersistence)
	if !ok {
		return nil, ErrAgentPersistence
	}
	return p, nil
}

func (s *MemoryAgentStore) CreateRegistrationContext(ctx context.Context, v models.AgentRegistration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.registrations[v.ID]; exists {
		return ErrAgentPersistence
	}
	s.registrations[v.ID] = v
	return nil
}
func (s *MemoryAgentStore) LookupRegistrationContext(ctx context.Context, id primitive.ObjectID) (models.AgentRegistration, bool, error) {
	if err := ctx.Err(); err != nil {
		return models.AgentRegistration{}, false, err
	}
	v, ok := s.GetRegistration(id)
	return v, ok, nil
}
func (s *MemoryAgentStore) CreateSessionContext(ctx context.Context, v models.AgentSession) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.sessions[v.ID]; exists {
		return ErrAgentPersistence
	}
	s.sessions[v.ID] = v
	return nil
}
func (s *MemoryAgentStore) LookupSessionContext(ctx context.Context, id primitive.ObjectID) (models.AgentSession, bool, error) {
	if err := ctx.Err(); err != nil {
		return models.AgentSession{}, false, err
	}
	v, ok := s.GetSession(id)
	return v, ok, nil
}
func (s *MemoryAgentStore) ConsumeEnrollmentContext(ctx context.Context, id primitive.ObjectID, secret string, now time.Time) (models.AgentRegistration, bool, error) {
	if err := ctx.Err(); err != nil {
		return models.AgentRegistration{}, false, err
	}
	v, ok := s.ConsumeEnrollment(id, secret, now)
	return v, ok, nil
}
func (s *MemoryAgentStore) AuthenticateSessionContext(ctx context.Context, id primitive.ObjectID, credential string) (models.AgentSession, bool, error) {
	if err := ctx.Err(); err != nil {
		return models.AgentSession{}, false, err
	}
	v, ok := s.AuthenticateSession(id, credential)
	return v, ok, nil
}

// AdvanceSessionContext checks the current lease and sequence under one lock.
// It never replaces a session or clears revoked state.
func (s *MemoryAgentStore) AdvanceSessionContext(ctx context.Context, id primitive.ObjectID, seq uint64, now, expiry time.Time) (models.AgentSession, bool, error) {
	if err := ctx.Err(); err != nil {
		return models.AgentSession{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.sessions[id]
	r, rOK := s.registrations[v.RegistrationID]
	if !ok || !rOK || r.Status != models.AgentActive || (r.CurrentSessionID != primitive.NilObjectID && r.CurrentSessionID != id) || v.RevokedAt != nil || !v.ExpiresAt.After(now) || seq <= v.LastSequence {
		return models.AgentSession{}, false, nil
	}
	v.LastSequence = seq
	v.LastHeartbeat = now
	v.ExpiresAt = expiry
	s.sessions[id] = v
	return v, true, nil
}
func (s *MemoryAgentStore) RevokeRegistrationContext(ctx context.Context, workspace, id primitive.ObjectID, now time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.registrations[id]
	if !ok || r.WorkspaceID != workspace {
		return false, nil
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
	return true, nil
}

// AuthorizeSessionContext is the shared mTLS/session validator for heartbeat
// and observation handlers. All state is reloaded so revocation fails closed.
func (s *AgentRegistrationService) AuthorizeSessionContext(ctx context.Context, id, identity primitive.ObjectID, credential string) (models.AgentSession, models.AgentRegistration, error) {
	p, err := s.persistence()
	if err != nil {
		return models.AgentSession{}, models.AgentRegistration{}, err
	}
	sess, ok, err := p.AuthenticateSessionContext(ctx, id, credential)
	if err != nil {
		return sess, models.AgentRegistration{}, ErrAgentPersistence
	}
	if !ok || identity == primitive.NilObjectID || sess.RegistrationID != identity {
		return sess, models.AgentRegistration{}, ErrAgentNotFound
	}
	r, ok, err := p.LookupRegistrationContext(ctx, sess.RegistrationID)
	if err != nil {
		return sess, r, ErrAgentPersistence
	}
	if !ok {
		return sess, r, ErrAgentNotFound
	}
	if r.Status == models.AgentRevoked || sess.RevokedAt != nil || (r.CurrentSessionID != primitive.NilObjectID && r.CurrentSessionID != id) {
		return sess, r, ErrAgentRevoked
	}
	if r.Status != models.AgentActive || !sess.ExpiresAt.After(s.now()) {
		return sess, r, ErrAgentExpired
	}
	sess.Resources = effectiveAgentResources(sess.Resources, r.Resources)
	sess.Capabilities = effectiveAgentCapabilities(sess.Capabilities, r.Capabilities)
	return sess, r, nil
}
