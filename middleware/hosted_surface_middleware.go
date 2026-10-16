package middleware

import (
	"github.com/KubeOrch/core/services"
	"net/http"
	"strings"

	"github.com/KubeOrch/core/utils/config"
	"github.com/gin-gonic/gin"
)

// legacyHostedSurfaceFamilies are user-scoped or globally scoped Community
// contracts. None provide the full hosted tenant/execution boundary. Match the
// registered Gin route (not a user-controlled query/path substring), and fail
// closed for new handlers added within one of these families.
var legacyHostedSurfaceFamilies = [...]string{
	"workflows", "clusters", "resources", "builds", "import", "dashboard",
	"search", "registries", "admin/registries", "alerts", "notifications", "user-notifications", "metrics",
}

func HostedSurfaceMiddleware(mode config.DeploymentMode) gin.HandlerFunc {
	return func(c *gin.Context) {
		if mode != config.DeploymentCommunity && mode != config.DeploymentHosted {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "Invalid deployment configuration", "code": "deployment_configuration_invalid"})
			return
		}
		if mode == config.DeploymentHosted {
			for _, family := range legacyHostedSurfaceFamilies {
				prefix := "/v1/api/" + family
				path := c.FullPath()
				if path == prefix || strings.HasPrefix(path, prefix+"/") {
					c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": config.ErrHostedSurfaceUnavailable.Error(), "code": "hosted_surface_unavailable", "surface": family})
					return
				}
			}
		}
		c.Next()
	}
}

func RuntimeCapabilitiesHandler(mode config.DeploymentMode, buildAvailability ...func() bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var unavailable []string
		buildsAvailable := mode == config.DeploymentCommunity && config.CommunityBuildDriverConfigured()
		if len(buildAvailability) > 0 {
			buildsAvailable = buildsAvailable && buildAvailability[0] != nil && buildAvailability[0]()
		}
		if mode == config.DeploymentHosted {
			unavailable = append([]string{}, legacyHostedSurfaceFamilies[:]...)
		} else {
			// User-only personal producers and routes are retired in Community
			// too; the explicit workspace inbox is a separate scoped contract.
			unavailable = []string{"user-notifications", "clusters", "resources", "metrics", "workflows", "dashboard", "search", "registries", "admin/registries", "notifications"}
			if !buildsAvailable {
				unavailable = append(unavailable, "builds")
			}
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"deploymentMode": mode, "unavailableLegacySurfaces": unavailable, "workspaceBuildsAvailable": buildsAvailable, "workspaceDirectClustersAvailable": mode == config.DeploymentCommunity && services.WorkspaceDirectClustersAvailable()})
	}
}
