package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type unreadableLegacyCredentialBody struct{}

func (unreadableLegacyCredentialBody) Read([]byte) (int, error) {
	panic("retired credential handler must not read the request body")
}
func (unreadableLegacyCredentialBody) Close() error { return nil }

func TestCredentialHandlersRetireBeforeIdentityBodyDatabaseOrDelivery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// Both constructors must work before a database or provider is configured.
	require.NotPanics(t, func() {
		require.Nil(t, NewRegistryHandler().Service)
		require.Nil(t, NewNotificationHandler().Service)
	})
	var registry *RegistryHandler
	var notification *NotificationHandler
	cases := []struct {
		name    string
		handler gin.HandlerFunc
	}{
		{"registry-list", registry.ListRegistries}, {"registry-legacy", registry.LegacyRegistries},
		{"registry-get", registry.GetRegistry}, {"registry-create", registry.CreateRegistry},
		{"registry-update", registry.UpdateRegistry}, {"registry-delete", registry.DeleteRegistry},
		{"registry-test", registry.TestConnection}, {"registry-migrate", registry.MigrateRegistry},
		{"registry-default", registry.SetDefault}, {"registry-image-lookup", registry.GetRegistryForImage},
		{"channel-list", notification.ListChannels}, {"channel-legacy", notification.LegacyChannels},
		{"channel-get", notification.GetChannel}, {"channel-create", notification.CreateChannel},
		{"channel-update", notification.UpdateChannel}, {"channel-delete", notification.DeleteChannel},
		{"channel-test", notification.TestChannel}, {"channel-migrate", notification.MigrateChannel},
	}
	for _, mode := range []string{"community", "hosted", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("KUBEORCH_DEPLOYMENT_MODE", mode)
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					for _, scoped := range []bool{false, true} {
						for _, identity := range []string{"absent", "malformed", "token"} {
							router := gin.New()
							router.Use(func(c *gin.Context) {
								if identity == "malformed" {
									c.Set("userID", []string{"invalid"})
								} else if identity == "token" {
									c.Set("apiTokenIdentity", struct{}{})
								}
							})
							route, path := "/retired/:id", "/retired/not-an-object-id"
							if scoped {
								route, path = "/workspaces/:workspaceId/retired/:id", "/workspaces/invalid/retired/not-an-object-id"
							}
							continued := false
							router.Any(route, tc.handler, func(c *gin.Context) { continued = true })
							request := httptest.NewRequest(http.MethodPost, path+"?image=private-marker&limit=-1", nil)
							request.Header.Set("If-Match", "invalid")
							request.Header.Set("Idempotency-Key", "private-marker")
							request.Body = unreadableLegacyCredentialBody{}
							response := httptest.NewRecorder()
							require.NotPanics(t, func() { router.ServeHTTP(response, request) })
							require.Equal(t, http.StatusGone, response.Code)
							require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
							require.Contains(t, response.Header().Get("Content-Type"), "application/problem+json")
							require.Contains(t, response.Body.String(), "legacy_credential_surface_retired")
							require.NotContains(t, response.Body.String(), "private-marker")
							require.False(t, continued)
						}
					}
				})
			}
		})
	}
}
