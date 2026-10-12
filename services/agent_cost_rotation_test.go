package services

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type rotatingCostResultStore struct {
	*costTestStore
	once   sync.Once
	rotate func()
}

func (s *rotatingCostResultStore) Get(ctx context.Context, id primitive.ObjectID) (models.AgentCostTask, error) {
	task, err := s.costTestStore.Get(ctx, id)
	if err == nil && task.State == "complete" {
		s.once.Do(s.rotate)
	}
	return task, err
}

// Rotation can happen after completion succeeds but before the caller consumes
// its result. That completed result must not outlive the session that produced it.
func TestCompletedAgentCostResultDeniedAfterCertificateResume(t *testing.T) {
	s, agents, registration, session, credential := costServiceFixture(t)
	rotated := make(chan error, 1)
	s.tasks = &rotatingCostResultStore{costTestStore: s.tasks.(*costTestStore), rotate: func() {
		_, _, err := NewAgentRegistrationService(agents).ResumeCredentialContext(t.Context(), registration.ID, session.ID)
		rotated <- err
	}}
	ctx, cancel := context.WithTimeout(agentCostContext(t.Context(), registration.WorkspaceID, registration.EnvironmentID, registration.ID), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := s.Request(ctx, models.AgentCostRequest{Operation: "installInfo"})
		done <- err
	}()
	task := waitCostTask(t, s, session, credential)
	result := models.AgentCostResult{StatusCode: 200, Body: json.RawMessage(`{"version":"1.120.0"}`)}
	require.NoError(t, s.Complete(t.Context(), session.ID, registration.ID, task.ID, credential, result))
	require.ErrorIs(t, <-done, ErrOpenCostDisconnected)
	require.NoError(t, <-rotated)
	_, err := s.Poll(t.Context(), session.ID, registration.ID, credential)
	require.Error(t, err)
	require.Error(t, s.Complete(t.Context(), session.ID, registration.ID, task.ID, credential, result))
}
