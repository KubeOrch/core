package middleware

import (
	"net/http"
	"strings"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/sirupsen/logrus"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func AuthMiddleware() gin.HandlerFunc {
	return AuthMiddlewareWithTerminalTickets(services.GetTerminalTicketService())
}

// Injecting the ticket service permits route-level validation without global
// credential-store mutation. Production always uses the Mongo-backed service.
func AuthMiddlewareWithTerminalTickets(tickets *services.TerminalTicketService) gin.HandlerFunc {
	return func(c *gin.Context) {
		var tokenString string
		query := c.Request.URL.Query()
		if _, present := query["token"]; present {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Bearer tokens must be supplied in the Authorization header"})
			return
		}
		if values, present := query["ticket"]; present {
			if c.FullPath() != "/v1/api/resources/:id/exec/terminal" || c.Request.Method != http.MethodGet || !websocket.IsWebSocketUpgrade(c.Request) || len(values) != 1 || values[0] == "" || c.GetHeader("Authorization") != "" {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid terminal session"})
				return
			}
			ticket := values[0]
			// WebSocket browsers cannot set Authorization headers. Consume an opaque
			// ticket bound to this resource before allowing the upgrade.
			resourceID, err := primitive.ObjectIDFromHex(c.Param("id"))
			if err != nil {
				c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid terminal session"})
				c.Abort()
				return
			}
			claimsUser, err := tickets.ConsumeForResourceContext(c.Request.Context(), ticket, resourceID, services.TerminalTicketAudience, "exec")
			if err != nil {
				c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid or expired terminal session"})
				c.Abort()
				return
			}
			c.Set("userID", claimsUser.Hex())
			c.Set("userRole", "")
			c.Next()
			return
		}
		if c.FullPath() == "/v1/api/resources/:id/exec/terminal" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "A terminal session ticket is required"})
			return
		}

		// Log WebSocket-related requests
		if strings.Contains(c.Request.URL.Path, "terminal") || c.GetHeader("Upgrade") == "websocket" {
			logrus.WithFields(logrus.Fields{
				"path":       c.Request.URL.Path,
				"method":     c.Request.Method,
				"upgrade":    c.GetHeader("Upgrade"),
				"connection": c.GetHeader("Connection"),
			}).Info("WebSocket/Terminal request in AuthMiddleware")
		}

		// Check Authorization header first
		authHeader := c.GetHeader("Authorization")
		if authHeader != "" && strings.HasPrefix(authHeader, "Bearer ") {
			tokenString = strings.TrimPrefix(authHeader, "Bearer ")
		}

		if tokenString == "" {
			if strings.Contains(c.Request.URL.Path, "terminal") || c.GetHeader("Upgrade") == "websocket" {
				logrus.Warn("WebSocket/Terminal request rejected: no token provided")
			}
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": "Authorization token is required in the Authorization header",
			})
			c.Abort()
			return
		}

		claims, err := services.ValidateJWTToken(tokenString)
		if err != nil {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": "Invalid or expired token",
			})
			c.Abort()
			return
		}

		// Set user information in context
		c.Set("userID", claims.UserID)
		c.Set("email", claims.Email)
		c.Set("userRole", string(claims.Role))

		c.Next()
	}
}

func AdminMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		role, exists := c.Get("userRole")
		if !exists {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": "Unauthorized",
			})
			c.Abort()
			return
		}

		userRole := models.UserRole(role.(string))
		if userRole != models.RoleAdmin {
			email, _ := c.Get("email") // Changed from userEmail to email
			logrus.Warnf("Non-admin user attempted to access admin endpoint: %s", email)
			c.JSON(http.StatusForbidden, gin.H{
				"error": "Admin access required",
			})
			c.Abort()
			return
		}

		c.Next()
	}
}

func RequireRole(allowedRoles ...models.UserRole) gin.HandlerFunc {
	return func(c *gin.Context) {
		role, exists := c.Get("userRole")
		if !exists {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": "Unauthorized",
			})
			c.Abort()
			return
		}

		userRole := models.UserRole(role.(string))

		// Check if user role is in allowed roles
		allowed := false
		for _, allowedRole := range allowedRoles {
			if userRole == allowedRole {
				allowed = true
				break
			}
		}

		if !allowed {
			c.JSON(http.StatusForbidden, gin.H{
				"error": "Insufficient permissions",
			})
			c.Abort()
			return
		}

		c.Next()
	}
}

// RefreshTokenMiddleware allows expired tokens but validates they're otherwise valid
func RefreshTokenMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": "Authorization header is required",
			})
			c.Abort()
			return
		}

		if !strings.HasPrefix(authHeader, "Bearer ") {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": "Authorization header must start with 'Bearer '",
			})
			c.Abort()
			return
		}

		tokenString := strings.TrimPrefix(authHeader, "Bearer ")

		// Validate token even if expired (for refresh)
		claims, err := services.ValidateJWTTokenForRefresh(tokenString)
		if err != nil {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": "Invalid token",
			})
			c.Abort()
			return
		}

		// Set user information in context
		c.Set("userID", claims.UserID)
		c.Set("email", claims.Email)
		c.Set("userRole", string(claims.Role))

		c.Next()
	}
}
