package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type unreadableLegacyWorkflowBody struct{}

func (unreadableLegacyWorkflowBody) Read([]byte) (int, error) {
	panic("retired workflow handler must not read the request body")
}
func (unreadableLegacyWorkflowBody) Close() error { return nil }

func TestPersonalWorkflowHandlersRetireBeforeIdentityBodyDatabaseOrStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldW, oldV, oldR, oldD := database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl
	database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl = nil, nil, nil, nil
	t.Cleanup(func() {
		database.WorkflowColl, database.WorkflowVersionColl, database.WorkflowRunColl, database.DashboardStatsColl = oldW, oldV, oldR, oldD
	})
	cases := []struct {
		name    string
		handler gin.HandlerFunc
	}{
		{"create", CreateWorkflowHandler}, {"get", GetWorkflowHandler}, {"update", UpdateWorkflowHandler},
		{"save", SaveWorkflowHandler}, {"list", ListWorkflowsHandler}, {"delete", DeleteWorkflowHandler},
		{"clone", CloneWorkflowHandler}, {"status", UpdateWorkflowStatusHandler}, {"runs", GetWorkflowRunsHandler},
		{"recent", RecentWorkflowsHandler}, {"stream", StreamWorkflowStatusHandler},
		{"versions", ListVersionsHandler}, {"version", GetVersionHandler}, {"create-version", CreateVersionHandler},
		{"update-version", UpdateVersionHandler}, {"restore", RestoreVersionHandler}, {"compare", CompareVersionsHandler},
		{"dashboard", DashboardStatsHandler}, {"search", SearchHandler},
	}
	for _, mode := range []string{"community", "hosted"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("KUBEORCH_DEPLOYMENT_MODE", mode)
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					for _, malformedIdentity := range []bool{false, true} {
						r := gin.New()
						if malformedIdentity {
							r.Use(func(c *gin.Context) { c.Set("userID", []string{"not-an-id"}) })
						}
						r.Any("/retired/:id", tc.handler)
						request := httptest.NewRequest(http.MethodPost, "/retired/not-an-object-id?version=invalid&limit=-1&q=private-marker", nil)
						request.Body = unreadableLegacyWorkflowBody{}
						response := httptest.NewRecorder()
						require.NotPanics(t, func() { r.ServeHTTP(response, request) })
						require.Equal(t, http.StatusGone, response.Code)
						require.Contains(t, response.Body.String(), "legacy_workflow_surface_retired")
						require.NotContains(t, response.Body.String(), "private-marker")
						require.NotContains(t, response.Header().Get("Content-Type"), "text/event-stream")
					}
				})
			}
		})
	}
	require.Empty(t, services.GetSSEBroadcaster().GetAllStreamKeys())
	require.NotPanics(t, func() { startWatchersForWorkflow(nil, [12]byte{}) })
}

func TestPersonalVersionOwnershipMiddlewareRetiresBeforeLookupAndHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	called := false
	r.POST("/workflows/:id/versions", middleware.WorkflowOwnershipMiddleware(), func(c *gin.Context) { called = true; c.Status(http.StatusOK) })
	request := httptest.NewRequest(http.MethodPost, "/workflows/invalid/versions", nil)
	request.Body = unreadableLegacyWorkflowBody{}
	response := httptest.NewRecorder()
	require.NotPanics(t, func() { r.ServeHTTP(response, request) })
	require.Equal(t, http.StatusGone, response.Code)
	require.False(t, called)
	require.Contains(t, response.Body.String(), "legacy_workflow_surface_retired")
}
