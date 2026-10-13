package middleware

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
)

func TestMembershipAndTokenScopeIntersection(t *testing.T) {
	e, other := primitive.NewObjectID(), primitive.NewObjectID()
	a := WorkspaceAuthorization{accessScope: &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"apps", "shared"}}}}, token: &models.APIToken{EnvironmentIDs: []string{e.Hex(), other.Hex()}, Namespaces: []string{"apps", "forbidden"}}}
	require.True(t, a.AllowsNamespace(e, "apps"))
	require.False(t, a.AllowsNamespace(e, "shared"))
	require.False(t, a.AllowsNamespace(e, "forbidden"))
	require.False(t, a.AllowsNamespace(other, "apps"))
	require.False(t, a.AllowsNamespace(e, "*"))
	require.False(t, a.AllowsNamespace(e, ""))
	a.accessScope = &models.ResourceAccessScope{}
	require.False(t, a.AllowsEnvironment(e))
	a.accessScope = &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"*"}}}}
	require.False(t, a.AllowsEnvironment(e))
	a.accessScope = nil
	a.token = nil
	require.True(t, a.AllowsNamespace(e, "apps"))
	require.False(t, a.AllowsNamespace(primitive.NilObjectID, "apps"))
}
func TestDesiredStateAllNamespacesMustBeGranted(t *testing.T) {
	e := primitive.NewObjectID()
	a := WorkspaceAuthorization{accessScope: &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"apps"}}}}}
	raw := func(ns string) any {
		return map[string]any{"type": "configmap", "data": map[string]any{"manifest": map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"namespace": ns}}}}
	}
	require.True(t, a.AllowsDesiredState(e, map[string]any{}))
	require.True(t, a.AllowsDesiredState(e, map[string]any{"nodes": []any{raw("apps")}}))
	require.False(t, a.AllowsDesiredState(e, map[string]any{"nodes": []any{raw("apps"), raw("private")}}))
	require.False(t, a.AllowsDesiredState(e, map[string]any{"secret": "unattributed"}))
	require.False(t, a.AllowsDesiredState(e, map[string]any{"nodes": []any{map[string]any{"type": "configmap", "data": map[string]any{"templateValues": map[string]any{"namespace": "private"}}}}}))
	require.False(t, a.AllowsDesiredState(e, map[string]any{"nodes": []any{map[string]any{"type": "configmap", "data": map[string]any{"manifest": map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{}}}}}}))
}
func TestRefreshAuthorizationUsesCurrentMembershipAndFailsClosed(t *testing.T) {
	w, u, m, e := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	a := WorkspaceAuthorization{workspaceID: w, userID: u, membershipID: m, role: models.MembershipRoleOperator}
	ctx := context.WithValue(context.Background(), workspaceAuthorizationContextKey{}, a)
	member := models.Membership{ID: m, WorkspaceID: w, UserID: u, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive, AccessScope: &models.ResourceAccessScope{}}
	resolver := stubMembershipResolver{find: func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
		return member, true, nil
	}}
	current, err := RefreshWorkspaceAuthorization(ctx, resolver)
	require.NoError(t, err)
	require.Equal(t, models.MembershipRoleViewer, current.Role())
	require.False(t, current.AllowsEnvironment(e))
	member.Status = models.MembershipStatusDisabled
	_, err = RefreshWorkspaceAuthorization(ctx, resolver)
	require.Error(t, err)
	resolver.find = func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
		return models.Membership{}, false, errors.New("storage unavailable")
	}
	_, err = RefreshWorkspaceAuthorization(ctx, resolver)
	require.Error(t, err)
}
