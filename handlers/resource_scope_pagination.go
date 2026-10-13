package handlers

import (
	"context"
	"fmt"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/repositories"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Scan beyond denied rows and expose continuation only for an authorized item.
// The scan budget fails explicitly rather than returning a false end-of-list.
func (h *EnvironmentApplicationHandler) scopedEnvironments(ctx context.Context, a middleware.WorkspaceAuthorization, limit int, cursor string) (models.EnvironmentListResponse, error) {
	result := models.EnvironmentListResponse{Items: []models.EnvironmentResponse{}}
	seen := map[string]bool{}
	for scanned := 0; scanned < 10000; scanned += 100 {
		page, err := h.application.ListEnvironments(ctx, a.WorkspaceID(), 100, cursor)
		if err != nil {
			return result, err
		}
		for _, item := range page.Items {
			id, err := primitive.ObjectIDFromHex(item.ID)
			if err != nil || item.WorkspaceID != a.WorkspaceID().Hex() || !a.AllowsEnvironment(id) {
				continue
			}
			result.Items = append(result.Items, item)
			if len(result.Items) > limit {
				last := result.Items[limit-1]
				lastID, _ := primitive.ObjectIDFromHex(last.ID)
				next := repositories.EnvironmentContinuation(a.WorkspaceID(), lastID, last.CreatedAt)
				result.Items = result.Items[:limit]
				result.PageInfo = models.PageInfo{HasMore: true, NextCursor: &next}
				return result, nil
			}
		}
		if !page.PageInfo.HasMore || page.PageInfo.NextCursor == nil {
			return result, nil
		}
		cursor = *page.PageInfo.NextCursor
		if seen[cursor] {
			return result, fmt.Errorf("scope pagination did not advance")
		}
		seen[cursor] = true
	}
	return result, fmt.Errorf("scope pagination scan budget exceeded")
}
func (h *EnvironmentApplicationHandler) scopedApplications(ctx context.Context, a middleware.WorkspaceAuthorization, environment *primitive.ObjectID, includeArchived bool, limit int, cursor string) (models.ApplicationListResponse, error) {
	result := models.ApplicationListResponse{Items: []models.ApplicationResponse{}}
	seen := map[string]bool{}
	for scanned := 0; scanned < 10000; scanned += 100 {
		page, err := h.application.ListApplications(ctx, a.WorkspaceID(), environment, includeArchived, 100, cursor)
		if err != nil {
			return result, err
		}
		for _, item := range page.Items {
			id, err := primitive.ObjectIDFromHex(item.EnvironmentID)
			appID, appErr := primitive.ObjectIDFromHex(item.ID)
			if err != nil || appErr != nil || item.WorkspaceID != a.WorkspaceID().Hex() || !a.AllowsApplicationState(id, appID, item.DesiredState) {
				continue
			}
			result.Items = append(result.Items, item)
			if len(result.Items) > limit {
				last := result.Items[limit-1]
				lastID, _ := primitive.ObjectIDFromHex(last.ID)
				next := repositories.ApplicationContinuation(a.WorkspaceID(), environment, includeArchived, lastID, last.CreatedAt)
				result.Items = result.Items[:limit]
				result.PageInfo = models.PageInfo{HasMore: true, NextCursor: &next}
				return result, nil
			}
		}
		if !page.PageInfo.HasMore || page.PageInfo.NextCursor == nil {
			return result, nil
		}
		cursor = *page.PageInfo.NextCursor
		if seen[cursor] {
			return result, fmt.Errorf("scope pagination did not advance")
		}
		seen[cursor] = true
	}
	return result, fmt.Errorf("scope pagination scan budget exceeded")
}

func applicationScopeResponseAllowed(c *gin.Context, a middleware.WorkspaceAuthorization, response models.ApplicationResponse) bool {
	if !a.Restricted() {
		return true
	}
	environment, envErr := primitive.ObjectIDFromHex(response.EnvironmentID)
	application, appErr := primitive.ObjectIDFromHex(response.ID)
	if envErr != nil || appErr != nil || response.WorkspaceID != a.WorkspaceID().Hex() || !a.AllowsApplicationState(environment, application, response.DesiredState) {
		api.WriteProblem(c, 403, "resource_scope_restricted", "Resource scope restricted", "The current application is outside the environment and namespace grants.")
		return false
	}
	return true
}
