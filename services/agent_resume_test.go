package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCertificateResumeSupersedesOldSessionAndPreservesGrants(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryAgentStore()
	s := NewAgentRegistrationService(store)
	resources := []models.AgentResource{{Version: "v1", Resource: "pods"}}
	r, secret, err := s.CreateScopedContext(ctx, primitive.NewObjectID(), primitive.NewObjectID(), "observed", "agent", []string{"observe"}, resources)
	require.NoError(t, err)
	_, _, err = s.ResumeCredentialContext(ctx, r.ID, primitive.NilObjectID)
	require.ErrorIs(t, err, ErrAgentRevoked)
	old, oldBearer, err := s.EnrollCredentialContext(ctx, r.ID, secret)
	require.NoError(t, err)
	current, bearer, err := s.ResumeCredentialContext(ctx, r.ID, old.ID)
	require.NoError(t, err)
	require.Equal(t, old.Namespace, current.Namespace)
	require.Equal(t, old.EnvironmentID, current.EnvironmentID)
	require.Equal(t, resources, current.Resources)
	_, _, err = s.AuthorizeSessionContext(ctx, old.ID, r.ID, oldBearer)
	require.ErrorIs(t, err, ErrAgentRevoked)
	_, _, err = s.AuthorizeSessionContext(ctx, current.ID, r.ID, bearer)
	require.NoError(t, err)
	_, _, err = s.ResumeCredentialContext(ctx, r.ID, old.ID)
	require.ErrorIs(t, err, ErrAgentReplay)
	require.NoError(t, s.Revoke(r.ID))
	_, secret, err = s.ResumeCredentialContext(ctx, r.ID, current.ID)
	require.ErrorIs(t, err, ErrAgentRevoked)
	require.Empty(t, secret)
}
func TestResumeCASOneWinnerAndOrphanSessionsUnauthorized(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryAgentStore()
	s := NewAgentRegistrationService(store)
	r, secret, err := s.Create(primitive.NewObjectID(), primitive.NewObjectID(), "observed", "agent", []string{"observe"})
	require.NoError(t, err)
	old, _, err := s.EnrollCredentialContext(ctx, r.ID, secret)
	require.NoError(t, err)
	var wins atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, _, err := s.ResumeCredentialContext(ctx, r.ID, old.ID); err == nil {
				wins.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	require.Equal(t, int32(1), wins.Load())
	registration, _ := store.GetRegistration(r.ID)
	for _, session := range store.sessions {
		if session.ID != registration.CurrentSessionID {
			_, err := s.HeartbeatContext(ctx, session.ID, 1)
			require.ErrorIs(t, err, ErrAgentRevoked)
		}
	}
}
func TestSelectedResourceGrantsRejectDangerousOrMalformedSelection(t *testing.T) {
	s := NewAgentRegistrationService(NewMemoryAgentStore())
	for _, resource := range []models.AgentResource{{Version: "v1", Resource: "secrets"}, {Version: "v1", Resource: "nodes"}, {Version: "v1", Resource: "pods/exec"}, {Group: "*", Version: "v1", Resource: "*"}} {
		_, secret, err := s.CreateScopedContext(context.Background(), primitive.NewObjectID(), primitive.NewObjectID(), "ns", "agent", []string{"observe"}, []models.AgentResource{resource})
		require.ErrorIs(t, err, ErrAgentCapability)
		require.Empty(t, secret)
	}
}

type blockedResumeSwap struct {
	*MemoryAgentStore
	entered, release chan struct{}
	block            bool
}

func (s *blockedResumeSwap) SwapActiveSessionContext(ctx context.Context, id, expected, next primitive.ObjectID, now time.Time) (bool, error) {
	if s.block {
		close(s.entered)
		<-s.release
	}
	return s.MemoryAgentStore.SwapActiveSessionContext(ctx, id, expected, next, now)
}
func TestRevokeWinsAgainstBlockedResumeCAS(t *testing.T) {
	ctx := context.Background()
	store := &blockedResumeSwap{MemoryAgentStore: NewMemoryAgentStore(), entered: make(chan struct{}), release: make(chan struct{})}
	s := NewAgentRegistrationService(store)
	r, secret, err := s.Create(primitive.NewObjectID(), primitive.NewObjectID(), "ns", "agent", []string{"observe"})
	require.NoError(t, err)
	old, _, err := s.EnrollCredentialContext(ctx, r.ID, secret)
	require.NoError(t, err)
	store.block = true
	done := make(chan struct {
		bearer string
		err    error
	}, 1)
	go func() {
		_, b, e := s.ResumeCredentialContext(ctx, r.ID, old.ID)
		done <- struct {
			bearer string
			err    error
		}{b, e}
	}()
	<-store.entered
	require.NoError(t, s.Revoke(r.ID))
	close(store.release)
	result := <-done
	require.Error(t, result.err)
	require.Empty(t, result.bearer)
	current, _ := store.GetRegistration(r.ID)
	require.Equal(t, models.AgentRevoked, current.Status)
	require.Equal(t, old.ID, current.CurrentSessionID)
}
