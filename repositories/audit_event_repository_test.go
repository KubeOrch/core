package repositories

import (
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestAuditCursorBindsWorkspaceAndFilters(t *testing.T) {
	workspace := primitive.NewObjectID()
	q := models.AuditQuery{Limit: 20, Action: "plan.created", Outcome: "succeeded", ResourceType: "plan", ActorType: "human", ActorID: primitive.NewObjectID(), ResourceID: primitive.NewObjectID(), From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	event := models.AuditEvent{ID: primitive.NewObjectID(), CreatedAt: q.From.Add(time.Hour)}
	q.Cursor = EncodeAuditCursor(workspace, q, event)
	filter, err := BuildAuditFilter(workspace, q)
	require.NoError(t, err)
	require.Equal(t, workspace, filter["workspace_id"])
	require.Equal(t, q.ResourceID, filter["resource_id"])
	require.NotNil(t, filter["$or"])
	_, err = BuildAuditFilter(primitive.NewObjectID(), q)
	require.ErrorIs(t, err, ErrInvalidCursor)
	variants := []models.AuditQuery{q, q, q, q, q, q}
	variants[0].Action = "release.created"
	variants[1].Outcome = "failed"
	variants[2].ActorID = primitive.NewObjectID()
	variants[3].ResourceID = primitive.NewObjectID()
	variants[4].ResourceType = "application"
	variants[5].From = q.From.Add(time.Second)
	for _, changed := range variants {
		_, err = BuildAuditFilter(workspace, changed)
		require.ErrorIs(t, err, ErrInvalidCursor)
	}
	q.Limit = 100
	_, err = BuildAuditFilter(workspace, q)
	require.NoError(t, err)
	q.Cursor = "bad"
	_, err = BuildAuditFilter(workspace, q)
	require.ErrorIs(t, err, ErrInvalidCursor)
}
func TestAuditQueryRejectsUnboundedAndUnsafeFilters(t *testing.T) {
	for _, q := range []models.AuditQuery{{Limit: 0}, {Limit: 101}, {Limit: 20, Action: "anything"}, {Limit: 20, Outcome: "anything"}, {Limit: 20, ActorType: "robot"}, {Limit: 20, ResourceType: "secret"}, {Limit: 20, From: time.Now(), To: time.Now().Add(-time.Hour)}} {
		_, err := BuildAuditFilter(primitive.NewObjectID(), q)
		require.ErrorIs(t, err, ErrInvalidAuditQuery)
	}
}
