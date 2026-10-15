package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceDirectClusterBodyRejectsExecutableAndAmbiguousInputs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, body := range []string{
		`{"environmentId":"id","namespace":"apps","name":"x","origin":"https://127.0.0.1","credentials":{"caData":"pem","token":"x","exec":{"command":"private"}}}`,
		`{"environmentId":"id","namespace":"apps","name":"x","origin":"https://127.0.0.1","credentials":{"caData":"pem","token":"x","token":"other"}}`,
		`{"environmentId":"id","namespace":"apps","name":"x","origin":"https://127.0.0.1","credentials":{"caData":"pem","token":"x"},"namespace":"other"}`,
		`{"environmentId":"id","namespace":"apps","name":"x","origin":"https://127.0.0.1","credentials":null}`,
		`{"environmentId":"id","namespace":"apps","name":"x","origin":"https://127.0.0.1","credentials":{"caData":"pem","token":"x"},"sharedWith":["other"]}`,
		`{"environmentId":"id","namespace":"apps","name":"x","origin":"https://127.0.0.1","credentials":{"caData":"pem","token":"x"}} {}`,
		`{"environmentId":"id","namespace":"apps","name":false,"origin":"https://127.0.0.1","credentials":{"caData":"pem","token":"x"}}`,
	} {
		t.Run(body[:24], func(t *testing.T) {
			r := gin.New()
			r.POST("/", func(c *gin.Context) {
				var req models.CreateDirectClusterRequest
				require.False(t, directBody(c, &req, "environmentId", "namespace", "name", "origin", "credentials"))
			})
			response := httptest.NewRecorder()
			r.ServeHTTP(response, httptest.NewRequest("POST", "/", strings.NewReader(body)))
			require.Equal(t, 400, response.Code)
			require.NotContains(t, response.Body.String(), "private")
		})
	}
}

func TestLegacyDirectHandlersFailBeforeCollaboratorsAndTicketIssuance(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cluster := &ClusterHandler{}
	resource := &ResourcesHandler{}
	metrics := &MetricsHandler{}
	handlers := []gin.HandlerFunc{cluster.AddCluster, cluster.ListClusters, cluster.GetCluster, cluster.TestConnection, cluster.UpdateCredentials, cluster.ShareCluster, resource.GetResources, resource.GetResourceByID, resource.SyncResources, resource.StreamResourceStatus, resource.StreamPodLogs, resource.CreateTerminalTicket, resource.HandleTerminalSession, metrics.GetMetricsOverview, metrics.GetResourceMetrics, GetNodeDiagnosticsHandler, GetFixTemplateHandler, ApplyNodeFixHandler}
	for _, handler := range handlers {
		r := gin.New()
		r.Any("/", handler)
		response := httptest.NewRecorder()
		require.NotPanics(t, func() {
			r.ServeHTTP(response, httptest.NewRequest("POST", "/", strings.NewReader(`{"credentials":"private-marker"}`)))
		})
		require.Equal(t, 410, response.Code)
		require.Contains(t, response.Body.String(), "legacy_direct_surface_retired")
		require.NotContains(t, response.Body.String(), "private-marker")
	}
}

func TestLegacyDirectRunFailsBeforeWorkflowLookupSnapshotOrExecution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldWorkflow, oldVersion := database.WorkflowColl, database.WorkflowVersionColl
	database.WorkflowColl, database.WorkflowVersionColl = nil, nil
	t.Cleanup(func() { database.WorkflowColl, database.WorkflowVersionColl = oldWorkflow, oldVersion })
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("userID", "507f1f77bcf86cd799439011") })
	r.POST("/workflows/:id/run", RunWorkflowHandler)
	response := httptest.NewRecorder()
	require.NotPanics(t, func() {
		r.ServeHTTP(response, httptest.NewRequest("POST", "/workflows/507f1f77bcf86cd799439012/run", strings.NewReader(`{"trigger_data":{"secret":"must-not-save"}}`)))
	})
	require.Equal(t, 410, response.Code)
	require.Contains(t, response.Body.String(), "legacy_direct_surface_retired")
	require.NotContains(t, response.Body.String(), "must-not-save")
}
