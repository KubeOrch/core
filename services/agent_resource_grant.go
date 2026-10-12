package services

import "github.com/KubeOrch/core/models"

// effectiveAgentResources intersects the immutable enrollment session upper
// bound with the current persisted registration grant. Only nil registration
// resources retain the legacy Stage1 grant; explicit empty resources deny all.
// Return a nonnil slice so deny-all is JSON [] rather than legacy null.
func effectiveAgentResources(session, registration []models.AgentResource) []models.AgentResource {
	if registration == nil {
		registration = models.Stage1AgentResources()
	}
	allowed := make(map[models.AgentResource]bool, len(registration))
	for _, resource := range registration {
		allowed[resource] = true
	}
	effective := []models.AgentResource{}
	seen := make(map[models.AgentResource]bool, len(session))
	for _, resource := range session {
		if allowed[resource] && !seen[resource] {
			effective = append(effective, resource)
			seen[resource] = true
		}
	}
	return effective
}
