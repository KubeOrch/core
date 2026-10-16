package services

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

type securityAuditMemory struct {
	users      map[primitive.ObjectID]*models.User
	events     []models.SecurityAuditEvent
	listed     []models.SecurityAuditEvent
	more       bool
	reserveErr error
	appendErr  error
}

func (m *securityAuditMemory) Reserve(context.Context, primitive.ObjectID, time.Time) error {
	return m.reserveErr
}
func (m *securityAuditMemory) Append(_ context.Context, e models.SecurityAuditEvent) error {
	if m.appendErr == nil {
		m.events = append(m.events, e)
	}
	return m.appendErr
}
func (m *securityAuditMemory) CurrentUser(_ context.Context, id primitive.ObjectID) (*models.User, error) {
	u := m.users[id]
	if u == nil || !u.IsActive() {
		return nil, mongo.ErrNoDocuments
	}
	return u, nil
}
func (m *securityAuditMemory) List(context.Context, primitive.ObjectID, bool, models.SecurityAuditQuery, repositories.SecurityAuditPosition, time.Time) ([]models.SecurityAuditEvent, bool, error) {
	return m.listed, m.more, nil
}

func TestSecurityAuditAnonymousPrivacyAndTrustedCompletion(t *testing.T) {
	store := &securityAuditMemory{}
	svc := NewSecurityAuditService(store)
	attempt, err := svc.Begin(t.Context(), "account.password_login", "PRIVATE_EMAIL_PASSWORD_INVITE", primitive.NilObjectID)
	require.NoError(t, err)
	require.True(t, ValidSecurityAuditEvent(attempt))
	require.NoError(t, svc.Complete(t.Context(), attempt, primitive.NilObjectID, false, "rejected"))
	for _, event := range store.events {
		body, marshalErr := json.Marshal(event)
		require.NoError(t, marshalErr)
		require.NotContains(t, string(body), "PRIVATE_")
		require.NotContains(t, string(body), "actorId")
		require.NotContains(t, string(body), "subjectId")
		require.NotContains(t, string(body), "workspace")
	}
	actor := primitive.NewObjectID()
	require.NoError(t, svc.Complete(t.Context(), attempt, actor, true, "ignored untrusted reason"))
	completion := store.events[2]
	require.Equal(t, attempt.OperationID, completion.OperationID)
	require.Equal(t, attempt.RequestID, completion.RequestID)
	require.Equal(t, "human", completion.ActorType)
	require.Equal(t, actor, completion.SubjectID)
	require.Equal(t, "completed", completion.Reason)
	require.Equal(t, models.SecurityAuditRetention, attempt.ExpiresAt.Sub(attempt.CreatedAt))
}

func TestSecurityAuditInvalidEvidenceCannotBeCompleted(t *testing.T) {
	store := &securityAuditMemory{}
	svc := NewSecurityAuditService(store)
	_, err := svc.Begin(t.Context(), "PRIVATE_RAW_ACTION", uuid.NewString(), primitive.NilObjectID)
	require.Error(t, err)
	attempt, err := svc.Begin(t.Context(), "account.registered", uuid.NewString(), primitive.NilObjectID)
	require.NoError(t, err)
	for _, corrupt := range []func(*models.SecurityAuditEvent){
		func(e *models.SecurityAuditEvent) { e.Action = "raw-email@example.test" },
		func(e *models.SecurityAuditEvent) { e.RequestID = "PRIVATE_TOKEN" },
		func(e *models.SecurityAuditEvent) { e.SubjectID = primitive.NewObjectID() },
		func(e *models.SecurityAuditEvent) { e.Phase = "completed" },
		func(e *models.SecurityAuditEvent) {
			e.ExpiresAt = e.CreatedAt.Add(models.SecurityAuditRetention + time.Hour)
		},
		func(e *models.SecurityAuditEvent) {
			e.CreatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			e.ExpiresAt = e.CreatedAt.Add(models.SecurityAuditRetention)
		},
		func(e *models.SecurityAuditEvent) {
			e.CreatedAt = time.Date(9999, 12, 1, 0, 0, 0, 0, time.UTC)
			e.ExpiresAt = e.CreatedAt.Add(models.SecurityAuditRetention)
		},
		func(e *models.SecurityAuditEvent) {
			e.CreatedAt = e.CreatedAt.In(time.FixedZone("not-UTC", 3600))
		},
	} {
		bad := attempt
		corrupt(&bad)
		require.Error(t, svc.Complete(t.Context(), bad, primitive.NilObjectID, true, "completed"))
	}
	require.Error(t, svc.Complete(t.Context(), attempt, primitive.NilObjectID, false, "PRIVATE_REASON"))
}

func TestSecurityAuditCurrentRoleAndSignedCursorBoundaries(t *testing.T) {
	old := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "security-audit-unit-fixture-signing-key")
	t.Cleanup(func() { viper.Set("JWT_SECRET", old) })
	actor, other := primitive.NewObjectID(), primitive.NewObjectID()
	store := &securityAuditMemory{users: map[primitive.ObjectID]*models.User{actor: {ID: actor, Role: models.RoleAdmin}, other: {ID: other, Role: models.RoleAdmin}}}
	svc := NewSecurityAuditService(store)
	first, err := svc.Begin(t.Context(), "account.profile_read", uuid.NewString(), actor)
	require.NoError(t, err)
	second := first
	second.ID = primitive.NewObjectID()
	store.listed, store.more = []models.SecurityAuditEvent{first, second}, true
	q := models.SecurityAuditQuery{Limit: 1}
	response, err := svc.List(t.Context(), actor, true, q)
	require.NoError(t, err)
	require.Len(t, response.Items, 1)
	require.True(t, response.PageInfo.HasMore)
	cursor := *response.PageInfo.NextCursor
	viper.Set("JWT_SECRET", "wrong-security-audit-signing-key")
	_, err = svc.List(t.Context(), actor, true, models.SecurityAuditQuery{Limit: 1, Cursor: cursor})
	require.ErrorIs(t, err, ErrSecurityAuditQuery)
	viper.Set("JWT_SECRET", "")
	_, err = svc.List(t.Context(), actor, true, models.SecurityAuditQuery{Limit: 1, Cursor: cursor})
	require.Error(t, err)
	viper.Set("JWT_SECRET", "security-audit-unit-fixture-signing-key")
	for _, test := range []struct {
		actor    primitive.ObjectID
		platform bool
		q        models.SecurityAuditQuery
	}{
		{other, true, models.SecurityAuditQuery{Limit: 1, Cursor: cursor}},
		{actor, false, models.SecurityAuditQuery{Limit: 1, Cursor: cursor}},
		{actor, true, models.SecurityAuditQuery{Limit: 2, Cursor: cursor}},
		{actor, true, models.SecurityAuditQuery{Limit: 1, Action: "account.registered", Cursor: cursor}},
		{actor, true, models.SecurityAuditQuery{Limit: 1, Cursor: cursor + "tampered"}},
	} {
		_, err = svc.List(t.Context(), test.actor, test.platform, test.q)
		require.ErrorIs(t, err, ErrSecurityAuditQuery)
	}
	store.users[actor].Role = models.RoleUser
	_, err = svc.List(t.Context(), actor, true, models.SecurityAuditQuery{Limit: 1, Cursor: cursor})
	require.ErrorIs(t, err, ErrSecurityAuditForbidden)
	_, err = svc.List(t.Context(), actor, false, models.SecurityAuditQuery{Limit: 1, Cursor: cursor})
	require.ErrorIs(t, err, ErrSecurityAuditQuery)
	now := time.Now()
	store.users[actor].DeletedAt = &now
	_, err = svc.List(t.Context(), actor, false, q)
	require.ErrorIs(t, err, ErrSecurityAuditUnauthorized)
}

func TestSecurityAuditPageValidatesLookaheadBeforeCounts(t *testing.T) {
	old := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "security-audit-unit-fixture-signing-key")
	t.Cleanup(func() { viper.Set("JWT_SECRET", old) })
	actor := primitive.NewObjectID()
	store := &securityAuditMemory{users: map[primitive.ObjectID]*models.User{actor: {ID: actor, Role: models.RoleUser}}}
	svc := NewSecurityAuditService(store)
	first, err := svc.Begin(t.Context(), "account.profile_read", uuid.NewString(), actor)
	require.NoError(t, err)
	lookahead := first
	lookahead.ID = primitive.NewObjectID()
	lookahead.ActorID, lookahead.SubjectID = primitive.NewObjectID(), primitive.NewObjectID()
	store.listed, store.more = []models.SecurityAuditEvent{first, lookahead}, true
	response, err := svc.List(t.Context(), actor, false, models.SecurityAuditQuery{Limit: 1})
	require.Error(t, err)
	require.Empty(t, response.Items)
	require.False(t, response.PageInfo.HasMore)
	store.reserveErr = errors.New("private storage error")
	_, err = svc.Begin(t.Context(), "account.profile_read", uuid.NewString(), actor)
	require.Error(t, err)
}
