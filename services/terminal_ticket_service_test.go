package services

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
	"time"
)

func TestTerminalTicketBindingExpiryAndReplay(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := NewTerminalTicketService(&testTicketStore{items: map[string]models.TerminalTicket{}})
	s.now = func() time.Time { return now }
	u, r := primitive.NewObjectID(), primitive.NewObjectID()
	ticket, _, err := s.Issue(u, r, "exec")
	require.NoError(t, err)
	require.NoError(t, s.Consume(ticket, u, r, TerminalTicketAudience, "exec"))
	require.ErrorIs(t, s.Consume(ticket, u, r, TerminalTicketAudience, "exec"), ErrTerminalTicketReplay)
	ticket, _, err = s.Issue(u, r, "exec")
	require.NoError(t, err)
	require.ErrorIs(t, s.Consume(ticket, primitive.NewObjectID(), r, TerminalTicketAudience, "exec"), ErrTerminalTicketInvalid)
	now = now.Add(3 * time.Minute)
	require.ErrorIs(t, s.Consume(ticket, u, r, TerminalTicketAudience, "exec"), ErrTerminalTicketExpired)
}

type testTicketStore struct {
	mu      sync.Mutex
	items   map[string]models.TerminalTicket
	failure error
}

func (s *testTicketStore) Insert(ctx context.Context, ticket models.TerminalTicket) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return s.failure
	}
	s.items[ticket.Hash] = ticket
	return nil
}

func (s *testTicketStore) Consume(ctx context.Context, hash string, b models.TerminalTicketBinding, now time.Time) (*models.TerminalTicket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return nil, s.failure
	}
	t, found := s.items[hash]
	if !found || t.UsedAt != nil || !t.ExpiresAt.After(now) || t.ResourceID != b.ResourceID || t.Audience != b.Audience || t.Method != b.Method || (!b.UserID.IsZero() && t.UserID != b.UserID) {
		return nil, nil
	}
	t.UsedAt = &now
	s.items[hash] = t
	return &t, nil
}

func TestTerminalTicketConcurrentInstancesAndBindings(t *testing.T) {
	store := &testTicketStore{items: map[string]models.TerminalTicket{}}
	a, b := NewTerminalTicketService(store), NewTerminalTicketService(store)
	u, resource := primitive.NewObjectID(), primitive.NewObjectID()
	ticket, _, err := a.Issue(u, resource, "exec")
	require.NoError(t, err)
	for hash, value := range store.items {
		require.Len(t, hash, 64)
		require.NotEqual(t, ticket, hash)
		require.Equal(t, u, value.UserID)
	}
	for _, binding := range []models.TerminalTicketBinding{
		{UserID: primitive.NewObjectID(), ResourceID: resource, Audience: TerminalTicketAudience, Method: "exec"},
		{UserID: u, ResourceID: primitive.NewObjectID(), Audience: TerminalTicketAudience, Method: "exec"},
		{UserID: u, ResourceID: resource, Audience: "other", Method: "exec"},
		{UserID: u, ResourceID: resource, Audience: TerminalTicketAudience, Method: "logs"},
	} {
		require.ErrorIs(t, b.Consume(ticket, binding.UserID, binding.ResourceID, binding.Audience, binding.Method), ErrTerminalTicketInvalid)
	}
	var winners atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			svc := a
			if i%2 == 1 {
				svc = b
			}
			if _, err := svc.ConsumeForResource(ticket, resource, TerminalTicketAudience, "exec"); err == nil {
				winners.Add(1)
			}
		}(i)
	}
	wg.Wait()
	require.Equal(t, int32(1), winners.Load())
}

func TestTerminalTicketStorageFailureNeverReturnsCredentials(t *testing.T) {
	store := &testTicketStore{items: map[string]models.TerminalTicket{}}
	s := NewTerminalTicketService(store)
	u, resource := primitive.NewObjectID(), primitive.NewObjectID()
	ticket, _, err := s.Issue(u, resource, "exec")
	require.NoError(t, err)
	store.failure = errors.New("database failed with secret diagnostics")
	_, err = s.ConsumeForResource(ticket, resource, TerminalTicketAudience, "exec")
	require.ErrorIs(t, err, ErrTerminalTicketStoreUnavailable)
	require.NotContains(t, err.Error(), "secret")
	ticket, expiry, err := s.Issue(u, resource, "exec")
	require.ErrorIs(t, err, ErrTerminalTicketStoreUnavailable)
	require.Empty(t, ticket)
	require.True(t, expiry.IsZero())
	require.ErrorIs(t, s.Consume("invalid", u, resource, TerminalTicketAudience, "exec"), ErrTerminalTicketInvalid)
}
