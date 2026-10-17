package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func readinessRequest(handler gin.HandlerFunc, ctx context.Context) *httptest.ResponseRecorder {
	r := gin.New()
	r.GET("/v1/ready", handler)
	response := httptest.NewRecorder()
	r.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/ready", nil).WithContext(ctx))
	return response
}

func TestReadinessRefusesMissingOrFailedStartupDependency(t *testing.T) {
	called := false
	ping := func(context.Context) error { called = true; return nil }
	for _, handler := range []gin.HandlerFunc{
		NewReadinessHandler(nil),
		newReadinessHandler(ping, func() bool { return false }),
		newReadinessHandler(ping, nil),
	} {
		response := readinessRequest(handler, context.Background())
		if response.Code != 503 || response.Body.String() != `{"status":"unavailable"}` || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("unavailable startup dependency disclosed a success or unexpected body")
		}
	}
	if called {
		t.Fatal("database ping started before startup gates were ready")
	}
}

func TestReadinessBoundsDependencyCheckAndRedactsFailure(t *testing.T) {
	for _, ping := range []func(context.Context) error{
		func(context.Context) error { return errors.New("PRIVATE_READY_URI_PASSWORD") },
		func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	} {
		started := time.Now()
		response := readinessRequest(newReadinessHandler(ping), context.Background())
		if response.Code != 503 || strings.Contains(response.Body.String(), "PRIVATE_READY") || time.Since(started) > 2*time.Second {
			t.Fatal("dependency readiness failure was unbounded or disclosed private details")
		}
	}
}

func TestReadinessHonorsCancellationAndRechecksStartupGate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if readinessRequest(newReadinessHandler(func(context.Context) error { return nil }), ctx).Code != 503 {
		t.Fatal("canceled probe reported ready")
	}
	current := true
	probe := newReadinessHandler(func(context.Context) error { current = false; return nil }, func() bool { return current })
	if readinessRequest(probe, context.Background()).Code != 503 {
		t.Fatal("changed startup gate reported ready")
	}
	response := readinessRequest(newReadinessHandler(func(context.Context) error { return nil }, func() bool { return true }), context.Background())
	if response.Code != 200 || response.Body.String() != `{"status":"ready"}` || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("ready dependency response did not match its closed public contract")
	}
}
