package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"testing"
	"time"
)

type handlerTokenStore struct{ token models.APIToken }

func (s *handlerTokenStore) Insert(_ context.Context, t models.APIToken) error {
	s.token = t
	return nil
}
func (s *handlerTokenStore) FindHash(_ context.Context, h string) (models.APIToken, error) {
	if s.token.Hash == h {
		return s.token, nil
	}
	return models.APIToken{}, repositories.ErrAPITokenNotFound
}
func (s *handlerTokenStore) Find(_ context.Context, w, id primitive.ObjectID) (models.APIToken, error) {
	if s.token.ID == id && s.token.WorkspaceID == w {
		return s.token, nil
	}
	return models.APIToken{}, repositories.ErrAPITokenNotFound
}
func (s *handlerTokenStore) List(_ context.Context, w, u primitive.ObjectID, all bool, limit int, cursor primitive.ObjectID) ([]models.APIToken, error) {
	if s.token.ID.IsZero() {
		return []models.APIToken{}, nil
	}
	return []models.APIToken{s.token}, nil
}
func (s *handlerTokenStore) Rotate(_ context.Context, t models.APIToken, h string, now time.Time) error {
	s.token.Hash = h
	s.token.RotationCount++
	return nil
}
func (s *handlerTokenStore) Revoke(_ context.Context, t models.APIToken, now time.Time) error {
	s.token.RevokedAt = &now
	return nil
}
func (s *handlerTokenStore) Touch(context.Context, models.APIToken, time.Time) error { return nil }

type handlerTokenMembership struct {
	user primitive.ObjectID
	role models.MembershipRole
}

func (s handlerTokenMembership) FindMembership(_ context.Context, w, u primitive.ObjectID) (models.Membership, bool, error) {
	return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: s.user, Role: s.role, Status: models.MembershipStatusActive}, true, nil
}
func tokenHandlerRouter(store *handlerTokenStore, w, u primitive.ObjectID, role models.MembershipRole) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.RequestIDMiddleware(), middleware.LogsMiddleware(), func(c *gin.Context) { c.Set("userID", u.Hex()); c.Next() })
	group := router.Group("/workspaces/:workspaceId")
	group.Use(middleware.WorkspaceAuthorizationMiddleware(handlerTokenMembership{u, role}))
	handler := NewAPITokenHandler(services.NewAPITokenService(store))
	group.POST("/api-tokens", handler.Create)
	group.GET("/api-tokens", handler.List)
	group.POST("/api-tokens/:tokenId/rotate", handler.Rotate)
	group.POST("/api-tokens/:tokenId/revoke", handler.Revoke)
	return router
}
func TestAPITokenHTTPShowOnceLifecycleAndLogRedaction(t *testing.T) {
	w, u := primitive.NewObjectID(), primitive.NewObjectID()
	store := &handlerTokenStore{}
	router := tokenHandlerRouter(store, w, u, models.MembershipRoleMember)
	var logs bytes.Buffer
	logger := logrus.StandardLogger()
	old := logger.Out
	logger.SetOutput(&logs)
	t.Cleanup(func() { logger.SetOutput(old) })
	input := models.CreateAPITokenRequest{Name: "CI", Scopes: []string{"applications:read"}, ExpiresAt: time.Now().UTC().Add(time.Hour)}
	body, _ := json.Marshal(input)
	request := httptest.NewRequest("POST", "/workspaces/"+w.Hex()+"/api-tokens", bytes.NewReader(body))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, 201, response.Code, response.Body.String())
	require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	var issued models.APITokenSecretResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &issued))
	require.NotEmpty(t, issued.Secret)
	require.NotContains(t, logs.String(), issued.Secret)
	require.NotContains(t, logs.String(), store.token.Hash)
	list := httptest.NewRecorder()
	router.ServeHTTP(list, httptest.NewRequest("GET", "/workspaces/"+w.Hex()+"/api-tokens", nil))
	require.Equal(t, 200, list.Code)
	require.NotContains(t, list.Body.String(), issued.Secret)
	require.NotContains(t, list.Body.String(), store.token.Hash)
	require.NotContains(t, list.Body.String(), "secret")
	rotate := httptest.NewRecorder()
	router.ServeHTTP(rotate, httptest.NewRequest("POST", "/workspaces/"+w.Hex()+"/api-tokens/"+issued.Token.ID+"/rotate", nil))
	require.Equal(t, 200, rotate.Code)
	var rotated models.APITokenSecretResponse
	require.NoError(t, json.Unmarshal(rotate.Body.Bytes(), &rotated))
	require.NotEqual(t, issued.Secret, rotated.Secret)
	require.NotContains(t, logs.String(), rotated.Secret)
	revoked := httptest.NewRecorder()
	router.ServeHTTP(revoked, httptest.NewRequest("POST", "/workspaces/"+w.Hex()+"/api-tokens/"+issued.Token.ID+"/revoke", nil))
	require.Equal(t, 204, revoked.Code)
	require.NotNil(t, store.token.RevokedAt)
}
func TestAPITokenHTTPRejectsUnknownFieldsAndRoleEscalation(t *testing.T) {
	w, u := primitive.NewObjectID(), primitive.NewObjectID()
	for _, body := range []string{`{"name":"CI","scopes":["applications:read"],"expiresAt":"2099-01-01T00:00:00Z","unknown":true}`, `{"name":"CI","scopes":["memberships:write"],"expiresAt":"2099-01-01T00:00:00Z"}`} {
		store := &handlerTokenStore{}
		router := tokenHandlerRouter(store, w, u, models.MembershipRoleMember)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("POST", "/workspaces/"+w.Hex()+"/api-tokens", bytes.NewBufferString(body)))
		require.Contains(t, []int{400, 403}, response.Code)
		require.True(t, store.token.ID.IsZero())
	}
}
