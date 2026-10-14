package handlers

import (
	"github.com/KubeOrch/core/models"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkspaceAlertClosedBodyRejectsCallerAttributionAndDuplicateFields(t *testing.T) {
	good := `{"environmentId":"000000000000000000000001","registrationId":"000000000000000000000002","namespace":"apps","condition":"pod_failed","name":"Failure","severity":"warning","enabled":true,"channels":[]}`
	require.True(t, closedAlertBody([]byte(good), alertCreateFields))
	for _, body := range []string{strings.Replace(good, `"enabled":true`, `"enabled":null`, 1), strings.Replace(good, `"enabled":true`, `"enabled":true,"enabled":false`, 1), strings.Replace(good, `"channels":[]`, `"channels":[{"id":"000000000000000000000001","revision":1,"revision":2}]`, 1), strings.Replace(good, `"channels":[]`, `"channels":null`, 1), strings.Replace(good, `"channels":[]`, `"channels":[{"id":"000000000000000000000001","revision":1e1}]`, 1), strings.Replace(good, `"channels":[]`, `"channels":[{"id":"000000000000000000000001","revision":1,"workspaceId":"000000000000000000000009"}]`, 1), strings.Replace(good, `"name":"Failure"`, `"name":"Failure","userId":"000000000000000000000009"`, 1), good + ` {}`} {
		require.False(t, closedAlertBody([]byte(body), alertCreateFields), body)
	}
	require.False(t, closedAlertBody([]byte(good), alertUpdateFields), "immutable source cannot be replaced by update")
}

func TestWorkspaceAlertSourceBusyProducesRetryableConflict(t *testing.T) {
	for _, handler := range []func(*gin.Context, error){resumeProblem, inventoryError} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest("POST", "/fixture", nil)
		handler(c, models.ErrAgentSourceBusy)
		require.Equal(t, 409, recorder.Code)
		require.Equal(t, "1", recorder.Header().Get("Retry-After"))
		require.Contains(t, recorder.Body.String(), "agent_source_busy")
	}
}
func TestLegacyAlertRetiredEveryConsumerAndNoSyntheticSuccess(t *testing.T) {
	h := NewAlertHandler()
	for _, handler := range []gin.HandlerFunc{h.GetOverview, h.ListRules, h.CreateRule, h.GetRule, h.UpdateRule, h.DeleteRule, h.ToggleRule, h.ListTemplates, h.EnableTemplate, h.ListEvents, h.AcknowledgeEvent, h.ResolveEvent, h.FireTestAlert, h.StreamAlerts} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest("GET", "/v1/alerts", nil)
		handler(c)
		require.Equal(t, 410, recorder.Code)
		require.Contains(t, recorder.Body.String(), "legacy_alert_retired")
		require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
	}
}
