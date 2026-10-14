package handlers

import (
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestImportJSONRequestsAreClosedBeforeAnyPersistence(t *testing.T) {
	valid := `{"environmentId":"012345678901234567890123","namespace":"test","fileName":"compose.yml","fileContent":"services: {}"}`
	require.True(t, closedImportBody([]byte(valid), importInputFields, importInputFields))
	for _, raw := range []string{`null`, `[]`, valid + ` {}`, `{"environmentId":"one","environmentId":"two","namespace":"test","fileName":"compose.yml","fileContent":"private"}`, `{"environmentId":"one","namespace":"test","fileName":"compose.yml","fileContent":"private","analysis":{}}`, `{"environmentId":12,"namespace":"test","fileName":"compose.yml","fileContent":"private"}`, `{"environmentId":"one","namespace":"test","fileName":"compose.yml","FileContent":"private"}`} {
		require.False(t, closedImportBody([]byte(raw), importInputFields, importInputFields), raw)
	}
	require.True(t, closedImportBody([]byte(`{}`), nil, nil))
	require.False(t, closedImportBody([]byte(`{"force":"true"}`), nil, nil))
}

func TestImportRevisionUsesExactNonnegativeDecimal(t *testing.T) {
	for _, scenario := range []struct {
		raw   string
		valid bool
	}{{"", false}, {"-1", false}, {"01", false}, {"1,2", false}, {"9007199254740991", false}, {"0", true}, {"42", true}, {`"42"`, true}} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest("POST", "/", nil)
		c.Request.Header.Set("If-Match", scenario.raw)
		_, ok := importExpected(c)
		require.Equal(t, scenario.valid, ok)
		if !ok {
			require.Equal(t, 428, recorder.Code)
		}
	}
}
func TestImportAuditUsesCanonicalImportIDAndExcludesRequest(t *testing.T) {
	recorder := &auditRecorderStub{}
	actor, id := primitive.NewObjectID(), primitive.NewObjectID()
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", actor.Hex()) })
	router.POST("/imports", AuditedMutation(recorder, "import.created", func(c *gin.Context) {
		c.JSON(202, gin.H{"workspaceId": primitive.NewObjectID().Hex(), "import": gin.H{"id": id.Hex()}})
	}))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("POST", "/imports", strings.NewReader("PRIVATE_MARKER")))
	require.Equal(t, 202, response.Code)
	require.Len(t, recorder.events, 2)
	require.Equal(t, id, recorder.events[1].ResourceID)
	require.Equal(t, "import.created", recorder.events[1].Action)
	require.Equal(t, "succeeded", recorder.events[1].Outcome)
}
func TestImportBodyRejectsSizeAndRawParserDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/body", func(c *gin.Context) {
		var destination map[string]string
		if importBody(c, &destination, importInputFields, importInputFields) {
			t.Fatal("invalid body accepted")
		}
	})
	for _, scenario := range []struct {
		raw    string
		status int
	}{{`{"fileContent":"PRIVATE_MARKER"}`, 400}, {strings.Repeat("PRIVATE_MARKER", 50000), 413}, {string([]byte{0xff}), 400}} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest("POST", "/body", strings.NewReader(scenario.raw))
		router.ServeHTTP(recorder, request)
		require.Equal(t, scenario.status, recorder.Code)
		require.NotContains(t, recorder.Body.String(), "PRIVATE_MARKER")
	}
}
func TestAllLegacyImportHandlersRetiredWithoutParsingOrStreams(t *testing.T) {
	handler := NewImportHandler()
	for _, call := range []gin.HandlerFunc{handler.AnalyzeImportHandler, handler.ApplyImportHandler, handler.UploadComposeHandler, handler.CreateWorkflowFromImportHandler, handler.GetImportSessionHandler, handler.StreamImportLogsHandler} {
		router := gin.New()
		router.POST("/legacy", call)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest("POST", "/legacy", strings.NewReader("PRIVATE_MARKER-invalid-body"))
		router.ServeHTTP(recorder, request)
		require.Equal(t, 410, recorder.Code)
		require.NotContains(t, recorder.Body.String(), "PRIVATE_MARKER")
		require.NotEqual(t, "text/event-stream", recorder.Header().Get("Content-Type"))
		require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
	}
}
