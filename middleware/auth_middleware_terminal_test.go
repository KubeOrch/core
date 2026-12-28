package middleware

import (
	"context"
	"net/http"
	"strings"
	"time"

	"net/http/httptest"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestAuthMiddlewareRejectsJWTInQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/v1/api/resources/:id/exec/terminal", AuthMiddleware(), func(c *gin.Context) { c.Status(204) })
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/api/resources/507f1f77bcf86cd799439011/exec/terminal?token=jwt-secret", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, 401, w.Code)
	require.NotContains(t, w.Body.String(), "jwt-secret")
}

type countingTicketStore struct {
	ticket   models.TerminalTicket
	consumes int
}

func (s *countingTicketStore) Insert(_ context.Context, ticket models.TerminalTicket) error {
	s.ticket = ticket
	return nil
}
func (s *countingTicketStore) Consume(_ context.Context, hash string, binding models.TerminalTicketBinding, now time.Time) (*models.TerminalTicket, error) {
	s.consumes++
	if s.ticket.UsedAt != nil || s.ticket.Hash != hash || s.ticket.ResourceID != binding.ResourceID || s.ticket.Audience != binding.Audience || s.ticket.Method != binding.Method || !s.ticket.ExpiresAt.After(now) {
		return nil, nil
	}
	s.ticket.UsedAt = &now
	return &s.ticket, nil
}

func TestTerminalTicketCannotAuthenticateAnotherPathOrAmbiguousCredential(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &countingTicketStore{}
	svc := services.NewTerminalTicketService(store)
	resource := primitive.NewObjectID()
	ticket, _, err := svc.Issue(primitive.NewObjectID(), resource, "exec")
	require.NoError(t, err)
	r := gin.New()
	r.Use(AuthMiddlewareWithTerminalTickets(svc))
	for _, path := range []string{"/v1/api/resources/:id/exec/terminal", "/v1/api/resources/:id", "/v1/api/workflows/:id", "/v1/api/clusters/:id", "/v1/api/profile"} {
		r.GET(path, func(c *gin.Context) { c.Status(204) })
	}
	r.POST("/v1/api/resources/:id/exec/terminal", func(c *gin.Context) { c.Status(204) })
	base := "/v1/api/resources/" + resource.Hex() + "/exec/terminal"
	for _, test := range []struct {
		method, path, auth string
		upgrade            bool
	}{
		{http.MethodGet, "/v1/api/resources/" + resource.Hex() + "?ticket=" + ticket, "", true},
		{http.MethodGet, "/v1/api/workflows/" + resource.Hex() + "?ticket=" + ticket, "", true},
		{http.MethodGet, "/v1/api/clusters/" + resource.Hex() + "?ticket=" + ticket, "", true},
		{http.MethodGet, "/v1/api/profile?ticket=" + ticket, "", true},
		{http.MethodPost, base + "?ticket=" + ticket, "", true},
		{http.MethodGet, base + "?ticket=" + ticket, "", false},
		{http.MethodGet, base + "?ticket=" + ticket + "&token=", "", true},
		{http.MethodGet, base + "?ticket=" + ticket + "&ticket=" + ticket, "", true},
		{http.MethodGet, base + "?ticket=" + ticket, "Bearer jwt", true},
		{http.MethodGet, base, "Bearer jwt", true},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(test.method, test.path, nil)
		if test.upgrade {
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Connection", "Upgrade")
		}
		req.Header.Set("Authorization", test.auth)
		r.ServeHTTP(w, req)
		require.Equal(t, 401, w.Code, test.path)
		require.NotContains(t, w.Body.String(), ticket)
	}
	require.Zero(t, store.consumes, "wrong route/ambiguous requests must not consume a valid ticket")
	request := httptest.NewRequest(http.MethodGet, base+"?ticket="+ticket, nil)
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Connection", "Upgrade")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, request)
	require.Equal(t, 204, w.Code)
	require.Equal(t, 1, store.consumes)
}

func TestTerminalTicketRealWebSocketUpgradeAndReplay(t *testing.T) {
	store := &countingTicketStore{}
	svc := services.NewTerminalTicketService(store)
	user, resource := primitive.NewObjectID(), primitive.NewObjectID()
	ticket, _, err := svc.Issue(user, resource, "exec")
	require.NoError(t, err)
	r := gin.New()
	r.GET("/v1/api/resources/:id/exec/terminal", AuthMiddlewareWithTerminalTickets(svc), func(c *gin.Context) {
		identity, err := GetUserID(c)
		if err != nil || identity != user {
			c.AbortWithStatus(403)
			return
		}
		conn, err := (&websocket.Upgrader{}).Upgrade(c.Writer, c.Request, nil)
		if err == nil {
			_ = conn.Close()
		}
	})
	server := httptest.NewServer(r)
	defer server.Close()
	url := strings.Replace(server.URL, "http", "ws", 1) + "/v1/api/resources/" + resource.Hex() + "/exec/terminal?ticket=" + ticket
	conn, response, err := websocket.DefaultDialer.Dial(url, nil)
	require.NoError(t, err)
	require.Equal(t, 101, response.StatusCode)
	_ = conn.Close()
	_, response, err = websocket.DefaultDialer.Dial(url, nil)
	require.Error(t, err)
	require.Equal(t, 401, response.StatusCode)
	_ = response.Body.Close()
}
