package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

type retiredWorkflowBody struct{}

func (retiredWorkflowBody) Read([]byte) (int, error) { panic("retired workflow body read") }
func (retiredWorkflowBody) Close() error             { return nil }

func TestRetiredWorkspaceWorkflowRoutesBeforeLookupBodyAndAudit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldMode := viper.Get("DEPLOYMENT_MODE")
	defer viper.Set("DEPLOYMENT_MODE", oldMode)
	for _, mode := range []string{"community", "hosted"} {
		viper.Set("DEPLOYMENT_MODE", mode)
		r := gin.New()
		group := r.Group("/v1/api/workspaces")
		group.Use(func(c *gin.Context) { c.Set("userID", "malformed retired identity"); c.Next() })
		registerRetiredWorkspaceWorkflowRoutes(group)
		// Retirement registration is deliberately before canonical membership
		// and audit middleware, whose nil collaborators must remain unreachable.
		group.Group("/:workspaceId", func(c *gin.Context) { panic("workspace lookup after retirement") }).GET("/unrelated", func(c *gin.Context) { c.Status(204) })
		operations := r.Routes()
		require.Len(t, operations, 23)
		for _, route := range operations {
			if strings.HasSuffix(route.Path, "/unrelated") {
				continue
			}
			t.Run(mode+"/"+route.Method+route.Path, func(t *testing.T) {
				path := strings.NewReplacer(":workspaceId", "malformed-workspace", ":id", "malformed-workflow", ":nodeId", "malformed-node", ":fixType", "malformed-fix", ":version", "not-a-version").Replace(route.Path)
				request := httptest.NewRequest(route.Method, path+"?unexpected=ignored", nil)
				request.Body = retiredWorkflowBody{}
				response := httptest.NewRecorder()
				require.NotPanics(t, func() { r.ServeHTTP(response, request) })
				require.Equal(t, http.StatusGone, response.Code)
				var problem struct {
					Code, Title, Detail, Instance string
				}
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &problem))
				require.Equal(t, "legacy_workflow_surface_retired", problem.Code)
				require.Equal(t, "Use current workspace workflow definitions", problem.Title)
				require.Empty(t, problem.Detail)
				// Problem.instance identifies the caller's request path. It does
				// not indicate that a parent existed or was looked up.
				require.Equal(t, path, problem.Instance)
			})
		}
	}
}

func TestRetiredWorkspaceWorkflowRoutesRejectTokensWithoutTokenUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	group := r.Group("/v1/api/workspaces")
	group.Use(func(c *gin.Context) {
		c.Set("apiTokenId", "retired-token")
		c.Next()
	})
	registerRetiredWorkspaceWorkflowRoutes(group)
	request := httptest.NewRequest("GET", "/v1/api/workspaces/unknown/workflows/unknown", nil)
	request.Body = retiredWorkflowBody{}
	response := httptest.NewRecorder()
	require.NotPanics(t, func() { r.ServeHTTP(response, request) })
	require.Equal(t, http.StatusForbidden, response.Code)
}
