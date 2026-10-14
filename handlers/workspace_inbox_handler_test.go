package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceInboxClosedMutationBodiesAndQueries(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, test := range []struct {
		field, body string
		valid       bool
	}{
		{"enabled", `{"enabled":true}`, true}, {"enabled", `{"enabled":false}`, true}, {"enabled", `{"enabled":null}`, false}, {"enabled", `{"enabled":true,"enabled":false}`, false}, {"enabled", `{"enabled":"true"}`, false}, {"enabled", `{"enabled":{},"workspaceId":"spoofed"}`, false}, {"enabled", `{"enabled":true,"recipientId":"spoofed"}`, false}, {"enabled", `{"enabled":true} {}`, false}, {"enabled", `{}`, false}, {"snapshot", `{"snapshot":"signed"}`, true}, {"snapshot", `{"snapshot":[]}`, false}, {"snapshot", `{"snapshot":""}`, false}, {"", `{}`, true}, {"", `{"read":true}`, false}, {"", `null`, false},
	} {
		t.Run(test.field+test.body, func(t *testing.T) {
			response := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(response)
			c.Request = httptest.NewRequest("POST", "/inbox", strings.NewReader(test.body))
			var decoded struct {
				Enabled  bool   `json:"enabled"`
				Snapshot string `json:"snapshot"`
			}
			require.Equal(t, test.valid, inboxBody(c, &decoded, test.field))
			if !test.valid {
				require.Equal(t, 400, response.Code)
			}
		})
	}
	for _, query := range []string{"?limit=0", "?limit=01", "?limit=101", "?limit=1&limit=2", "?userId=spoofed", "?workspaceId=spoofed", "?environmentId=000000000000000000000000", "?cursor="} {
		response := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(response)
		c.Request = httptest.NewRequest("GET", "/inbox/items"+query, nil)
		_, valid := inboxSelection(c, false)
		require.False(t, valid, query)
		require.Equal(t, 400, response.Code)
	}
	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest("POST", "/inbox?userId=spoofed", strings.NewReader(`{}`))
	var empty struct{}
	require.False(t, inboxBody(c, &empty, ""))
}

func TestLegacyPersonalInboxHandlersRetiredBeforeAnyDatabaseOrStream(t *testing.T) {
	for _, handler := range []gin.HandlerFunc{ListUserNotificationsHandler, UserNotificationUnreadCountHandler, MarkUserNotificationReadHandler, MarkAllUserNotificationsReadHandler, StreamUserNotificationsHandler} {
		response := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(response)
		c.Request = httptest.NewRequest("GET", "/v1/api/user-notifications?token=do-not-copy", nil)
		handler(c)
		require.Equal(t, 410, response.Code)
		require.Contains(t, response.Body.String(), "legacy_inbox_retired")
		require.NotContains(t, response.Body.String(), "do-not-copy")
		require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	}
}
