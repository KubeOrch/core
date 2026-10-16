package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type credentialUnreadableBody struct{}

func (credentialUnreadableBody) Read([]byte) (int, error) { panic("retired credential body read") }
func (credentialUnreadableBody) Close() error             { return nil }

func TestRetiredWorkspaceCredentialRoutesBeforeMembershipBodyAndAudit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"community", "hosted"} {
		t.Run(mode, func(t *testing.T) {
			router := gin.New()
			group := router.Group("/v1/api/workspaces")
			group.Use(func(c *gin.Context) { c.Set("userID", "unparsed-retired-identity"); c.Next() })
			registerRetiredWorkspaceCredentialRoutes(group)
			group.Group("/:workspaceId", func(c *gin.Context) { panic("membership or audit accessed") }).GET("/unrelated", func(c *gin.Context) { c.Status(204) })
			require.Len(t, router.Routes(), 17)
			for _, route := range router.Routes() {
				if strings.HasSuffix(route.Path, "/unrelated") {
					continue
				}
				path := strings.NewReplacer(":workspaceId", "bad-workspace", ":id", "bad-id").Replace(route.Path)
				request := httptest.NewRequest(route.Method, path+"?ignored=true", nil)
				request.Body = credentialUnreadableBody{}
				response := httptest.NewRecorder()
				require.NotPanics(t, func() { router.ServeHTTP(response, request) })
				require.Equal(t, http.StatusGone, response.Code)
				require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
				var problem struct{ Code, Detail, Instance string }
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &problem))
				require.Equal(t, "legacy_credential_surface_retired", problem.Code)
				require.Empty(t, problem.Detail)
				require.Equal(t, path, problem.Instance)
			}
		})
	}
}

func TestRetiredWorkspaceCredentialRoutesRejectTokensBeforeUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	group := router.Group("/v1/api/workspaces")
	group.Use(func(c *gin.Context) { c.Set("apiTokenId", "retired-token"); c.Next() })
	registerRetiredWorkspaceCredentialRoutes(group)
	request := httptest.NewRequest("POST", "/v1/api/workspaces/invalid/notification-channels/invalid/test", nil)
	request.Body = credentialUnreadableBody{}
	response := httptest.NewRecorder()
	require.NotPanics(t, func() { router.ServeHTTP(response, request) })
	require.Equal(t, http.StatusForbidden, response.Code)
}
