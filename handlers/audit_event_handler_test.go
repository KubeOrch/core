package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type auditRecorderStub struct {
	events []models.AuditEvent
	failAt int
}

func (s *auditRecorderStub) Record(_ context.Context, e models.AuditEvent) error {
	s.events = append(s.events, e)
	if len(s.events) == s.failAt {
		return errors.New("secret database error")
	}
	return nil
}

type auditListStub struct {
	calls     int
	workspace primitive.ObjectID
}

func (s *auditListStub) List(_ context.Context, id primitive.ObjectID, q models.AuditQuery) (models.AuditEventListResponse, error) {
	s.calls++
	s.workspace = id
	return models.AuditEventListResponse{Items: []models.AuditEvent{}}, nil
}
func auditTestRouter(role models.MembershipRole, status models.MembershipStatus, found bool, handler gin.HandlerFunc) (*gin.Engine, string) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	actor, workspace := primitive.NewObjectID(), primitive.NewObjectID()
	r.Use(func(c *gin.Context) { c.Set("userID", actor.Hex()) })
	r.GET("/workspaces/:workspaceId/audit-events", middleware.WorkspaceAuthorizationMiddleware(stubWorkspaceMembershipResolver{find: func(_ context.Context, w, u primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: role, Status: status}, found, nil
	}}), handler)
	return r, "/workspaces/" + workspace.Hex() + "/audit-events"
}
func TestAuditListAuthorization(t *testing.T) {
	for _, tt := range []struct {
		name   string
		role   models.MembershipRole
		status models.MembershipStatus
		found  bool
		want   int
	}{{"owner", models.MembershipRoleOwner, models.MembershipStatusActive, true, 200}, {"admin", models.MembershipRoleAdmin, models.MembershipStatusActive, true, 200}, {"member", models.MembershipRoleMember, models.MembershipStatusActive, true, 403}, {"foreign", models.MembershipRoleOwner, models.MembershipStatusActive, false, 404}, {"disabled", models.MembershipRoleOwner, models.MembershipStatus("disabled"), true, 404}} {
		t.Run(tt.name, func(t *testing.T) {
			app := &auditListStub{}
			r, path := auditTestRouter(tt.role, tt.status, tt.found, NewAuditEventHandler(app).List)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			require.Equal(t, tt.want, w.Code)
			require.Equal(t, tt.want == 200, app.calls == 1)
		})
	}
}
func TestAuditQueryStrictBoundsAndEqualDates(t *testing.T) {
	for _, query := range []string{"?limit=0", "?limit=101", "?limit=x", "?action=secret-value", "?actorType=robot", "?resourceType=secret", "?actorId=bad", "?resourceId=bad", "?outcome=anything", "?from=tomorrow", "?cursor=" + strings.Repeat("a", 1025), "?limit=1&limit=2", "?name=secret", "?action="} {
		t.Run(query[:min(len(query), 35)], func(t *testing.T) {
			app := &auditListStub{}
			r, path := auditTestRouter(models.MembershipRoleOwner, models.MembershipStatusActive, true, NewAuditEventHandler(app).List)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", path+query, nil))
			require.Equal(t, 400, w.Code)
			var problem map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &problem))
			require.Zero(t, app.calls)
		})
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/?from=2026-01-01T00:00:00Z&to=2026-01-01T00:00:00Z", nil)
	q, err := parseAuditQuery(c)
	require.NoError(t, err)
	require.False(t, q.From.IsZero())
	require.Equal(t, q.From, q.To)
}
func TestAuditedMutationDurabilityAndResponse(t *testing.T) {
	for _, tt := range []struct {
		name   string
		failAt int
		want   int
		called bool
	}{{"success", 0, 201, true}, {"before action", 1, 503, false}, {"after action", 2, 503, true}} {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &auditRecorderStub{failAt: tt.failAt}
			called := false
			target := primitive.NewObjectID()
			r := gin.New()
			r.Use(func(c *gin.Context) { c.Set("userID", primitive.NewObjectID().Hex()) })
			r.POST("/", AuditedMutation(recorder, "workspace.created", func(c *gin.Context) {
				called = true
				c.Header("Idempotency-Replayed", "true")
				c.Header("X-Custom", "kept")
				c.JSON(201, gin.H{"id": target.Hex(), "secret": "must-never-be-audited"})
			}))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"secret":"payload"}`)))
			require.Equal(t, tt.want, w.Code)
			require.Equal(t, tt.called, called)
			raw, _ := json.Marshal(recorder.events)
			require.NotContains(t, string(raw), "must-never")
			require.NotContains(t, string(raw), "payload")
			require.NotContains(t, w.Body.String(), "secret database error")
			if tt.failAt == 0 {
				require.Equal(t, "kept", w.Header().Get("X-Custom"))
				require.Equal(t, "true", w.Header().Get("Idempotency-Replayed"))
				require.Contains(t, w.Body.String(), "must-never-be-audited")
				require.Equal(t, target, recorder.events[1].WorkspaceID)
				require.Equal(t, target, recorder.events[1].ResourceID)
				require.Equal(t, "succeeded", recorder.events[1].Outcome)
				require.Equal(t, recorder.events[0].OperationID, recorder.events[1].OperationID)
			}
			if tt.failAt == 2 {
				require.Contains(t, w.Body.String(), "may already have been committed")
				require.NotContains(t, w.Body.String(), "must-never")
				require.Empty(t, w.Header().Get("Idempotency-Replayed"))
			}
		})
	}
}
func TestAuditedMutationBoundsFailedAndNestedToken(t *testing.T) {
	for _, tt := range []struct {
		name    string
		status  int
		body    string
		want    int
		outcome string
	}{{"overflow", 200, strings.Repeat("x", maxAuditResponseBytes+1), 500, "failed"}, {"denied", 403, `{"secret":"hidden"}`, 403, "failed"}, {"token", 201, `{"token":{"id":"123456789012345678901234"},"rawToken":"secret"}`, 201, "succeeded"}} {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &auditRecorderStub{}
			r := gin.New()
			r.Use(func(c *gin.Context) { c.Set("userID", primitive.NewObjectID().Hex()) })
			r.POST("/", AuditedMutation(recorder, "api_token.created", func(c *gin.Context) { c.Data(tt.status, "application/json", []byte(tt.body)) }))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("POST", "/", nil))
			require.Equal(t, tt.want, w.Code)
			require.Equal(t, tt.outcome, recorder.events[1].Outcome)
			if tt.name == "token" {
				require.Equal(t, "123456789012345678901234", recorder.events[1].ResourceID.Hex())
			}
			raw, _ := json.Marshal(recorder.events)
			require.NotContains(t, string(raw), "secret")
			if tt.name == "overflow" {
				require.Less(t, w.Body.Len(), 1000)
			}
		})
	}
}
func TestAuditWriterDoesNotWriteUnderlyingUntilCommitted(t *testing.T) {
	base := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(base)
	w := &auditResponseWriter{ResponseWriter: c.Writer, headers: http.Header{}, status: 200, size: -1}
	w.WriteHeader(201)
	_, err := w.WriteString("data")
	require.NoError(t, err)
	w.Flush()
	require.Zero(t, base.Body.Len())
	require.Equal(t, 201, w.Status())
	require.Equal(t, 4, w.Size())
	require.True(t, w.Written())
	conn, reader, hijackErr := w.Hijack()
	require.Error(t, hijackErr)
	require.Nil(t, conn)
	require.Nil(t, reader)
	require.Nil(t, w.Pusher())

}

type handlerAuditStore struct{ events []models.AuditEvent }

func (s *handlerAuditStore) Append(_ context.Context, e *models.AuditEvent) error {
	s.events = append(s.events, *e)
	return nil
}
func (s *handlerAuditStore) List(context.Context, primitive.ObjectID, models.AuditQuery) ([]models.AuditEvent, string, error) {
	return nil, "", nil
}
func TestScopedMutationRecordsSafeActorTargetAndRequestCorrelation(t *testing.T) {
	store := &handlerAuditStore{}
	recorder := services.NewAuditEventService(store)
	target := primitive.NewObjectID()
	token := primitive.NewObjectID() // Additional token identity represents BetaAuthMiddleware's authenticated token context.
	// Rebuild a scoped route to set identity before the wrapper.
	r := gin.New()
	actor, workspace := primitive.NewObjectID(), primitive.NewObjectID()
	r.Use(func(c *gin.Context) { c.Set("userID", actor.Hex()); c.Set("apiTokenId", token.Hex()) })
	r.POST("/workspaces/:workspaceId/plans/:planId", middleware.WorkspaceAuthorizationMiddleware(stubWorkspaceMembershipResolver{find: func(_ context.Context, w, u primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: models.MembershipRoleAdmin, Status: models.MembershipStatusActive}, true, nil
	}}), AuditedMutation(recorder, "approval.decided", func(c *gin.Context) { c.JSON(200, gin.H{"id": target.Hex(), "diff": "raw secret diff"}) }))
	path := "/workspaces/" + workspace.Hex() + "/plans/" + target.Hex()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
	require.Equal(t, 200, w.Code)
	require.Len(t, store.events, 2)
	for _, event := range store.events {
		require.Equal(t, workspace, event.WorkspaceID)
		require.Equal(t, actor, event.ActorID)
		require.Equal(t, "api-token", event.ActorType)
		require.Equal(t, token, event.TokenID)
		require.Equal(t, "plan", event.ResourceType)
		require.Equal(t, target, event.ResourceID)
		require.Equal(t, w.Header().Get("X-Request-Id"), event.RequestID)
		raw, _ := json.Marshal(event)
		require.NotContains(t, string(raw), "raw secret diff")
	}
}
