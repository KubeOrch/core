package middleware

import (
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"testing"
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
