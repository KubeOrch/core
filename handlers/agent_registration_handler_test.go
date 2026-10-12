package handlers

import (
	"bytes"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"testing"
)

func TestAgentCreateRejectsTrailingJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewAgentRegistrationHandler(services.NewAgentRegistrationService(services.NewMemoryAgentStore()))
	r.POST("/workspaces/:workspaceId/agent-registrations", h.Create)
	req := httptest.NewRequest("POST", "/workspaces/507f1f77bcf86cd799439011/agent-registrations", bytes.NewBufferString(`{"name":"a","capabilities":["observe"]}{"unexpected":true}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 400, w.Code)
}
