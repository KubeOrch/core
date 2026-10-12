package services

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type failedAgentPersistence struct {
	*MemoryAgentStore
	operation string
}

func (s *failedAgentPersistence) CreateRegistrationContext(ctx context.Context, v models.AgentRegistration) error {
	if s.operation == "registration" {
		return errors.New("db failure")
	}
	return s.MemoryAgentStore.CreateRegistrationContext(ctx, v)
}
func (s *failedAgentPersistence) CreateSessionContext(ctx context.Context, v models.AgentSession) error {
	if s.operation == "session" {
		return errors.New("db failure")
	}
	return s.MemoryAgentStore.CreateSessionContext(ctx, v)
}
func (s *failedAgentPersistence) AdvanceSessionContext(ctx context.Context, id primitive.ObjectID, seq uint64, now, expires time.Time) (models.AgentSession, bool, error) {
	if s.operation == "heartbeat" {
		return models.AgentSession{}, false, errors.New("db failure")
	}
	return s.MemoryAgentStore.AdvanceSessionContext(ctx, id, seq, now, expires)
}
func (s *failedAgentPersistence) RevokeRegistrationContext(ctx context.Context, w, id primitive.ObjectID, now time.Time) (bool, error) {
	if s.operation == "revoke" {
		return false, errors.New("db failure")
	}
	return s.MemoryAgentStore.RevokeRegistrationContext(ctx, w, id, now)
}

func TestAgentPersistenceFailuresNeverReturnSuccessOrCredential(t *testing.T) {
	store := &failedAgentPersistence{MemoryAgentStore: NewMemoryAgentStore(), operation: "registration"}
	svc := NewAgentRegistrationService(store)
	r, secret, err := svc.Create(primitive.NewObjectID(), primitive.NilObjectID, "ns", "agent", []string{"observe"})
	require.ErrorIs(t, err, ErrAgentPersistence)
	require.Empty(t, secret)
	require.Equal(t, primitive.NilObjectID, r.ID)
	store.operation = ""
	r, secret, err = svc.Create(primitive.NewObjectID(), primitive.NilObjectID, "ns", "agent", []string{"observe"})
	require.NoError(t, err)
	store.operation = "session"
	session, credential, err := svc.EnrollCredential(r.ID, secret)
	require.ErrorIs(t, err, ErrAgentPersistence)
	require.Empty(t, credential)
	require.Equal(t, primitive.NilObjectID, session.ID)
	store.operation = ""
	r, secret, err = svc.Create(primitive.NewObjectID(), primitive.NilObjectID, "ns", "agent", []string{"observe"})
	require.NoError(t, err)
	session, credential, err = svc.EnrollCredential(r.ID, secret)
	require.NoError(t, err)
	store.operation = "heartbeat"
	_, err = svc.HeartbeatMTLS(session.ID, r.ID, credential, 1)
	require.ErrorIs(t, err, ErrAgentPersistence)
	store.operation = "revoke"
	err = svc.RevokeScopedContext(context.Background(), r.WorkspaceID, r.ID)
	require.ErrorIs(t, err, ErrAgentPersistence)
}

func TestAgentConcurrentHeartbeatCASAndScopedRevocation(t *testing.T) {
	store := NewMemoryAgentStore()
	svc := NewAgentRegistrationService(store)
	r, secret, err := svc.Create(primitive.NewObjectID(), primitive.NilObjectID, "ns", "agent", []string{"observe"})
	require.NoError(t, err)
	session, credential, err := svc.EnrollCredential(r.ID, secret)
	require.NoError(t, err)
	var wins atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := svc.HeartbeatMTLS(session.ID, r.ID, credential, 1); err == nil {
				wins.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	require.Equal(t, int32(1), wins.Load())
	require.ErrorIs(t, svc.RevokeScopedContext(context.Background(), primitive.NewObjectID(), r.ID), ErrAgentNotFound)
	_, err = svc.HeartbeatMTLS(session.ID, r.ID, credential, 2)
	require.NoError(t, err)
	require.NoError(t, svc.RevokeScopedContext(context.Background(), r.WorkspaceID, r.ID))
	_, err = svc.HeartbeatMTLS(session.ID, r.ID, credential, 3)
	require.ErrorIs(t, err, ErrAgentRevoked)
	stored, _ := store.GetSession(session.ID)
	require.NotNil(t, stored.RevokedAt)
	require.Equal(t, uint64(2), stored.LastSequence)
}

type blockedAgentAdvance struct {
	*MemoryAgentStore
	entered, release chan struct{}
}

func (s *blockedAgentAdvance) AdvanceSessionContext(ctx context.Context, id primitive.ObjectID, seq uint64, now, expiry time.Time) (models.AgentSession, bool, error) {
	close(s.entered)
	<-s.release
	return s.MemoryAgentStore.AdvanceSessionContext(ctx, id, seq, now, expiry)
}

func TestConcurrentRevokeCannotBeOverwrittenByHeartbeat(t *testing.T) {
	store := &blockedAgentAdvance{MemoryAgentStore: NewMemoryAgentStore(), entered: make(chan struct{}), release: make(chan struct{})}
	svc := NewAgentRegistrationService(store)
	r, secret, err := svc.Create(primitive.NewObjectID(), primitive.NilObjectID, "ns", "agent", []string{"observe"})
	require.NoError(t, err)
	session, credential, err := svc.EnrollCredential(r.ID, secret)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { _, err := svc.HeartbeatMTLS(session.ID, r.ID, credential, 1); done <- err }()
	<-store.entered
	require.NoError(t, svc.RevokeScopedContext(context.Background(), r.WorkspaceID, r.ID))
	close(store.release)
	require.Error(t, <-done)
	stored, _ := store.GetSession(session.ID)
	require.NotNil(t, stored.RevokedAt)
	require.Equal(t, uint64(0), stored.LastSequence)
}

type blockedAgentSessionCreate struct {
	*MemoryAgentStore
	entered, release chan struct{}
}

func (s *blockedAgentSessionCreate) CreateSessionContext(ctx context.Context, v models.AgentSession) error {
	close(s.entered)
	<-s.release
	return s.MemoryAgentStore.CreateSessionContext(ctx, v)
}

func TestEnrollmentCannotReturnCredentialAfterConcurrentRevocation(t *testing.T) {
	store := &blockedAgentSessionCreate{MemoryAgentStore: NewMemoryAgentStore(), entered: make(chan struct{}), release: make(chan struct{})}
	svc := NewAgentRegistrationService(store)
	r, secret, err := svc.Create(primitive.NewObjectID(), primitive.NilObjectID, "ns", "agent", []string{"observe"})
	require.NoError(t, err)
	type result struct {
		credential string
		err        error
	}
	done := make(chan result, 1)
	go func() { _, credential, err := svc.EnrollCredential(r.ID, secret); done <- result{credential, err} }()
	<-store.entered
	require.NoError(t, svc.RevokeScopedContext(context.Background(), r.WorkspaceID, r.ID))
	close(store.release)
	out := <-done
	require.ErrorIs(t, out.err, ErrAgentRevoked)
	require.Empty(t, out.credential)
}
