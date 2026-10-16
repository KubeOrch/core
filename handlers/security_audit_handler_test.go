package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

type securityHandlerStore struct {
	events     []models.SecurityAuditEvent
	user       *models.User
	reserveErr error
	failAppend int
}

func (s *securityHandlerStore) Reserve(context.Context, primitive.ObjectID, time.Time) error {
	return s.reserveErr
}
func (s *securityHandlerStore) Append(_ context.Context, event models.SecurityAuditEvent) error {
	if s.failAppend == len(s.events)+1 {
		return errors.New("PRIVATE_STORAGE_ERROR")
	}
	s.events = append(s.events, event)
	return nil
}
func (s *securityHandlerStore) CurrentUser(_ context.Context, id primitive.ObjectID) (*models.User, error) {
	if s.user == nil || s.user.ID != id || !s.user.IsActive() {
		return nil, mongo.ErrNoDocuments
	}
	return s.user, nil
}
func (s *securityHandlerStore) List(context.Context, primitive.ObjectID, bool, models.SecurityAuditQuery, repositories.SecurityAuditPosition, time.Time) ([]models.SecurityAuditEvent, bool, error) {
	return []models.SecurityAuditEvent{}, false, nil
}

func TestSecurityAuditAttemptFailurePreventsSecurityEffects(t *testing.T) {
	for _, store := range []*securityHandlerStore{{reserveErr: errors.New("PRIVATE_STORAGE_ERROR")}, {failAppend: 1}} {
		gin.SetMode(gin.TestMode)
		router := gin.New()
		router.Use(SecurityAuditMiddleware(services.NewSecurityAuditService(store)))
		called := false
		router.POST("/v1/api/auth/login", func(c *gin.Context) { called = true; c.JSON(200, gin.H{"token": "PRIVATE_JWT"}) })
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("POST", "/v1/api/auth/login", strings.NewReader(`{"email":"PRIVATE_EMAIL","password":"PRIVATE_PASSWORD"}`)))
		require.Equal(t, 503, response.Code)
		require.False(t, called)
		require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
		require.NotContains(t, response.Body.String(), "PRIVATE_")
	}
}

func TestSecurityAuditUnavailablePreservesUnauthenticatedProtected401(t *testing.T) {
	store := &securityHandlerStore{reserveErr: errors.New("PRIVATE_STORAGE_ERROR")}
	router := gin.New()
	router.Use(SecurityAuditMiddleware(services.NewSecurityAuditService(store)))
	called := false
	router.GET("/v1/api/profile", middleware.AuthMiddleware(), func(c *gin.Context) {
		called = true
		c.JSON(http.StatusOK, gin.H{"profile": "PRIVATE_PROFILE"})
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/api/profile", nil))
	require.Equal(t, http.StatusUnauthorized, response.Code)
	require.False(t, called)
	require.NotContains(t, response.Body.String(), "PRIVATE_")
	require.Empty(t, store.events)
}

func TestSecurityAuditUnavailableStillFailsClosedForSuppliedProtectedCredential(t *testing.T) {
	old := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "security-audit-auth-failure-fixture-key")
	t.Cleanup(func() { viper.Set("JWT_SECRET", old) })
	actor := primitive.NewObjectID()
	token, err := services.GenerateJWTToken(actor, "private@example.test", models.RoleUser)
	require.NoError(t, err)
	store := &securityHandlerStore{reserveErr: errors.New("PRIVATE_STORAGE_ERROR")}
	router := gin.New()
	router.Use(SecurityAuditMiddleware(services.NewSecurityAuditService(store)))
	called := false
	router.GET("/v1/api/profile", middleware.AuthMiddleware(), func(c *gin.Context) {
		called = true
		c.JSON(http.StatusOK, gin.H{"profile": "PRIVATE_PROFILE"})
	})
	request := httptest.NewRequest(http.MethodGet, "/v1/api/profile", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	require.False(t, called)
	require.NotContains(t, response.Body.String(), "PRIVATE_")
	require.Empty(t, store.events)
}

func TestSecurityAuditCompletionFailureWithholdsCredentialsAndRedirect(t *testing.T) {
	store := &securityHandlerStore{failAppend: 2}
	router := gin.New()
	var original gin.ResponseWriter
	router.Use(func(c *gin.Context) { original = c.Writer; c.Next() })
	router.Use(SecurityAuditMiddleware(services.NewSecurityAuditService(store)))
	called := false
	router.GET("/v1/api/auth/oauth/:provider/callback", func(c *gin.Context) {
		called = true
		// Even an earlier retained writer cannot leave headers on a failed reply.
		original.Header().Set("Location", "https://example.test/PRIVATE_ORIGINAL_CODE")
		original.Header().Set("Set-Cookie", "PRIVATE_ORIGINAL_COOKIE")
		original.Header().Set("X-Private", "PRIVATE_ORIGINAL_HEADER")
		original.Header().Set("Content-Length", "123")
		c.Header("Set-Cookie", "PRIVATE_COOKIE")
		c.Header("Location", "https://example.test/PRIVATE_OAUTH_CODE")
		c.JSON(307, gin.H{"token": "PRIVATE_JWT", "inviteCode": "PRIVATE_INVITE"})
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("GET", "/v1/api/auth/oauth/provider/callback?code=PRIVATE_CODE&error_description=PRIVATE_ERROR", nil))
	require.True(t, called)
	require.Equal(t, 503, response.Code)
	require.Empty(t, response.Header().Get("Location"))
	require.Empty(t, response.Header().Get("Set-Cookie"))
	require.Empty(t, response.Header().Get("X-Private"))
	require.Empty(t, response.Header().Get("Content-Length"))
	require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	require.Contains(t, response.Body.String(), "security_audit_completion_unavailable")
	require.NotContains(t, response.Body.String(), "PRIVATE_")
	require.Len(t, store.events, 1)
}

func TestSecurityAuditOAuthRedirectFailureAndPanicAreFailedCompletions(t *testing.T) {
	for _, panics := range []bool{false, true} {
		store := &securityHandlerStore{}
		router := gin.New()
		router.Use(SecurityAuditMiddleware(services.NewSecurityAuditService(store)))
		router.GET("/v1/api/auth/oauth/:provider/callback", func(c *gin.Context) {
			if panics {
				c.Header("Location", "PRIVATE_CODE")
				_, _ = c.Writer.Write([]byte("PRIVATE_JWT"))
				panic("PRIVATE_PROVIDER_ERROR")
			}
			redirectWithError(c, "http://localhost:3001", "Authentication failed")
		})
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", "/v1/api/auth/oauth/provider/callback", nil))
		require.Len(t, store.events, 2)
		require.Equal(t, "failed", store.events[1].Outcome)
		require.Equal(t, store.events[0].OperationID, store.events[1].OperationID)
		require.NotContains(t, response.Body.String(), "PRIVATE_")
		if panics {
			require.Equal(t, 500, response.Code)
			require.Empty(t, response.Header().Get("Location"))
		} else {
			require.Equal(t, 307, response.Code)
		}
	}
}

func TestSecurityAuditCurrentAccountAndStrictQuery(t *testing.T) {
	old := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "security-audit-handler-fixture-signing-key")
	t.Cleanup(func() { viper.Set("JWT_SECRET", old) })
	actor := primitive.NewObjectID()
	store := &securityHandlerStore{user: &models.User{ID: actor, Role: models.RoleUser}}
	service := services.NewSecurityAuditService(store)
	router := gin.New()
	router.Use(SecurityAuditMiddleware(service))
	router.GET("/v1/api/account/security-events", SecurityAuditListHandler(service, false))
	router.GET("/v1/api/platform/security-events", SecurityAuditListHandler(service, true))
	// Deliberately stale platform admin claim must not grant platform authority.
	token, err := services.GenerateJWTToken(actor, "PRIVATE_EMAIL@example.test", models.RoleAdmin)
	require.NoError(t, err)
	invoke := func(path, bearer string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", path, nil)
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	require.Equal(t, 200, invoke("/v1/api/account/security-events", token).Code)
	require.Equal(t, 403, invoke("/v1/api/platform/security-events", token).Code)
	for _, query := range []string{"?actorId=" + primitive.NewObjectID().Hex(), "?limit=51", "?limit=0", "?limit=1&limit=2", "?cursor=", "?from=no", "?outcome=PRIVATE_TOKEN", "?unknown=PRIVATE_PASSWORD"} {
		response := invoke("/v1/api/account/security-events"+query, token)
		require.Equal(t, 400, response.Code, query)
		require.NotContains(t, response.Body.String(), "PRIVATE_")
	}
	require.Equal(t, 401, invoke("/v1/api/account/security-events", "").Code)
	now := time.Now()
	store.user.DeletedAt = &now
	require.Equal(t, 401, invoke("/v1/api/account/security-events", token).Code)
	last := store.events[len(store.events)-1]
	require.Equal(t, "anonymous", last.ActorType)
	require.Equal(t, "failed", last.Outcome)
}

func TestSecurityAuditSuccessReleasesOriginalLegacyResponse(t *testing.T) {
	store := &securityHandlerStore{}
	router := gin.New()
	router.Use(SecurityAuditMiddleware(services.NewSecurityAuditService(store)))
	actor := primitive.NewObjectID()
	router.POST("/v1/api/auth/login", func(c *gin.Context) {
		securityAuditResolvedAccount(c, actor)
		c.Header("X-Original", "retained")
		c.JSON(http.StatusOK, gin.H{"token": "PRIVATE_JWT"})
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("POST", "/v1/api/auth/login", nil))
	require.Equal(t, 200, response.Code)
	require.Equal(t, "retained", response.Header().Get("X-Original"))
	require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	require.Contains(t, response.Body.String(), "PRIVATE_JWT")
	require.Len(t, store.events, 2)
	require.True(t, store.events[0].ActorID.IsZero())
	require.Equal(t, actor, store.events[1].ActorID)
	require.Equal(t, "succeeded", store.events[1].Outcome)
}
