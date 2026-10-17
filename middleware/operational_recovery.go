package middleware

import (
	"github.com/KubeOrch/core/pkg/api"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"io"
	"net/http"
)

// OperationalRecovery keeps Gin's recovery semantics without serializing the
// incoming request, panic value, stack or transport error to operating logs.
func OperationalRecovery() gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) {
		requestID := api.RequestID(c)
		id, err := uuid.Parse(requestID)
		if err != nil || id == uuid.Nil || id.String() != requestID {
			requestID = uuid.NewString()
		}
		logrus.WithFields(logrus.Fields{"event": "http_panic", "route": operationalRoute(c), "method": operationalMethod(c.Request.Method), "status": http.StatusInternalServerError, "request_id": requestID}).Error("Request panic recovered")
		c.AbortWithStatus(http.StatusInternalServerError)
	})
}
