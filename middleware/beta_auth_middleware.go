package middleware

import (
	"net/http"
	"strings"

	"context"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
)

type BetaTokenAuthenticator interface {
	Authenticate(context.Context, string) (models.APIToken, error)
	MarkUsed(context.Context, models.APIToken) error
}

func BetaAuthMiddleware(authenticators ...BetaTokenAuthenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := bearerCredential(c.GetHeader("Authorization"))
		if !ok {
			api.AbortProblem(c, http.StatusUnauthorized, "authentication_required", "Authentication required", "Provide a bearer token in the Authorization header.")
			return
		}

		if strings.HasPrefix(token, "ko_") {
			if len(authenticators) != 1 {
				api.AbortProblem(c, 401, "invalid_token", "Invalid token", "The bearer token is invalid or expired.")
				return
			}
			identity, err := authenticators[0].Authenticate(c.Request.Context(), token)
			if err != nil {
				api.AbortProblem(c, 401, "invalid_token", "Invalid token", "The bearer token is invalid or expired.")
				return
			}
			c.Set("userID", identity.UserID.Hex())
			c.Set("apiTokenId", identity.ID.Hex())
			c.Set("apiTokenWorkspaceId", identity.WorkspaceID.Hex())
			c.Set("apiTokenScopes", identity.Scopes)
			c.Set("apiTokenIdentity", identity)
			c.Set("apiTokenAuthenticator", authenticators[0])
			c.Next()
			return
		}
		claims, err := services.ValidateJWTToken(token)
		if err != nil {
			api.AbortProblem(c, http.StatusUnauthorized, "invalid_token", "Invalid token", "The bearer token is invalid or expired.")
			return
		}

		c.Set("userID", claims.UserID)
		c.Set("email", claims.Email)
		c.Set("userRole", string(claims.Role))
		c.Next()
	}
}

func bearerCredential(header string) (string, bool) {
	scheme, credential, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	credential = strings.TrimLeft(credential, " ")
	if credential == "" || strings.ContainsAny(credential, " \t\r\n") {
		return "", false
	}
	return credential, true
}
