package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/pkg/agenttransport"
	"github.com/KubeOrch/core/pkg/template"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/routes"
	"github.com/KubeOrch/core/services"
	"github.com/KubeOrch/core/utils/config"
	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
	"github.com/spf13/viper"
)

func main() {
	// Load configuration using Viper
	if err := config.Load(); err != nil {
		logrus.Fatalf("Failed to load configuration: %v", err)
	}
	logrus.SetFormatter(&logrus.JSONFormatter{})

	// Configure log level from config
	logLevel := config.GetLogLevel()
	level, err := logrus.ParseLevel(logLevel)
	if err != nil {
		logrus.Warnf("Invalid log level '%s', defaulting to 'info': %v", logLevel, err)
		level = logrus.InfoLevel
	}
	logrus.SetLevel(level)
	logrus.Infof("Log level set to: %s", level)

	// Validate that at least one authentication method is enabled
	builtinEnabled := config.GetAuthBuiltinEnabled()
	oauthProviders := config.GetEnabledOAuthProviders()
	if !builtinEnabled && len(oauthProviders) == 0 {
		logrus.Fatal("At least one authentication method must be enabled. " +
			"Set AUTH.BUILTIN.ENABLED=true or configure at least one OAuth provider.")
	}
	for _, p := range oauthProviders {
		if p.ClientID == "" || p.ClientSecret == "" {
			logrus.Fatalf("OAuth provider %q is enabled but missing CLIENT_ID or CLIENT_SECRET", p.Name)
		}
		if p.Type == "oidc" && p.IssuerURL == "" {
			logrus.Fatalf("OIDC provider %q is enabled but missing ISSUER_URL", p.Name)
		}
		if p.Type == "oauth2" && (p.AuthorizationURL == "" || p.TokenURL == "" || p.UserinfoURL == "") {
			logrus.Fatalf("OAuth2 provider %q requires AUTHORIZATION_URL, TOKEN_URL, and USERINFO_URL", p.Name)
		}
	}
	if len(oauthProviders) > 0 {
		logrus.Infof("OAuth providers configured: %d enabled", len(oauthProviders))
	}

	// Connect to MongoDB
	if err := database.Connect(); err != nil {
		logrus.Fatalf("Failed to connect to MongoDB: %v", err)
	}
	ticketIndexCtx, ticketIndexCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := repositories.NewTerminalTicketRepository(database.Database).EnsureIndexes(ticketIndexCtx); err != nil {
		ticketIndexCancel()
		logrus.Fatalf("Failed to create terminal ticket indexes: %v", err)
	}
	ticketIndexCancel()
	costTasks := repositories.NewAgentCostTaskRepository(database.Database)
	indexCtx, indexCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := costTasks.EnsureIndexes(indexCtx); err != nil {
		indexCancel()
		logrus.Fatalf("Failed to create agent cost indexes: %v", err)
	}
	indexCancel()

	// Create resource indexes after database connection
	resourceRepo := repositories.NewResourceRepository()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := resourceRepo.CreateIndexes(ctx); err != nil {
		logrus.Warnf("Failed to create resource indexes: %v", err)
	}

	// Initialize template registry
	templatesDir := viper.GetString("TEMPLATES_DIR")
	if templatesDir == "" {
		templatesDir = "./templates"
	}
	if err := template.InitializeGlobalRegistry(templatesDir); err != nil {
		logrus.Warnf("Failed to initialize template registry: %v", err)
	} else {
		logrus.Infof("Template registry initialized with directory: %s", templatesDir)
	}

	port := config.GetPort()
	ginMode := config.GetGinMode()
	gin.SetMode(ginMode)

	router := routes.SetupRouter()

	// Start cluster health monitor with 60 second interval
	healthMonitor := services.NewClusterHealthMonitor(60 * time.Second)

	mode, _ := config.GetDeploymentMode() // Validated by Load and SetupRouter.
	if mode == config.DeploymentCommunity {
		healthMonitor.Start()
	}

	// Resource sync monitor disabled - real-time watchers now handle status updates
	// resourceSyncMonitor := services.NewResourceSyncMonitor(5 * time.Minute)
	// resourceSyncMonitor.Start()

	// Initialize unified SSE broadcaster for real-time updates (workflows, pod logs, etc.)
	broadcaster := services.GetSSEBroadcaster()
	defer broadcaster.Close()

	// Create HTTP server with extended timeouts for SSE streaming
	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      router,
		ReadTimeout:  15 * time.Second, // Time to read request
		WriteTimeout: 0,                // Disable write timeout for SSE streams (no timeout)
		IdleTimeout:  120 * time.Second,
	}

	// The optional agent listener terminates mTLS in Core. It exposes only
	// enrollment, heartbeat and observation routes; forwarded TLS headers do not
	// establish agent identity.
	var agentSrv *http.Server
	if addr := os.Getenv("AGENT_TLS_ADDR"); addr != "" {
		tlsConf, err := agenttransport.ServerTLSConfig(os.Getenv("AGENT_TLS_CERT_FILE"), os.Getenv("AGENT_TLS_KEY_FILE"), os.Getenv("AGENT_TLS_CLIENT_CA_FILE"))
		if err != nil {
			logrus.Fatalf("Invalid agent TLS configuration: %v", err)
		}
		agentStore := repositories.NewAgentRegistrationRepository()
		agentRouter := routes.NewAgentMTLSRouter(services.NewAgentRegistrationService(agentStore), services.NewAgentObservationService(agentStore, repositories.NewAgentObservationRepository(database.Database)), services.NewAgentCostService(agentStore, costTasks).WithConnections(repositories.NewIntegrationConnectionRepository()))
		agentSrv = &http.Server{Addr: addr, Handler: agentRouter, TLSConfig: tlsConf, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
		go func() {
			if err := agentSrv.ListenAndServeTLS("", ""); err != nil && err != http.ErrServerClosed {
				logrus.Fatalf("Agent TLS listener failed: %v", err)
			}
		}()
	}

	// Start server in a goroutine
	go func() {
		logrus.Infof("Starting KubeOrch server on port %s in %s mode...", port, ginMode)
		logrus.Info("MongoDB connection established")
		logrus.Infof("Deployment mode: %s", mode)
		logrus.Info("First user to register will automatically become admin")

		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logrus.Fatalf("listen: %s\n", err)
		}
	}()

	// Wait for interrupt signal to gracefully shutdown the server
	quit := make(chan os.Signal, 1)
	// kill (no param) default send syscall.SIGTERM
	// kill -2 is syscall.SIGINT
	// kill -9 is syscall.SIGKILL but can't be catch, so don't need add it
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	logrus.Info("Shutting down server...")
	importStop, importStopCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := services.ShutdownWorkspaceImportWorkers(importStop); err != nil {
		logrus.Warn("Import workers did not stop before shutdown deadline")
	}
	importStopCancel()

	alertStopCtx, alertStopCancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := services.ShutdownWorkspaceAlertWorkers(alertStopCtx); err != nil {
		logrus.Warn("Alert workers did not finish before shutdown deadline")
	}
	alertStopCancel()

	// Stop all resource watchers
	watcherManager := services.GetResourceWatcherManager()
	watcherManager.Shutdown()
	logrus.Info("Resource watchers stopped")

	// Stop SSE broadcaster
	sseBroadcaster := services.GetSSEBroadcaster()
	sseBroadcaster.Close()
	logrus.Info("SSE broadcaster stopped")

	// Stop health monitor
	healthMonitor.Stop()
	logrus.Info("Health monitor stopped")

	// Create a deadline to wait for server shutdown
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	// Gracefully shutdown the server with a timeout of 10 seconds
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logrus.Error("Server forced to shutdown:", err)
	}
	if agentSrv != nil {
		if err := agentSrv.Shutdown(shutdownCtx); err != nil {
			logrus.Error("Agent TLS server forced to shutdown:", err)
		}
	}

	// Close database connection
	if err := database.Close(); err != nil {
		logrus.Errorf("Failed to close database connection: %v", err)
	}
	logrus.Info("Database connection closed")

	logrus.Info("Server exited gracefully")
}
