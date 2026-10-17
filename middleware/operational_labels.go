package middleware

import (
	"github.com/gin-gonic/gin"
	"net/http"
	"time"
)

func operationalMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace, http.MethodPatch:
		return method
	default:
		return "OTHER"
	}
}
func operationalRoute(c *gin.Context) string {
	if route := c.FullPath(); route != "" {
		return route
	}
	return "unknown"
}
func operationalStatus(status int, panicked bool) int {
	if panicked || status < 100 || status > 599 {
		return 500
	}
	return status
}
func operationalOutcome(status int) string {
	switch {
	case status >= 500:
		return "server_error"
	case status >= 400:
		return "client_error"
	case status >= 300:
		return "redirect"
	case status >= 200:
		return "success"
	default:
		return "informational"
	}
}
func operationalDuration(d time.Duration) string {
	switch {
	case d < 10*time.Millisecond:
		return "lt10ms"
	case d < 100*time.Millisecond:
		return "lt100ms"
	case d < time.Second:
		return "lt1s"
	case d < 5*time.Second:
		return "lt5s"
	default:
		return "gte5s"
	}
}
