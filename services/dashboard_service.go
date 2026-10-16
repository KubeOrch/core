package services

import "github.com/KubeOrch/core/models"

// No process-wide aggregate or monthly cache reads personal workflows.
func computeStats() (models.StatsSnapshot, error) {
	return models.StatsSnapshot{}, ErrLegacyWorkflowRetired
}
func GetDashboardStats() (*models.DashboardStatsResponse, error) {
	return nil, ErrLegacyWorkflowRetired
}
