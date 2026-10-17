package routes

import (
	"context"
	"crypto/sha256"
	"os"
	"strings"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/handlers"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/template"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/KubeOrch/core/utils/config"
	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/spf13/viper"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type apiTokenResourceResolver struct {
	applications *repositories.EnvironmentApplicationRepository
	artifacts    *repositories.ArtifactReleaseRepository
	plans        *repositories.PlanApprovalRepository
}

func (r apiTokenResourceResolver) ResolveApplicationEnvironment(ctx context.Context, w, id primitive.ObjectID) (primitive.ObjectID, bool, error) {
	a, err := r.applications.GetApplication(ctx, w, id)
	if err != nil || a == nil {
		return primitive.NilObjectID, false, err
	}
	return a.EnvironmentID, true, nil
}
func (r apiTokenResourceResolver) ResolveArtifactEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (primitive.ObjectID, bool, error) {
	return primitive.NilObjectID, false, nil
}
func (r apiTokenResourceResolver) ResolveReleaseEnvironment(ctx context.Context, w, appID, releaseID primitive.ObjectID) (primitive.ObjectID, bool, error) {
	rel, err := r.artifacts.GetRelease(ctx, w, appID, releaseID)
	if err != nil || rel == nil {
		return primitive.NilObjectID, false, err
	}
	a, err := r.applications.GetApplication(ctx, w, rel.ApplicationID)
	if err != nil || a == nil {
		return primitive.NilObjectID, false, err
	}
	return a.EnvironmentID, true, nil
}
func (r apiTokenResourceResolver) ResolvePlanEnvironment(ctx context.Context, w, id primitive.ObjectID) (primitive.ObjectID, bool, error) {
	p, err := r.plans.GetPlan(ctx, w, id)
	if err != nil || p == nil {
		return primitive.NilObjectID, false, err
	}
	return p.EnvironmentID, true, nil
}

var _ middleware.APITokenResourceResolver = apiTokenResourceResolver{}

type workspaceResourceScopeResolver struct {
	applications *repositories.EnvironmentApplicationRepository
	plans        *repositories.PlanApprovalRepository
}

func (r workspaceResourceScopeResolver) GetEnvironment(ctx context.Context, w, id primitive.ObjectID) (*models.Environment, error) {
	return r.applications.GetEnvironment(ctx, w, id)
}
func (r workspaceResourceScopeResolver) GetApplication(ctx context.Context, w, id primitive.ObjectID) (*models.Application, error) {
	return r.applications.GetApplication(ctx, w, id)
}

func SetupRouter() *gin.Engine {
	if err := repositories.InitializeWorkspaceAdmission(database.Database); err != nil {
		panic("invalid workspace metadata admission configuration")
	}
	workspaceBuildsAvailable := false
	mode, err := config.GetDeploymentMode()
	if err != nil {
		// Invalid mode must never accidentally construct a Community router.
		panic(err)
	}
	r := gin.New()
	r.Use(middleware.OperationalRecovery())
	r.Use(middleware.RequestIDMiddleware())
	r.Use(middleware.HostedSurfaceMiddleware(mode))

	origins := parseAllowedOrigins(viper.GetString("CORS_ALLOWED_ORIGINS"))
	r.Use(cors.New(cors.Config{
		AllowOrigins:     origins,
		AllowMethods:     []string{"GET", "POST", "PUT", "DELETE", "PATCH"},
		AllowHeaders:     []string{"Origin", "Content-Type", "Authorization", "Idempotency-Key", "If-Match", "X-Request-Id", "Upgrade", "Connection", "Sec-WebSocket-Key", "Sec-WebSocket-Version", "Sec-WebSocket-Extensions"},
		ExposeHeaders:    []string{"Content-Length", "X-Request-Id", "Idempotency-Replayed"},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	}))

	// Prometheus metrics endpoint (no auth required)
	r.GET("/metrics", gin.WrapH(promhttp.Handler()))

	// OpenAPI spec endpoint (no auth required)
	r.StaticFile("/v1/api-docs", "./docs/openapi.yaml")
	r.GET("/v1/api-docs/json", func(c *gin.Context) {
		c.Header("Content-Type", "application/x-yaml")
		c.File("./docs/openapi.yaml")
	})

	// Apply metrics middleware to all routes
	r.Use(middleware.MetricsMiddleware())

	// Rate limiting (applied to API routes)
	r.Use(middleware.RateLimiterMiddleware())
	registerSecurityAudit(r)

	v1 := r.Group("/v1")
	{
		v1.Use(middleware.LogsMiddleware())
		v1.GET("", handlers.HelloHandler)

		// Auth routes
		auth := v1.Group("/api/auth")
		{
			auth.POST("/register", handlers.RegisterHandler)
			auth.POST("/login", handlers.LoginHandler)
			auth.POST("/refresh", middleware.RefreshTokenMiddleware(), handlers.RefreshTokenHandler)

			// Public: discover available auth methods
			auth.GET("/methods", handlers.GetAuthMethodsHandler)

			// OAuth2/OIDC routes
			auth.GET("/oauth/:provider/authorize", handlers.OAuthAuthorizeHandler)
			auth.GET("/oauth/:provider/callback", handlers.OAuthCallbackHandler)
			auth.POST("/oauth/exchange", handlers.OAuthExchangeHandler)
		}

		// Protected routes
		protected := v1.Group("/api")
		protected.Use(middleware.AuthMiddleware())
		{
			protected.GET("/runtime-capabilities", middleware.RuntimeCapabilitiesHandler(mode, func() bool { return workspaceBuildsAvailable }))
			protected.GET("/profile", handlers.GetProfileHandler)
			protected.PUT("/profile", handlers.UpdateProfileHandler)
			protected.PUT("/profile/password", handlers.ChangePasswordHandler)

			// Search route
			protected.GET("/search", handlers.SearchHandler)

			// Settings routes
			settings := protected.Group("/settings")
			{
				settings.GET("/invite-code", handlers.GetInviteCodeHandler)
				settings.POST("/generate-invite-code", handlers.GenerateInviteCodeHandler)
				settings.GET("/regenerate-setting", handlers.GetRegenerateSettingHandler)
				settings.PUT("/regenerate-setting", handlers.UpdateRegenerateSettingHandler)
			}
		}

		workspaceRepository := repositories.NewWorkspaceRepository()
		usageHandler := &handlers.WorkspaceUsageHandler{Service: services.NewWorkspaceUsageService(database.Database)}
		workspaceService := services.NewWorkspaceService(workspaceRepository, repositories.NewMongoUserDirectory()).WithScopeEnvironments(repositories.NewEnvironmentApplicationRepository())
		workspaceHandler := handlers.NewWorkspaceHandler(workspaceService)
		tokenService := services.NewAPITokenService(repositories.NewAPITokenRepository(), repositories.NewEnvironmentApplicationRepository())
		tokenHandler := handlers.NewAPITokenHandler(tokenService)
		integrationKey := config.GetEncryptionKey()
		var integrationCipher services.CredentialCipher = services.UnconfiguredCredentialCipher{}
		if integrationKey != "" {
			integrationDigest := sha256.Sum256([]byte(integrationKey))
			if cipher, cipherErr := services.NewAESCredentialCipher(integrationDigest[:]); cipherErr == nil {
				integrationCipher = cipher
			}
		}
		integrationRepository := repositories.NewIntegrationConnectionRepository()
		agentCosts := services.NewAgentCostService(repositories.NewAgentRegistrationRepository(), repositories.NewAgentCostTaskRepository(database.Database)).WithAudit(services.NewAuditEventService(repositories.NewAuditEventRepository())).WithConnections(integrationRepository)
		openCostAdapter := services.NewOpenCostAdapter(services.OpenCostAdapterConfig{AllowedHosts: strings.Split(os.Getenv("OPENCOST_ALLOWED_HOSTS"), ","), MaxRetries: 2, AgentCosts: agentCosts})
		integrationService := services.NewIntegrationConnectionService(integrationRepository, integrationCipher, openCostAdapter).WithAgentCosts(agentCosts)
		integrationHandler := handlers.NewIntegrationConnectionHandler(integrationService)
		integrationDecryptor, _ := integrationCipher.(services.CredentialDecryptor)
		openCostService := services.NewOpenCostCostService(integrationRepository, integrationDecryptor, openCostAdapter)
		openCostHandler := handlers.NewOpenCostHandler(openCostService)
		environmentApplicationRepository := repositories.NewEnvironmentApplicationRepository()
		environmentApplicationService := services.NewEnvironmentApplicationService(environmentApplicationRepository)
		environmentApplicationHandler := handlers.NewEnvironmentApplicationHandler(environmentApplicationService)
		templatesDirectory := viper.GetString("TEMPLATES_DIR")
		if templatesDirectory == "" {
			templatesDirectory = "templates"
		}
		applicationDeliveryHandler := handlers.NewApplicationDeliveryHandler(services.NewApplicationDeliveryService(environmentApplicationRepository, template.NewEngine(templatesDirectory), openCostService))
		artifactReleaseRepository := repositories.NewArtifactReleaseRepository()
		artifactReleaseService := services.NewArtifactReleaseService(artifactReleaseRepository)
		artifactReleaseHandler := handlers.NewArtifactReleaseHandler(artifactReleaseService)
		planApprovalRepository := repositories.NewPlanApprovalRepository()
		planApprovalService := services.NewPlanApprovalService(planApprovalRepository)
		planApprovalHandler := handlers.NewPlanApprovalHandler(planApprovalService)
		auditService := services.NewAuditEventService(repositories.NewAuditEventRepository())
		auditHandler := handlers.NewAuditEventHandler(auditService)
		agentRepository := repositories.NewAgentRegistrationRepository()
		agentService := services.NewAgentRegistrationService(agentRepository)
		agentHandler := handlers.NewAgentRegistrationHandler(agentService)
		agentHandler.Environments = environmentApplicationRepository
		agentEvidence := services.NewAgentEventService(database.Database, []byte(config.GetJWTSecret()))
		if database.Database != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = agentEvidence.Store.EnsureIndexes(ctx)
			cancel()
		}
		agentEvidenceHandler := handlers.NewAgentEventHandler(agentEvidence)
		agentRolloutHandler := &handlers.AgentRolloutHandler{Service: agentEvidence}
		r.GET("/v1/ready", handlers.NewReadinessHandler(database.Database, agentEvidence.Store.Ready))
		clusterInventoryHandler := &handlers.ClusterInventoryHandler{Service: services.NewClusterInventoryService(agentRepository, environmentApplicationRepository, services.NewAgentObservationService(agentRepository, repositories.NewAgentObservationRepository(database.Database))), Agents: agentService}
		contextHandler := &handlers.ReadOnlyContextHandler{Service: services.NewReadOnlyContextService(environmentApplicationRepository, clusterInventoryHandler.Service), Audit: auditService}
		buildJobs := repositories.NewWorkspaceBuildRepository(database.Database)
		buildDriver := services.NewConfinedBuildExecutor()
		buildDriver.VerifyManifest = services.VerifyBuildManifest
		buildService := &services.WorkspaceBuildService{Jobs: buildJobs, Applications: environmentApplicationRepository, Memberships: workspaceRepository, Registry: services.GetWorkspaceRegistryService(), Executor: buildDriver, Publisher: services.NewBuildPublicationService(repositories.NewBuildPublicationRepository(), auditService)}
		if viper.GetBool("BUILD_ENABLED") && config.RequireCommunityExecution() == nil {
			setup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			buildService.Enabled = buildDriver.DriverAvailable(setup) && buildJobs.EnsureIndexes(setup) == nil
			workspaceBuildsAvailable = buildService.Enabled
			cancel()
			buildService.StartWorker()
		}
		buildHandler := &handlers.WorkspaceBuildHandler{Service: buildService}
		workspaces := v1.Group("/api/workspaces")
		workspaces.Use(middleware.BetaAuthMiddleware(tokenService))
		registerRetiredWorkspaceWorkflowRoutes(workspaces)
		registerRetiredWorkspaceCredentialRoutes(workspaces)
		credentialSetup, credentialCancel := context.WithTimeout(context.Background(), 10*time.Second)
		// Initialization only recognizes the exact historical global-name index.
		// A failure leaves the new management family unavailable; existing
		// attribution and credentials are never guessed or rewritten here.
		_ = services.InitializeWorkspaceCredentialManagement(credentialSetup)
		credentialCancel()
		{
			workspaces.POST("", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "workspace.created", workspaceHandler.Create))
			workspaces.GET("", middleware.SessionIdentityOnly(), workspaceHandler.List)

			workspaceScoped := workspaces.Group("/:workspaceId")
			workspaceScoped.Use(middleware.WorkspaceAuthorizationMiddleware(workspaceRepository), middleware.WorkspaceRoleMiddleware(), middleware.ResourceScopeMiddleware(workspaceResourceScopeResolver{applications: environmentApplicationRepository}), middleware.APITokenAuthorizationMiddlewareWithResolver(apiTokenResourceResolver{applications: environmentApplicationRepository, artifacts: artifactReleaseRepository, plans: planApprovalRepository}, auditService))
			workspaceScoped.GET("/usage", middleware.SessionIdentityOnly(), handlers.AuditedAgentEvidenceRead(auditService, "workspace_usage.read", usageHandler.Get))
			{
				directService := &services.WorkspaceDirectClusterService{Store: repositories.NewWorkspaceDirectClusterRepository(database.Database), Memberships: workspaceRepository, Environments: environmentApplicationRepository, Cipher: integrationCipher, Decryptor: integrationDecryptor, Reader: services.NewDirectClusterReader(), Enabled: services.WorkspaceDirectClustersAvailable}
				directHandler := &handlers.WorkspaceDirectClusterHandler{Service: directService}
				direct := workspaceScoped.Group("/direct-clusters", middleware.SessionIdentityOnly())
				direct.GET("", directHandler.List)
				direct.POST("", handlers.AuditedMutation(auditService, "direct_cluster.created", directHandler.Create))
				direct.GET("/legacy/clusters", directHandler.LegacyClusters)
				direct.GET("/legacy/resources", directHandler.LegacyResources)
				direct.POST("/legacy/clusters/:legacyId/migrate", handlers.AuditedMutation(auditService, "direct_cluster.migrated", directHandler.Migrate))
				direct.POST("/legacy/clusters/:legacyId/archive", handlers.AuditedMutation(auditService, "direct_cluster.legacy_archived", directHandler.ArchiveLegacyCluster))
				direct.POST("/legacy/resources/:legacyId/archive", handlers.AuditedMutation(auditService, "direct_cluster.legacy_archived", directHandler.ArchiveLegacyResource))
				direct.GET("/:clusterId", directHandler.Get)
				direct.PATCH("/:clusterId", handlers.AuditedMutation(auditService, "direct_cluster.updated", directHandler.Update))
				direct.POST("/:clusterId/rotate", handlers.AuditedMutation(auditService, "direct_cluster.rotated", directHandler.Rotate))
				direct.POST("/:clusterId/revoke", handlers.AuditedMutation(auditService, "direct_cluster.revoked", directHandler.Revoke))
				direct.GET("/:clusterId/resources", handlers.AuditedMutation(auditService, "direct_cluster.inventory_read", directHandler.Resources))
				workspaceScoped.GET("/clusters", clusterInventoryHandler.List)
				workspaceScoped.GET("/clusters/:clusterId", clusterInventoryHandler.Get)
				workspaceScoped.GET("/clusters/:clusterId/resources", clusterInventoryHandler.Resources)
				workspaceScoped.GET("/clusters/:clusterId/resources/:resourceId", clusterInventoryHandler.Resource)
				workspaceScoped.POST("/clusters/:clusterId/disconnect", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "agent_registration.revoked", clusterInventoryHandler.Disconnect))
				alertSetup, alertCancel := context.WithTimeout(context.Background(), 10*time.Second)
				alertJobs := repositories.NewWorkspaceAlertRepository(alertSetup, database.Database)
				alertCancel()
				alertService := &services.WorkspaceAlertService{Jobs: alertJobs, Memberships: workspaceRepository, Environments: environmentApplicationRepository, Agents: agentRepository, Observations: services.NewAgentObservationService(agentRepository, repositories.NewAgentObservationRepository(database.Database)), Channels: services.GetAlertService().NotificationChannels(), Audit: auditService}
				alertHandler := &handlers.WorkspaceAlertHandler{Service: alertService}
				alertService.StartWorker()
				workspaceAlerts := workspaceScoped.Group("/alerts", middleware.SessionIdentityOnly())
				workspaceAlerts.GET("/rules", alertHandler.List)
				workspaceAlerts.POST("/rules", handlers.AuditedMutation(auditService, "alert_rule.created", alertHandler.Create))
				workspaceAlerts.GET("/rules/legacy", alertHandler.Legacy)
				workspaceAlerts.POST("/rules/migrate", handlers.AuditedMutation(auditService, "alert_rule.migrated", alertHandler.Migrate))
				workspaceAlerts.GET("/rules/:ruleId", alertHandler.Get)
				workspaceAlerts.PUT("/rules/:ruleId", handlers.AuditedMutation(auditService, "alert_rule.updated", alertHandler.Update))
				workspaceAlerts.DELETE("/rules/:ruleId", handlers.AuditedMutation(auditService, "alert_rule.archived", alertHandler.Archive))
				workspaceAlerts.GET("/events", alertHandler.Events)
				workspaceAlerts.GET("/events/:eventId", alertHandler.Event)
				workspaceAlerts.POST("/events/:eventId/acknowledge", handlers.AuditedMutation(auditService, "alert_event.acknowledged", alertHandler.Acknowledge))
				workspaceAlerts.POST("/events/:eventId/resolve", handlers.AuditedMutation(auditService, "alert_event.resolved", alertHandler.Resolve))
				inboxSetup, inboxCancel := context.WithTimeout(context.Background(), 10*time.Second)
				inboxState := repositories.NewWorkspaceInboxRepository(inboxSetup, database.Database)
				inboxCancel()
				inboxHandler := &handlers.WorkspaceInboxHandler{Service: &services.WorkspaceInboxService{State: inboxState, Alerts: alertService, Policies: workspaceRepository}}
				workspaceInbox := workspaceScoped.Group("/inbox", middleware.SessionIdentityOnly())
				workspaceInbox.GET("/items", inboxHandler.Items)
				workspaceInbox.GET("/follows", inboxHandler.Follows)
				workspaceInbox.PUT("/follows/:ruleId", handlers.AuditedMutation(auditService, "inbox.follow_changed", inboxHandler.SetFollow))
				workspaceInbox.POST("/items/:eventId/read", handlers.AuditedMutation(auditService, "inbox.read", inboxHandler.MarkRead))
				workspaceInbox.POST("/mark-all-read", handlers.AuditedMutation(auditService, "inbox.mark_all_read", inboxHandler.MarkAllRead))
				workspaceInbox.POST("/pause", handlers.AuditedMutation(auditService, "inbox.paused", inboxHandler.Pause))
				workspaceInbox.GET("/legacy", inboxHandler.Legacy)
				workspaceInbox.POST("/legacy/:legacyId/archive", handlers.AuditedMutation(auditService, "inbox.legacy_archived", inboxHandler.ArchiveLegacy))
				importSetup, importCancel := context.WithTimeout(context.Background(), 10*time.Second)
				importJobs := repositories.NewWorkspaceImportRepository(importSetup, database.Database.Collection("import_sessions"))
				importCancel()
				importService := &services.WorkspaceImportService{Jobs: importJobs, Memberships: workspaceRepository, Environments: environmentApplicationRepository, Applications: environmentApplicationService, Cipher: integrationCipher, Decryptor: integrationDecryptor, Analyzer: services.NewWorkspaceImportAnalyzer()}
				importService.StartWorker()
				importHandler := &handlers.WorkspaceImportHandler{Service: importService}
				workspaceImports := workspaceScoped.Group("/imports", middleware.SessionIdentityOnly())
				workspaceImports.GET("", importHandler.List)
				workspaceImports.POST("", handlers.AuditedMutation(auditService, "import.created", importHandler.Start))
				workspaceImports.GET("/legacy", importHandler.Legacy)
				workspaceImports.POST("/migrate", handlers.AuditedMutation(auditService, "import.migrated", importHandler.Migrate))
				workspaceImports.GET("/:importId", importHandler.Get)
				workspaceImports.POST("/:importId/cancel", handlers.AuditedMutation(auditService, "import.cancelled", importHandler.Cancel))
				workspaceImports.POST("/:importId/draft", handlers.AuditedMutation(auditService, "import.draft_created", importHandler.Draft))
				extensionSetup, extensionCancel := context.WithTimeout(context.Background(), 10*time.Second)
				extensionStore := repositories.NewWorkspaceExtensionRepository(extensionSetup, database.Database.Collection("user_plugins"))
				extensionCancel()
				extensionHandler := &handlers.WorkspaceExtensionHandler{Service: &services.WorkspaceExtensionService{Store: extensionStore, Memberships: workspaceRepository}}
				extensions := workspaceScoped.Group("/extensions", middleware.SessionIdentityOnly())
				extensions.GET("", extensionHandler.List)
				extensions.GET("/legacy", extensionHandler.Legacy)
				extensions.PUT("/:pluginId", handlers.AuditedMutation(auditService, "extension.updated", extensionHandler.Set))
				extensions.POST("/migrate", handlers.AuditedMutation(auditService, "extension.migrated", extensionHandler.Migrate))
				workspaceScoped.GET("/templates", middleware.SessionIdentityOnly(), extensionHandler.Templates)
				registerWorkspaceCredentialRoutes(workspaceScoped, auditService)
				workflowHandler := &handlers.WorkspaceWorkflowHandler{Service: services.NewWorkspaceWorkflowService()}
				workspaceWorkflows := workspaceScoped.Group("/workflow-definitions", middleware.SessionIdentityOnly())
				workspaceWorkflows.GET("", handlers.AuditedWorkflowMutation(auditService, "workflow.definitions_read", workflowHandler.List))
				workspaceWorkflows.GET("/legacy", handlers.AuditedWorkflowMutation(auditService, "workflow.legacy_read", workflowHandler.Legacy))
				workspaceWorkflows.POST("/legacy/:id/archive", handlers.AuditedWorkflowMutation(auditService, "workflow.legacy_archived", workflowHandler.ArchiveLegacy))
				workspaceWorkflows.POST("", handlers.AuditedWorkflowMutation(auditService, "workflow.created", workflowHandler.Create))
				workspaceWorkflows.POST("/migrate", handlers.AuditedWorkflowMutation(auditService, "workflow.migrated", workflowHandler.Migrate))
				workspaceWorkflows.GET("/:id", handlers.AuditedWorkflowMutation(auditService, "workflow.definitions_read", workflowHandler.Get))
				workspaceWorkflows.PUT("/:id", handlers.AuditedWorkflowMutation(auditService, "workflow.updated", workflowHandler.Update))
				workspaceWorkflows.DELETE("/:id", handlers.AuditedWorkflowMutation(auditService, "workflow.deleted", workflowHandler.Delete))
				workspaceWorkflows.POST("/:id/clone", handlers.AuditedWorkflowMutation(auditService, "workflow.cloned", workflowHandler.Clone))
				workspaceWorkflows.POST("/:id/save", handlers.AuditedWorkflowMutation(auditService, "workflow.saved", workflowHandler.Update))
				workspaceWorkflows.PUT("/:id/status", handlers.AuditedWorkflowMutation(auditService, "workflow.status_updated", workflowHandler.Update))
				workspaceWorkflows.GET("/:id/runs", workflowHandler.Runs)
				workspaceWorkflows.POST("/:id/run", workflowHandler.Runtime)
				workspaceWorkflows.GET("/:id/status/stream", workflowHandler.Runtime)
				workspaceWorkflows.GET("/:id/nodes/:nodeId/diagnostics", workflowHandler.Runtime)
				workspaceWorkflows.GET("/:id/nodes/:nodeId/fix-template/:fixType", workflowHandler.Runtime)
				workspaceWorkflows.POST("/:id/nodes/:nodeId/fix", workflowHandler.Runtime)
				workspaceWorkflows.GET("/:id/versions", handlers.AuditedWorkflowMutation(auditService, "workflow.history_read", workflowHandler.Versions))
				workspaceWorkflows.GET("/:id/versions/compare", handlers.AuditedWorkflowMutation(auditService, "workflow.history_read", workflowHandler.Compare))
				workspaceWorkflows.GET("/:id/versions/:version", handlers.AuditedWorkflowMutation(auditService, "workflow.history_read", workflowHandler.Version))
				workspaceWorkflows.POST("/:id/versions", handlers.AuditedWorkflowMutation(auditService, "workflow.version_created", workflowHandler.CreateVersion))
				workspaceWorkflows.PUT("/:id/versions/:version", handlers.AuditedWorkflowMutation(auditService, "workflow.version_updated", workflowHandler.UpdateVersion))
				workspaceWorkflows.POST("/:id/versions/:version/restore", handlers.AuditedWorkflowMutation(auditService, "workflow.version_restored", workflowHandler.Restore))
				workspaceScoped.POST("/agent-registrations", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "agent_registration.created", agentHandler.Create))
				workspaceScoped.POST("/agent-registrations/:registrationId/installation-preview", middleware.SessionIdentityOnly(), agentHandler.InstallationPreview)
				workspaceScoped.POST("/agent-registrations/:registrationId/revoke", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "agent_registration.revoked", agentHandler.Revoke))
				workspaceScoped.GET("/agent-registrations/:registrationId/events", handlers.AuditedAgentEvidenceRead(auditService, "agent_event.read", agentEvidenceHandler.Events))
				workspaceScoped.GET("/agent-registrations/:registrationId/rollouts/deployments/:resourceId", handlers.AuditedAgentEvidenceRead(auditService, "agent_rollout.read", agentRolloutHandler.Get))
				workspaceScoped.GET("/agent-registrations/:registrationId/logs", handlers.AuditedAgentEvidenceRead(auditService, "agent_log.read", agentEvidenceHandler.Logs))
				workspaceScoped.GET("/api-tokens", middleware.SessionIdentityOnly(), tokenHandler.List)
				workspaceScoped.GET("/integrations", integrationHandler.List)
				workspaceScoped.GET("/integrations/:integrationId", integrationHandler.Get)
				workspaceScoped.GET("/integrations/:integrationId/opencost", openCostHandler.Detect)
				workspaceScoped.GET("/integrations/:integrationId/costs", openCostHandler.Costs)
				workspaceScoped.POST("/integrations", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "integration.created", integrationHandler.Create))
				workspaceScoped.PATCH("/integrations/:integrationId", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "integration.updated", integrationHandler.Update))
				workspaceScoped.POST("/integrations/:integrationId/test", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "integration.tested", integrationHandler.Test))
				workspaceScoped.DELETE("/integrations/:integrationId", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "integration.revoked", integrationHandler.Revoke))
				workspaceScoped.POST("/api-tokens", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "api_token.created", tokenHandler.Create))
				workspaceScoped.POST("/api-tokens/:tokenId/rotate", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "api_token.rotated", tokenHandler.Rotate))
				workspaceScoped.POST("/api-tokens/:tokenId/revoke", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "api_token.revoked", tokenHandler.Revoke))
				workspaceScoped.GET("", workspaceHandler.Get)
				workspaceScoped.GET("/audit-events", auditHandler.List)
				workspaceScoped.PATCH("", handlers.AuditedMutation(auditService, "workspace.updated", workspaceHandler.Update))
				workspaceScoped.GET("/members", workspaceHandler.ListMembers)
				workspaceScoped.POST("/members", handlers.AuditedMutation(auditService, "membership.created", workspaceHandler.AddMember))
				workspaceScoped.PATCH("/members/:memberId/access-scope", middleware.SessionIdentityOnly(), handlers.AuditedMutation(auditService, "membership.access_scope_updated", workspaceHandler.SetMemberAccessScope))
				workspaceScoped.PATCH("/members/:memberId", handlers.AuditedMutation(auditService, "membership.updated", workspaceHandler.UpdateMember))
				workspaceScoped.DELETE("/members/:memberId", handlers.AuditedMutation(auditService, "membership.removed", workspaceHandler.RemoveMember))
				workspaceScoped.GET("/environments", environmentApplicationHandler.ListEnvironments)
				workspaceScoped.POST("/environments", handlers.AuditedMutation(auditService, "environment.created", environmentApplicationHandler.CreateEnvironment))
				workspaceScoped.GET("/environments/:environmentId", environmentApplicationHandler.GetEnvironment)
				workspaceScoped.PATCH("/environments/:environmentId", handlers.AuditedMutation(auditService, "environment.updated", environmentApplicationHandler.UpdateEnvironment))
				workspaceScoped.GET("/applications", environmentApplicationHandler.ListApplications)
				workspaceScoped.POST("/applications", handlers.AuditedMutation(auditService, "application.created", environmentApplicationHandler.CreateApplication))
				workspaceScoped.GET("/applications/:applicationId", environmentApplicationHandler.GetApplication)
				workspaceScoped.GET("/applications/:applicationId/context", contextHandler.Context)
				applicationBuilds := workspaceScoped.Group("/applications/:applicationId/builds", middleware.SessionIdentityOnly())
				applicationBuilds.GET("", buildHandler.List)
				applicationBuilds.GET("/:buildId", buildHandler.Get)
				applicationBuilds.POST("", handlers.AuditedMutation(auditService, "build.created", buildHandler.Start))
				applicationBuilds.POST("/:buildId/cancel", handlers.AuditedMutation(auditService, "build.cancelled", buildHandler.Cancel))
				applicationBuilds.POST("/:buildId/publish", handlers.AuditedMutation(auditService, "build.publication_retried", buildHandler.Publish))
				workspaceScoped.GET("/applications/:applicationId/explain", contextHandler.Explain)
				workspaceScoped.GET("/applications/:applicationId/diagnose", contextHandler.Diagnose)
				workspaceScoped.GET("/applications/:applicationId/manifests", applicationDeliveryHandler.Manifests)
				workspaceScoped.GET("/applications/:applicationId/costs", applicationDeliveryHandler.Costs)
				workspaceScoped.PATCH("/applications/:applicationId", handlers.AuditedMutation(auditService, "application.updated", environmentApplicationHandler.UpdateApplication))
				workspaceScoped.DELETE("/applications/:applicationId", handlers.AuditedMutation(auditService, "application.archived", environmentApplicationHandler.ArchiveApplication))
				workspaceScoped.GET("/artifacts", artifactReleaseHandler.ListArtifacts)
				workspaceScoped.POST("/artifacts", handlers.AuditedMutation(auditService, "artifact.created", artifactReleaseHandler.CreateArtifact))
				workspaceScoped.GET("/artifacts/:artifactId", artifactReleaseHandler.GetArtifact)
				workspaceScoped.GET("/applications/:applicationId/releases", artifactReleaseHandler.ListReleases)
				workspaceScoped.POST("/applications/:applicationId/releases", handlers.AuditedMutation(auditService, "release.created", artifactReleaseHandler.CreateRelease))
				workspaceScoped.GET("/applications/:applicationId/releases/:releaseId", artifactReleaseHandler.GetRelease)
				workspaceScoped.GET("/plans", planApprovalHandler.ListPlans)
				workspaceScoped.POST("/plans", handlers.AuditedMutation(auditService, "plan.created", planApprovalHandler.CreatePlan))
				workspaceScoped.GET("/plans/:planId", planApprovalHandler.GetPlan)
				workspaceScoped.POST("/plans/:planId/approval-requests", handlers.AuditedMutation(auditService, "approval.requested", planApprovalHandler.RequestApproval))
				workspaceScoped.POST("/plans/:planId/decisions", handlers.AuditedMutation(auditService, "approval.decided", planApprovalHandler.DecidePlan))
			}
		}
		// Agent session transport authenticates with the one-time-exchanged bearer credential.
		v1.POST("/api/agent-registrations/:registrationId/enroll", agentHandler.Enroll)
		v1.POST("/api/agent-sessions/:sessionId/heartbeat", agentHandler.Heartbeat)

		// Dashboard routes
		protected.GET("/dashboard/recent-workflows", handlers.RecentWorkflowsHandler)
		protected.GET("/dashboard/stats", handlers.DashboardStatsHandler)

		// Workflow routes
		workflows := protected.Group("/workflows")
		{
			workflows.POST("", handlers.CreateWorkflowHandler)
			workflows.GET("", handlers.ListWorkflowsHandler)
			workflows.GET("/:id", handlers.GetWorkflowHandler)
			workflows.PUT("/:id", handlers.UpdateWorkflowHandler)
			workflows.DELETE("/:id", handlers.DeleteWorkflowHandler)
			workflows.POST("/:id/clone", handlers.CloneWorkflowHandler)
			workflows.PUT("/:id/status", handlers.UpdateWorkflowStatusHandler)
			workflows.POST("/:id/save", handlers.SaveWorkflowHandler)
			workflows.POST("/:id/run", handlers.RunWorkflowHandler)
			workflows.GET("/:id/runs", handlers.GetWorkflowRunsHandler)
			// Node diagnostics and auto-fix routes
			workflows.GET("/:id/nodes/:nodeId/diagnostics", handlers.GetNodeDiagnosticsHandler)
			workflows.GET("/:id/nodes/:nodeId/fix-template/:fixType", handlers.GetFixTemplateHandler)
			workflows.POST("/:id/nodes/:nodeId/fix", handlers.ApplyNodeFixHandler)
			// Real-time status streaming via SSE
			workflows.GET("/:id/status/stream", handlers.StreamWorkflowStatusHandler)
			// Version control routes (with ownership middleware)
			versions := workflows.Group("/:id/versions")
			versions.Use(middleware.WorkflowOwnershipMiddleware())
			{
				versions.GET("", handlers.ListVersionsHandler)
				versions.GET("/compare", handlers.CompareVersionsHandler) // ?v1=X&v2=Y
				versions.GET("/:version", handlers.GetVersionHandler)
				versions.POST("", handlers.CreateVersionHandler)
				versions.PUT("/:version", handlers.UpdateVersionHandler)
				versions.POST("/:version/restore", handlers.RestoreVersionHandler)
			}
		}

		// Template routes
		protected.GET("/templates", handlers.GetTemplatesHandler)

		// Kubernetes cluster management routes
		clusterHandler := handlers.NewClusterHandler()
		clusters := protected.Group("/clusters")
		{
			clusters.POST("", clusterHandler.AddCluster)
			clusters.GET("", clusterHandler.ListClusters)
			clusters.GET("/default", clusterHandler.GetDefaultCluster)
			clusters.GET("/:name", clusterHandler.GetCluster)
			clusters.PUT("/:name", clusterHandler.UpdateCluster)
			clusters.GET("/:name/status", clusterHandler.GetClusterStatus)
			clusters.GET("/:name/metrics", clusterHandler.GetClusterMetrics)
			clusters.DELETE("/:name", clusterHandler.RemoveCluster)
			clusters.PUT("/:name/default", clusterHandler.SetDefaultCluster)
			clusters.POST("/:name/test", clusterHandler.TestConnection)
			clusters.POST("/:name/refresh", clusterHandler.RefreshMetadata)
			clusters.GET("/:name/logs", clusterHandler.GetClusterLogs)
			clusters.PUT("/:name/credentials", clusterHandler.UpdateCredentials)
			clusters.POST("/:name/share", clusterHandler.ShareCluster)
		}

		// Kubernetes resources routes
		resourcesHandler := handlers.NewResourcesHandler()
		resources := protected.Group("/resources")
		{
			resources.GET("", resourcesHandler.GetResources)
			resources.POST("/sync", resourcesHandler.SyncResources)
			resources.GET("/:id", resourcesHandler.GetResourceByID)
			resources.PATCH("/:id", resourcesHandler.UpdateResourceUserFields)
			resources.GET("/:id/stream", resourcesHandler.StreamResourceStatus)
			resources.GET("/:id/logs/stream", resourcesHandler.StreamPodLogs)
			resources.POST("/:id/exec/terminal/ticket", resourcesHandler.CreateTerminalTicket)
			resources.GET("/:id/exec/terminal", resourcesHandler.HandleTerminalSession)
			resources.GET("/:id/pods", resourcesHandler.GetDeploymentPods)
		}

		// Registry routes (read operations for all authenticated users)
		registryHandler := handlers.NewRegistryHandler()
		registries := protected.Group("/registries")
		{
			registries.GET("", registryHandler.ListRegistries)
			registries.GET("/lookup", registryHandler.GetRegistryForImage) // ?image=ghcr.io/org/app:v1
			registries.GET("/:id", registryHandler.GetRegistry)
		}

		// Plugin routes (CRD extension plugins)
		pluginHandler := handlers.NewPluginHandler()
		plugins := protected.Group("/plugins")
		{
			plugins.GET("", pluginHandler.ListPlugins)
			plugins.GET("/enabled", pluginHandler.GetEnabledPlugins)
			plugins.GET("/categories", pluginHandler.GetCategories)
			plugins.GET("/:id", pluginHandler.GetPlugin)
			plugins.POST("/:id/enable", pluginHandler.EnablePlugin)
			plugins.POST("/:id/disable", pluginHandler.DisablePlugin)
		}

		// Import routes (docker-compose, git repos)
		importHandler := handlers.NewImportHandler()
		imports := protected.Group("/import")
		{
			imports.POST("/analyze", importHandler.AnalyzeImportHandler)
			imports.POST("/apply", importHandler.ApplyImportHandler)
			imports.POST("/upload", importHandler.UploadComposeHandler)
			imports.POST("/create-workflow", importHandler.CreateWorkflowFromImportHandler)
			imports.GET("/:id", importHandler.GetImportSessionHandler)
			imports.GET("/:id/stream", importHandler.StreamImportLogsHandler)
		}

		// Build routes (container image building)
		builds := protected.Group("/builds")
		{
			builds.POST("/start", handlers.StartBuildHandler)
			builds.GET("", handlers.ListBuildsHandler)
			builds.GET("/:id", handlers.GetBuildHandler)
			builds.GET("/:id/stream", handlers.StreamBuildLogsHandler)
			builds.POST("/:id/cancel", handlers.CancelBuildHandler)
		}

		// Alert routes (monitoring)
		alertHandler := handlers.NewAlertHandler()
		alerts := protected.Group("/alerts")
		{
			alerts.GET("/overview", alertHandler.GetOverview)
			alerts.GET("/rules", alertHandler.ListRules)
			alerts.POST("/rules", alertHandler.CreateRule)
			alerts.GET("/rules/:id", alertHandler.GetRule)
			alerts.PUT("/rules/:id", alertHandler.UpdateRule)
			alerts.DELETE("/rules/:id", alertHandler.DeleteRule)
			alerts.PATCH("/rules/:id/toggle", alertHandler.ToggleRule)
			alerts.GET("/templates", alertHandler.ListTemplates)
			alerts.POST("/templates/:templateId/enable", alertHandler.EnableTemplate)
			alerts.GET("/events", alertHandler.ListEvents)
			alerts.PATCH("/events/:id/acknowledge", alertHandler.AcknowledgeEvent)
			alerts.PATCH("/events/:id/resolve", alertHandler.ResolveEvent)
			alerts.GET("/stream", alertHandler.StreamAlerts)
			alerts.POST("/test-fire", alertHandler.FireTestAlert)
		}

		// Notification channel routes (integrations)
		notifHandler := handlers.NewNotificationHandler()
		notifications := protected.Group("/notifications")
		{
			notifications.GET("/channels", notifHandler.ListChannels)
			notifications.POST("/channels", notifHandler.CreateChannel)
			notifications.GET("/channels/:id", notifHandler.GetChannel)
			notifications.PUT("/channels/:id", notifHandler.UpdateChannel)
			notifications.DELETE("/channels/:id", notifHandler.DeleteChannel)
			notifications.POST("/channels/:id/test", notifHandler.TestChannel)
		}

		// Metrics routes (monitoring)
		metricsHandler := handlers.NewMetricsHandler()
		metrics := protected.Group("/metrics")
		{
			metrics.GET("/overview", metricsHandler.GetMetricsOverview)
			metrics.GET("/resources", metricsHandler.GetResourceMetrics)
		}

		// User notification routes (in-app notifications)
		userNotifications := protected.Group("/user-notifications")
		{
			userNotifications.GET("", handlers.ListUserNotificationsHandler)
			userNotifications.GET("/unread-count", handlers.UserNotificationUnreadCountHandler)
			userNotifications.GET("/stream", handlers.StreamUserNotificationsHandler)
			userNotifications.PATCH("/:id/read", handlers.MarkUserNotificationReadHandler)
			userNotifications.POST("/mark-all-read", handlers.MarkAllUserNotificationsReadHandler)
		}

		// Admin routes
		admin := v1.Group("/api/admin")
		// These historical routes only return retirement. Authentication is
		// sufficient; an admin lookup must not touch persistence first.
		admin.Use(middleware.AuthMiddleware())
		{
			// Registry management (admin only)
			adminRegistries := admin.Group("/registries")
			{
				adminRegistries.POST("", registryHandler.CreateRegistry)
				adminRegistries.PUT("/:id", registryHandler.UpdateRegistry)
				adminRegistries.DELETE("/:id", registryHandler.DeleteRegistry)
				adminRegistries.POST("/:id/test", registryHandler.TestConnection)
				adminRegistries.PUT("/:id/default", registryHandler.SetDefault)
			}
		}
	}

	return r
}

// Existing workflow operations cannot accept the stronger definition contract
// without breaking their Beta inputs. Keep their explicit routes retired before
// workspace lookup, body parsing, audit or graph access; current definitions use
// the separately versioned /workflow-definitions operation family.
func registerRetiredWorkspaceWorkflowRoutes(workspaces *gin.RouterGroup) {
	retired := workspaces.Group("/:workspaceId/workflows", middleware.SessionIdentityOnly())
	for _, operation := range []struct{ method, path string }{
		{"GET", ""}, {"POST", ""}, {"GET", "/legacy"}, {"POST", "/migrate"},
		{"GET", "/:id"}, {"PUT", "/:id"}, {"DELETE", "/:id"},
		{"POST", "/:id/clone"}, {"POST", "/:id/save"}, {"PUT", "/:id/status"},
		{"GET", "/:id/runs"}, {"POST", "/:id/run"}, {"GET", "/:id/status/stream"},
		{"GET", "/:id/nodes/:nodeId/diagnostics"}, {"GET", "/:id/nodes/:nodeId/fix-template/:fixType"}, {"POST", "/:id/nodes/:nodeId/fix"},
		{"GET", "/:id/versions"}, {"POST", "/:id/versions"}, {"GET", "/:id/versions/compare"},
		{"GET", "/:id/versions/:version"}, {"PUT", "/:id/versions/:version"}, {"POST", "/:id/versions/:version/restore"},
	} {
		retired.Handle(operation.method, operation.path, handlers.RetiredWorkflowHandler)
	}
}

// parseAllowedOrigins splits a comma-separated string of origins.
// Falls back to localhost if empty.
func parseAllowedOrigins(raw string) []string {
	if raw == "" {
		return []string{"http://localhost:3001"}
	}
	origins := strings.Split(raw, ",")
	for i := range origins {
		origins[i] = strings.TrimSpace(origins[i])
	}
	return origins
}
