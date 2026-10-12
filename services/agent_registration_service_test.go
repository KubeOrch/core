package services

import (
	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
	"time"
)

func TestAgentLifecycleScopeReplayAndRevocation(t *testing.T) {
	store := NewMemoryAgentStore()
	now := time.Unix(100, 0)
	s := NewAgentRegistrationService(store)
	s.now = func() time.Time { return now }
	w := primitive.NewObjectID()
	r, secret, err := s.Create(w, primitive.NilObjectID, "default", "dev", []string{"observe"})
	require.NoError(t, err)
	require.NotEmpty(t, secret)
	sess, err := s.Enroll(r.ID, secret)
	require.NoError(t, err)
	_, err = s.Heartbeat(sess.ID, 1)
	require.NoError(t, err)
	_, err = s.Heartbeat(sess.ID, 1)
	require.ErrorIs(t, err, ErrAgentReplay)
	e := models.AgentCommandEnvelope{SessionID: sess.ID.Hex(), Capability: "observe", Sequence: 2, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
	_, err = s.ValidateCommand(e)
	require.NoError(t, err)
	e.Sequence = 2
	_, err = s.ValidateCommand(e)
	require.ErrorIs(t, err, ErrAgentReplay)
	require.NoError(t, s.Revoke(r.ID))
	_, err = s.Heartbeat(sess.ID, 3)
	require.ErrorIs(t, err, ErrAgentRevoked)
}
func TestAgentExpiry(t *testing.T) {
	store := NewMemoryAgentStore()
	now := time.Unix(100, 0)
	s := NewAgentRegistrationService(store)
	s.now = func() time.Time { return now }
	r, secret, _ := s.Create(primitive.NewObjectID(), primitive.NilObjectID, "", "x", []string{"observe"})
	sess, _ := s.Enroll(r.ID, secret)
	now = now.Add(6 * time.Minute)
	_, err := s.Heartbeat(sess.ID, 1)
	require.ErrorIs(t, err, ErrAgentExpired)
}

func TestEnrollmentSecretIsSingleUse(t *testing.T) {
	store := NewMemoryAgentStore()
	s := NewAgentRegistrationService(store)
	r, secret, err := s.Create(primitive.NewObjectID(), primitive.NilObjectID, "", "agent", []string{"observe"})
	require.NoError(t, err)
	_, err = s.Enroll(r.ID, secret)
	require.NoError(t, err)
	_, err = s.Enroll(r.ID, secret)
	require.ErrorIs(t, err, ErrAgentNotFound)
}

func TestAgentEnrollmentRejectsWrongSecret(t *testing.T) {
	store := NewMemoryAgentStore()
	s := NewAgentRegistrationService(store)
	r, _, err := s.Create(primitive.NewObjectID(), primitive.NilObjectID, "", "agent", []string{"observe"})
	require.NoError(t, err)
	_, err = s.Enroll(r.ID, "wrong-secret")
	require.ErrorIs(t, err, ErrAgentNotFound)
}
