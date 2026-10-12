package services

import (
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
	"time"
)

func TestTerminalTicketBindingExpiryAndReplay(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := NewTerminalTicketService()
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
