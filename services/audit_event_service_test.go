package services

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type auditStoreStub struct {
	events []models.AuditEvent
	err    error
}

func (s *auditStoreStub) Append(_ context.Context, e *models.AuditEvent) error {
	s.events = append(s.events, *e)
	return s.err
}
func (s *auditStoreStub) List(context.Context, primitive.ObjectID, models.AuditQuery) ([]models.AuditEvent, string, error) {
	return nil, "", s.err
}
func TestAuditRecordGeneratesFieldsAndPreservesOnlySafeContract(t *testing.T) {
	store := &auditStoreStub{}
	service := NewAuditEventService(store)
	event := models.AuditEvent{ID: primitive.NewObjectID(), CreatedAt: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), WorkspaceID: primitive.NewObjectID(), ActorID: primitive.NewObjectID(), TokenID: primitive.NewObjectID(), OperationID: primitive.NewObjectID(), Action: "api_token.rotated", Outcome: "succeeded", ActorType: "secret", ResourceType: "secret"}
	require.NoError(t, service.Record(context.Background(), event))
	saved := store.events[0]
	require.NotEqual(t, event.ID, saved.ID)
	require.True(t, saved.CreatedAt.After(event.CreatedAt))
	require.Equal(t, "api-token", saved.ActorType)
	require.Equal(t, "api_token", saved.ResourceType)
	raw, _ := json.Marshal(saved)
	require.NotContains(t, string(raw), "secret")
	store.err = errors.New("unavailable")
	require.Error(t, service.Record(context.Background(), event))
}
func TestAuditRejectsInvalidEventWithoutWriting(t *testing.T) {
	store := &auditStoreStub{}
	s := NewAuditEventService(store)
	event := models.AuditEvent{WorkspaceID: primitive.NewObjectID(), ActorID: primitive.NewObjectID(), OperationID: primitive.NewObjectID(), Action: "plan.created", Outcome: "succeeded"}
	for _, change := range []func(*models.AuditEvent){func(e *models.AuditEvent) { e.Action = "arbitrary-secret" }, func(e *models.AuditEvent) { e.ActorID = primitive.NilObjectID }, func(e *models.AuditEvent) { e.Outcome = "arbitrary" }, func(e *models.AuditEvent) { e.WorkspaceID = primitive.NilObjectID }, func(e *models.AuditEvent) { e.OperationID = primitive.NilObjectID }} {
		copy := event
		change(&copy)
		require.Error(t, s.Record(context.Background(), copy))
	}
	require.Empty(t, store.events)
	event.Action = "workspace.created"
	event.Outcome = "attempted"
	event.WorkspaceID = primitive.NilObjectID
	require.NoError(t, s.Record(context.Background(), event))
}
