package handlers

import (
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHostedScopedBuildActionsDenyBeforePayloadOrService(t *testing.T) {
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "hosted")
	gin.SetMode(gin.TestMode)
	h := &WorkspaceBuildHandler{}
	r := gin.New()
	r.POST("/start", h.Start)
	r.POST("/cancel", h.Cancel)
	r.POST("/publish", h.Publish)
	for _, path := range []string{"/start", "/cancel", "/publish"} {
		recorder := httptest.NewRecorder()
		r.ServeHTTP(recorder, httptest.NewRequest("POST", path, strings.NewReader("invalid secret-bearing source payload")))
		require.Equal(t, 403, recorder.Code)
		require.NotContains(t, recorder.Body.String(), "secret-bearing")
	}
}

func TestConfinedBuildRequestRejectsRawSecretsSpoofingAliasesDuplicatesAndNull(t *testing.T) {
	valid := `{"componentId":"app","sourceUrl":"https://source.example/repo.git","sourceCommit":"` + strings.Repeat("a", 40) + `","registryCredential":{"kind":"registry","id":"` + strings.Repeat("a", 24) + `","revision":1},"imageRepository":"team/app","expectedApplicationRevision":0}`
	_, err := buildRequest([]byte(valid))
	require.NoError(t, err)
	for _, bad := range []string{strings.Replace(valid, `"componentId":"app"`, `"componentId":"app","buildArgs":{"TOKEN":"secret"}`, 1), strings.Replace(valid, `"componentId":"app"`, `"componentId":"app","workspaceId":"spoofed"`, 1), strings.Replace(valid, `"componentId":"app"`, `"componentId":"app","componentId":"other"`, 1), strings.Replace(valid, `"componentId":"app"`, `"componentId":null`, 1), strings.Replace(valid, `"componentId":"app"`, `"ComponentId":"app"`, 1), strings.Replace(valid, `"componentId":"app"`, `"componentId":"app","ContextPath":"../outside"`, 1), strings.Replace(valid, `"kind":"registry"`, `"Kind":"registry"`, 1), strings.Replace(valid, `"revision":1`, `"revision":1,"revision":2`, 1), strings.Replace(valid, `"revision":1`, `"revision":null`, 1), valid + "{}"} {
		_, err := buildRequest([]byte(bad))
		require.Error(t, err, bad)
	}
}
