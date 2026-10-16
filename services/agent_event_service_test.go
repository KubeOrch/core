package services

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type agentEventFixture struct {
	service *AgentEventService
	store   *repositories.MemoryAgentEventRepository
	auth    AgentWorkspaceReadAuthorization
	reg     models.AgentRegistration
	sess    models.AgentSession
	now     time.Time
}

func newAgentEventFixture(t *testing.T) agentEventFixture {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Millisecond)
	w, e, u, m := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	rid, sid := primitive.NewObjectID(), primitive.NewObjectID()
	reg := models.AgentRegistration{ID: rid, WorkspaceID: w, EnvironmentID: e, Namespace: "apps", Name: "agent-a", Status: models.AgentActive, Capabilities: []string{"observe", "logs"}, CurrentSessionID: sid, UpdatedAt: now}
	sess := models.AgentSession{ID: sid, RegistrationID: rid, WorkspaceID: w, EnvironmentID: e, Namespace: "apps", Capabilities: []string{"observe", "logs"}, CredentialHash: HashAgentSecret("credential"), ExpiresAt: now.Add(time.Hour), LastHeartbeat: now}
	agents := NewMemoryAgentStore()
	require.NoError(t, agents.PutRegistration(reg))
	require.NoError(t, agents.PutSession(sess))
	store := repositories.NewMemoryAgentEventRepository()
	service := NewAgentEventService(store, agents, []byte(strings.Repeat("k", 32)))
	service.now = func() time.Time { return now }
	return agentEventFixture{service: service, store: store, auth: AgentWorkspaceReadAuthorization{WorkspaceID: w, ActorID: u, MembershipID: m, MembershipActive: true, Role: models.MembershipRoleViewer}, reg: reg, sess: sess, now: now}
}

func TestAgentEventReadCursorAndScopeBinding(t *testing.T) {
	f := newAgentEventFixture(t)
	for i := 1; i <= 3; i++ {
		e := models.AgentEvent{ID: primitive.NewObjectID(), WorkspaceID: f.reg.WorkspaceID, EnvironmentID: f.reg.EnvironmentID, Namespace: f.reg.Namespace, RegistrationID: f.reg.ID, SessionID: f.sess.ID, Source: f.reg.ID.Hex(), Sequence: uint64(i), Kind: "Normal", Message: "safe", OccurredAt: f.now.Add(time.Duration(i) * time.Minute)}
		require.NoError(t, f.store.AppendEvent(context.Background(), e))
	}
	page, err := f.service.ListEvents(context.Background(), f.auth, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", Limit: 2})
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.True(t, page.HasMore)
	require.NotNil(t, page.NextCursor)
	next, err := f.service.ListEvents(context.Background(), f.auth, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", Limit: 2, Cursor: *page.NextCursor})
	require.NoError(t, err)
	require.Len(t, next.Items, 1)
	_, err = f.service.ListEvents(context.Background(), f.auth, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", Limit: 2, Cursor: (*page.NextCursor)[:len(*page.NextCursor)-1] + "A"})
	require.ErrorIs(t, err, ErrAgentEventCursor)
	foreign := f.auth
	foreign.ActorID = primitive.NewObjectID()
	_, err = f.service.ListEvents(context.Background(), foreign, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", Limit: 2, Cursor: *page.NextCursor})
	require.ErrorIs(t, err, ErrAgentEventCursor)
	f.service.now = func() time.Time { return f.now.Add(agentEventCursorTTL + time.Second) }
	_, err = f.service.ListEvents(context.Background(), f.auth, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", Limit: 2, Cursor: *page.NextCursor})
	require.ErrorIs(t, err, ErrAgentEventCursor)
}

func TestAgentEventReadFailsClosedOnScopeSourceAndSession(t *testing.T) {
	f := newAgentEventFixture(t)
	inactive := f.auth
	inactive.MembershipActive = false
	_, err := f.service.ListEvents(context.Background(), inactive, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", Limit: 1})
	require.ErrorIs(t, err, ErrAgentEventScope)
	_, err = f.service.ListEvents(context.Background(), f.auth, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: "other", Limit: 1})
	require.ErrorIs(t, err, ErrAgentEventScope)
	_, err = f.service.ListEvents(context.Background(), f.auth, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", Source: "foreign", Limit: 1})
	require.ErrorIs(t, err, ErrAgentEventScope)
	scoped := f.auth
	scoped.AccessScope = &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: f.reg.EnvironmentID.Hex(), Namespaces: []string{"other"}}}}
	_, err = f.service.ListEvents(context.Background(), scoped, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", Limit: 1})
	require.ErrorIs(t, err, ErrAgentEventScope)
	f.service.now = func() time.Time { return f.now.Add(2 * time.Hour) }
	_, err = f.service.ListEvents(context.Background(), f.auth, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", Limit: 1})
	require.ErrorIs(t, err, ErrAgentEventScope)
}

func TestAgentEventRecordRedactsByClosedValidationAndRequiresCapability(t *testing.T) {
	f := newAgentEventFixture(t)
	e := models.AgentEvent{ID: primitive.NewObjectID(), WorkspaceID: f.reg.WorkspaceID, EnvironmentID: f.reg.EnvironmentID, Namespace: f.reg.Namespace, RegistrationID: f.reg.ID, SessionID: f.sess.ID, Source: f.reg.ID.Hex(), Sequence: 1, Kind: "Normal", Message: strings.Repeat("x", models.MaxAgentEventMessageBytes+1), OccurredAt: f.now}
	require.ErrorIs(t, f.service.RecordEvent(context.Background(), f.sess.ID, f.reg.ID, "credential", e), models.ErrInvalidAgentEvent)
	e.Message = "token=must-never-be-returned"
	require.NoError(t, f.service.RecordEvent(context.Background(), f.sess.ID, f.reg.ID, "credential", e))
	page, err := f.service.ListEvents(context.Background(), f.auth, AgentEventFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: f.reg.Namespace, Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, e.Message, page.Items[0].Message)
	bad := e
	bad.Source = "foreign"
	require.ErrorIs(t, f.service.RecordEvent(context.Background(), f.sess.ID, f.reg.ID, "credential", bad), ErrAgentEventScope)
}

func TestAgentLogReadOrderingAndLimit(t *testing.T) {
	f := newAgentEventFixture(t)
	for i := 1; i <= 2; i++ {
		line := models.AgentLogLine{ID: primitive.NewObjectID(), WorkspaceID: f.reg.WorkspaceID, EnvironmentID: f.reg.EnvironmentID, Namespace: f.reg.Namespace, RegistrationID: f.reg.ID, SessionID: f.sess.ID, Source: f.reg.ID.Hex(), Stream: "stdout", Sequence: uint64(i), Line: "line", OccurredAt: f.now.Add(time.Duration(i) * time.Minute)}
		require.NoError(t, f.store.AppendLog(context.Background(), line))
	}
	page, err := f.service.ListLogs(context.Background(), f.auth, AgentLogFilter{RegistrationID: f.reg.ID, EnvironmentID: f.reg.EnvironmentID, Namespace: f.reg.Namespace, Stream: "stdout", Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.True(t, page.HasMore)
	require.Equal(t, uint64(2), page.Items[0].Sequence)
}
