package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceCredentialRequestRejectsDuplicateAliasesNullAndUnknownFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registry := `{"name":"Registry","registryType":"dockerhub","credentials":{"username":"user","password":"secret"}}`
	channel := `{"name":"Channel","type":"webhook","config":{"url":"http://127.0.0.1/path"}}`
	for _, fixture := range []struct {
		kind, valid string
		invalid     []string
	}{
		{services.CredentialRegistry, registry, []string{
			strings.Replace(registry, `"name":"Registry"`, `"name":"Registry","name":"duplicate"`, 1),
			strings.Replace(registry, `"name"`, `"Name"`, 1),
			strings.Replace(registry, `"username":"user"`, `"username":"user","Username":"alias"`, 1),
			strings.Replace(registry, `"password":"secret"`, `"password":null`, 1),
			strings.Replace(registry, `"registryType":"dockerhub"`, `"registryType":"dockerhub","unknown":true`, 1),
			registry + `{}`, `null`, `[]`, string([]byte{'{', '"', 'x', '"', ':', '"', 255, '"', '}'}),
		}},
		{services.CredentialNotification, channel, []string{
			strings.Replace(channel, `"name":"Channel"`, `"name":"Channel","Name":"alias"`, 1),
			strings.Replace(channel, `"config"`, `"Config"`, 1),
			strings.Replace(channel, `"url":"http://127.0.0.1/path"`, `"url":"x","url":"y"`, 1),
			strings.Replace(channel, `"config":{"url":"http://127.0.0.1/path"}`, `"config":null`, 1),
			strings.Replace(channel, `"type":"webhook"`, `"type":"webhook","enabled":null`, 1),
			channel + `{}`, `null`, `[]`,
		}},
	} {
		t.Run(fixture.kind, func(t *testing.T) {
			h := &WorkspaceCredentialHandler{Service: &services.WorkspaceCredentialService{Kind: fixture.kind}}
			for index, body := range append([]string{fixture.valid}, fixture.invalid...) {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
				_, ok := h.payload(c)
				if index == 0 {
					require.True(t, ok)
				} else {
					require.False(t, ok, "fixture %d", index)
					require.Equal(t, 400, w.Code)
				}
			}
		})
	}
}

func TestWorkspaceCredentialBodylessMutationsRejectInputAndRevisionAliases(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, body := range []string{`{}`, `{"unknown":true}`, strings.Repeat("x", 2048)} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("DELETE", "/", strings.NewReader(body))
		require.False(t, credentialEmptyBody(c))
		require.Equal(t, 400, w.Code)
	}
	for _, header := range []string{"", "-1", "01", "+1", "1.0", " 1", "1 ", `"1`, `1"`, "9007199254740991"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/", nil)
		c.Request.Header.Set("If-Match", header)
		_, ok := credentialRevision(c)
		require.False(t, ok, header)
		require.Equal(t, 428, w.Code)
	}
}
