package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"testing"
	"time"
)

type scopedPageApplication struct {
	stubEnvironmentApplication
	environments func(string) (models.EnvironmentListResponse, error)
}

func (s scopedPageApplication) ListEnvironments(_ context.Context, _ primitive.ObjectID, _ int, cursor string) (models.EnvironmentListResponse, error) {
	return s.environments(cursor)
}
func TestScopedListsSkipDeniedPagesAndOnlyExposeAuthorizedContinuation(t *testing.T) {
	w, u, e, denied, first, second := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	scope := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"apps"}}}}
	internal := "denied-internal-cursor"
	now := time.Now().UTC()
	for _, kind := range []string{"environments", "applications"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			stub := scopedPageApplication{environments: func(cursor string) (models.EnvironmentListResponse, error) {
				calls++
				if cursor == "" {
					return models.EnvironmentListResponse{Items: []models.EnvironmentResponse{{ID: denied.Hex(), WorkspaceID: w.Hex()}}, PageInfo: models.PageInfo{HasMore: true, NextCursor: &internal}}, nil
				}
				require.Equal(t, internal, cursor)
				return models.EnvironmentListResponse{Items: []models.EnvironmentResponse{{ID: e.Hex(), WorkspaceID: w.Hex(), CreatedAt: now}}}, nil
			}, stubEnvironmentApplication: stubEnvironmentApplication{listApplications: func(_ context.Context, _ primitive.ObjectID, _ *primitive.ObjectID, _ bool, _ int, cursor string) (models.ApplicationListResponse, error) {
				calls++
				if cursor == "" {
					return models.ApplicationListResponse{Items: []models.ApplicationResponse{{ID: denied.Hex(), WorkspaceID: w.Hex(), EnvironmentID: denied.Hex()}}, PageInfo: models.PageInfo{HasMore: true, NextCursor: &internal}}, nil
				}
				require.Equal(t, internal, cursor)
				return models.ApplicationListResponse{Items: []models.ApplicationResponse{{ID: first.Hex(), WorkspaceID: w.Hex(), EnvironmentID: e.Hex(), DesiredState: map[string]any{}, CreatedAt: now}, {ID: second.Hex(), WorkspaceID: w.Hex(), EnvironmentID: e.Hex(), DesiredState: map[string]any{}, CreatedAt: now}}}, nil
			}}}
			gin.SetMode(gin.TestMode)
			router := gin.New()
			router.Use(func(c *gin.Context) { c.Set("userID", u.Hex()) })
			members := stubWorkspaceMembershipResolver{find: func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
				return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive, AccessScope: scope}, true, nil
			}}
			group := router.Group("/v1/api/workspaces/:workspaceId", middleware.WorkspaceAuthorizationMiddleware(members))
			handler := NewEnvironmentApplicationHandler(stub)
			if kind == "environments" {
				group.GET("/environments", handler.ListEnvironments)
			} else {
				group.GET("/applications", handler.ListApplications)
			}
			request := httptest.NewRequest("GET", "/v1/api/workspaces/"+w.Hex()+"/"+kind+"?limit=1", nil)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			require.Equal(t, 200, response.Code, response.Body.String())
			require.Equal(t, 2, calls)
			require.NotContains(t, response.Body.String(), denied.Hex())
			require.NotContains(t, response.Body.String(), internal)
			if kind == "applications" {
				var page models.ApplicationListResponse
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &page))
				require.Len(t, page.Items, 1)
				require.Equal(t, first.Hex(), page.Items[0].ID)
				require.True(t, page.PageInfo.HasMore)
				raw, err := base64.RawURLEncoding.DecodeString(*page.PageInfo.NextCursor)
				require.NoError(t, err)
				require.Equal(t, first[:], raw[len(raw)-12:])
			} else {
				var page models.EnvironmentListResponse
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &page))
				require.Len(t, page.Items, 1)
				require.False(t, page.PageInfo.HasMore)
				require.Nil(t, page.PageInfo.NextCursor)
			}
		})
	}
}
