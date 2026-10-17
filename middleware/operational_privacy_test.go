package middleware

import (
	"bytes"
	"encoding/json"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOperationalRequestRecordsWithholdUntrustedTransportAndCustomerIdentity(t *testing.T) {
	var output bytes.Buffer
	logger := logrus.StandardLogger()
	beforeOutput, beforeFormatter := logger.Out, logger.Formatter
	logger.SetOutput(&output)
	logger.SetFormatter(&logrus.JSONFormatter{})
	t.Cleanup(func() { logger.SetOutput(beforeOutput); logger.SetFormatter(beforeFormatter) })
	r := gin.New()
	r.Use(RequestIDMiddleware(), LogsMiddleware(), MetricsMiddleware())
	r.GET("/v1/private/:id", func(c *gin.Context) {
		c.Set("userID", "PRIVATE_CUSTOMER_ID")
		c.JSON(503, gin.H{"detail": "PRIVATE_PROVIDER_BODY"})
	})
	request := httptest.NewRequest("GET", "/v1/private/PRIVATE_SECRET_PATH?token=PRIVATE_QUERY", nil)
	request.Header.Set("Origin", "PRIVATE_ORIGIN")
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Connection", "PRIVATE_CONNECTION")
	request.Header.Set("X-Request-Id", "PRIVATE_REQUEST_ID")
	response := httptest.NewRecorder()
	r.ServeHTTP(response, request)
	var record map[string]any
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(output.Bytes()), &record))
	require.Equal(t, "/v1/private/:id", record["route"])
	require.EqualValues(t, 503, record["status"])
	require.Equal(t, "server_error", record["outcome"])
	require.Equal(t, "http_request", record["event"])
	require.NotContains(t, output.String(), "PRIVATE_")
	id, err := uuid.Parse(record["request_id"].(string))
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, id)
	require.Len(t, record, 10)
}
func TestOperationalMetricsNormalizeUnknownMethodsAndUnwindPanic(t *testing.T) {
	httpRequestsTotal.Reset()
	httpRequestDuration.Reset()
	r := gin.New()
	r.Use(gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) { c.AbortWithStatus(500) }), MetricsMiddleware())
	r.GET("/panic", func(*gin.Context) { panic("PRIVATE_PANIC_VALUE") })
	before := operationalMetricValue(t, httpRequestsInFlight)
	response := httptest.NewRecorder()
	r.ServeHTTP(response, httptest.NewRequest("GET", "/panic", nil))
	require.Equal(t, 500, response.Code)
	require.Equal(t, before, operationalMetricValue(t, httpRequestsInFlight))
	require.EqualValues(t, 1, operationalMetricValue(t, httpRequestsTotal.WithLabelValues("GET", "/panic", "500")))
	for i := 0; i < 50; i++ {
		method := "PRIVATE_METHOD_" + strings.Repeat("X", i)
		response := httptest.NewRecorder()
		r.ServeHTTP(response, httptest.NewRequest(method, "/PRIVATE_PATH", nil))
	}
	require.EqualValues(t, 50, operationalMetricValue(t, httpRequestsTotal.WithLabelValues("OTHER", "unknown", "404")))
	require.Equal(t, before, operationalMetricValue(t, httpRequestsInFlight))
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace, http.MethodPatch} {
		require.Equal(t, method, operationalMethod(method))
	}
	require.Equal(t, "OTHER", operationalMethod("get"))
	require.Equal(t, 500, operationalStatus(600, false))
}
func TestOperationalPanicLogRecordsFixed500ThenRethrows(t *testing.T) {
	var output bytes.Buffer
	logger := logrus.StandardLogger()
	before := logger.Out
	logger.SetOutput(&output)
	t.Cleanup(func() { logger.SetOutput(before) })
	r := gin.New()
	r.Use(gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) { c.AbortWithStatus(500) }), LogsMiddleware())
	r.GET("/panic/:id", func(*gin.Context) { panic("PRIVATE_PANIC") })
	response := httptest.NewRecorder()
	r.ServeHTTP(response, httptest.NewRequest("GET", "/panic/PRIVATE_URL", nil))
	require.Equal(t, 500, response.Code)
	require.Contains(t, output.String(), "server_error")
	require.NotContains(t, output.String(), "PRIVATE_")
}

func operationalMetricValue(t *testing.T, metric prometheus.Metric) float64 {
	t.Helper()
	var out dto.Metric
	require.NoError(t, metric.Write(&out))
	if out.Counter != nil {
		return out.Counter.GetValue()
	}
	return out.Gauge.GetValue()
}

func TestOperationalRecoverySuppressesRawGinPanicDiagnostics(t *testing.T) {
	var output bytes.Buffer
	logger := logrus.StandardLogger()
	oldOutput, oldFormat := logger.Out, logger.Formatter
	logger.SetOutput(&output)
	logger.SetFormatter(&logrus.JSONFormatter{})
	t.Cleanup(func() { logger.SetOutput(oldOutput); logger.SetFormatter(oldFormat) })
	r := gin.New()
	r.Use(OperationalRecovery(), RequestIDMiddleware(), MetricsMiddleware(), LogsMiddleware())
	r.GET("/private/:id", func(*gin.Context) { panic("PRIVATE_PANIC_BODY") })
	request := httptest.NewRequest("GET", "/private/PRIVATE_PATH?secret=PRIVATE_QUERY", nil)
	request.Header.Set("Cookie", "PRIVATE_COOKIE")
	request.Header.Set("Authorization", "Bearer PRIVATE_BEARER")
	response := httptest.NewRecorder()
	r.ServeHTTP(response, request)
	require.Equal(t, 500, response.Code)
	require.NotContains(t, output.String(), "PRIVATE_")
	require.Contains(t, output.String(), "http_panic")
	require.Contains(t, output.String(), "/private/:id")
}
