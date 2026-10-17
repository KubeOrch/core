package middleware

import (
	"github.com/KubeOrch/core/pkg/api"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"time"
)

// LogsMiddleware emits a closed operational request record. Customer URLs,
// headers, identities, bodies and downstream error text are never copied.
func LogsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		requestID := api.RequestID(c)
		id, err := uuid.Parse(requestID)
		if err != nil || id == uuid.Nil || id.String() != requestID {
			requestID = uuid.NewString()
		}
		defer func() {
			failure := recover()
			status := operationalStatus(c.Writer.Status(), failure != nil)
			fields := logrus.Fields{"event": "http_request", "route": operationalRoute(c), "method": operationalMethod(c.Request.Method), "status": status, "request_id": requestID, "duration_bucket": operationalDuration(time.Since(start)), "outcome": operationalOutcome(status)}
			if status >= 500 {
				logrus.WithFields(fields).Error("Request processed")
			} else {
				logrus.WithFields(fields).Info("Request processed")
			}
			if failure != nil {
				panic(failure)
			}
		}()
		c.Next()
	}
}
