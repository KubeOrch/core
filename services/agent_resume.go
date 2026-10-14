package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var agentNamespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func (s *AgentRegistrationService) GetScopedContext(ctx context.Context, workspace, id primitive.ObjectID) (models.AgentRegistration, error) {
	p, err := s.persistence()
	if err != nil {
		return models.AgentRegistration{}, err
	}
	r, ok, err := p.LookupRegistrationContext(ctx, id)
	if err != nil {
		return r, ErrAgentPersistence
	}
	if !ok || r.WorkspaceID != workspace {
		return models.AgentRegistration{}, ErrAgentNotFound
	}
	return r, nil
}

func ValidAgentNamespace(v string) bool {
	return len(v) > 0 && len(v) <= 63 && agentNamespacePattern.MatchString(v)
}

func (s *AgentRegistrationService) sessionForRegistration(r models.AgentRegistration, credential string, now time.Time) models.AgentSession {
	resources := r.Resources
	if resources == nil {
		resources = models.Stage1AgentResources()
	}
	return models.AgentSession{ID: primitive.NewObjectID(), RegistrationID: r.ID, WorkspaceID: r.WorkspaceID, EnvironmentID: r.EnvironmentID, Namespace: r.Namespace, Capabilities: append([]string(nil), r.Capabilities...), Resources: append([]models.AgentResource{}, resources...), CredentialHash: hashAgentSecret(credential), ExpiresAt: now.Add(s.sessionTTL), LastHeartbeat: now}
}

// ResumeInfoContext must only be called after a verified certificate binds the
// request to this registration. It discloses no credential or enrollment secret.
func (s *AgentRegistrationService) ResumeInfoContext(ctx context.Context, id primitive.ObjectID) (models.AgentRegistration, error) {
	p, err := s.persistence()
	if err != nil {
		return models.AgentRegistration{}, err
	}
	r, ok, err := p.LookupRegistrationContext(ctx, id)
	if err != nil {
		return r, ErrAgentPersistence
	}
	if !ok {
		return r, ErrAgentNotFound
	}
	if r.Status != models.AgentActive {
		return r, ErrAgentRevoked
	}
	return r, nil
}

// ResumeCredentialContext rotates a session with a CAS on the active
// registration. The persisted registration is the only source of grants.
func (s *AgentRegistrationService) ResumeCredentialContext(ctx context.Context, id, expected primitive.ObjectID) (models.AgentSession, string, error) {
	r, err := s.ResumeInfoContext(ctx, id)
	if err != nil {
		return models.AgentSession{}, "", err
	}
	if r.CurrentSessionID != expected {
		return models.AgentSession{}, "", ErrAgentReplay
	}
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return models.AgentSession{}, "", err
	}
	credential := hex.EncodeToString(b)
	now := s.now()
	session := s.sessionForRegistration(r, credential, now)
	p, _ := s.persistence()
	if err = p.CreateSessionContext(ctx, session); err != nil {
		return models.AgentSession{}, "", ErrAgentPersistence
	}
	ok, err := p.SwapActiveSessionContext(ctx, id, expected, session.ID, now)
	if errors.Is(err, models.ErrAgentSourceBusy) {
		return models.AgentSession{}, "", models.ErrAgentSourceBusy
	}
	if err != nil {
		return models.AgentSession{}, "", ErrAgentPersistence
	}
	if !ok {
		return models.AgentSession{}, "", ErrAgentReplay
	}
	current, err := s.ResumeInfoContext(ctx, id)
	if err != nil {
		return models.AgentSession{}, "", err
	}
	if current.CurrentSessionID != session.ID {
		return models.AgentSession{}, "", ErrAgentReplay
	}
	return session, credential, nil
}

func (s *MemoryAgentStore) SwapActiveSessionContext(ctx context.Context, id, expected, next primitive.ObjectID, now time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.registrations[id]
	if !ok || r.Status != models.AgentActive || r.CurrentSessionID != expected {
		return false, nil
	}
	r.CurrentSessionID = next
	r.UpdatedAt = now
	s.registrations[id] = r
	return true, nil
}
