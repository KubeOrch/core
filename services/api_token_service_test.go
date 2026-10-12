package services

import (
	"context"
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"sort"
	"testing"
	"time"
)

type memoryTokenStore struct {
	tokens  map[primitive.ObjectID]models.APIToken
	touches int
}

func (m *memoryTokenStore) Insert(_ context.Context, t models.APIToken) error {
	m.tokens[t.ID] = t
	return nil
}
func (m *memoryTokenStore) FindHash(_ context.Context, h string) (models.APIToken, error) {
	for _, t := range m.tokens {
		if t.Hash == h {
			return t, nil
		}
	}
	return models.APIToken{}, repositories.ErrAPITokenNotFound
}
func (m *memoryTokenStore) Find(_ context.Context, w, id primitive.ObjectID) (models.APIToken, error) {
	t, ok := m.tokens[id]
	if !ok || t.WorkspaceID != w {
		return t, repositories.ErrAPITokenNotFound
	}
	return t, nil
}
func (m *memoryTokenStore) List(_ context.Context, w, u primitive.ObjectID, all bool, limit int, cursor primitive.ObjectID) ([]models.APIToken, error) {
	out := []models.APIToken{}
	for _, t := range m.tokens {
		if t.WorkspaceID == w && (all || t.UserID == u) && t.ID.Hex() > cursor.Hex() {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID.Hex() < out[j].ID.Hex() })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
func (m *memoryTokenStore) Rotate(_ context.Context, t models.APIToken, h string, now time.Time) error {
	current := m.tokens[t.ID]
	if current.Hash != t.Hash || current.RevokedAt != nil {
		return repositories.ErrAPITokenNotFound
	}
	current.Hash = h
	current.UpdatedAt = now
	current.RotationCount++
	current.LastUsedAt = nil
	m.tokens[t.ID] = current
	return nil
}
func (m *memoryTokenStore) Revoke(_ context.Context, t models.APIToken, now time.Time) error {
	current := m.tokens[t.ID]
	current.RevokedAt = &now
	current.RevokedBy = t.RevokedBy
	m.tokens[t.ID] = current
	return nil
}
func (m *memoryTokenStore) Touch(_ context.Context, t models.APIToken, now time.Time) error {
	m.touches++
	current := m.tokens[t.ID]
	if current.Hash != t.Hash || current.RevokedAt != nil {
		return repositories.ErrAPITokenNotFound
	}
	current.LastUsedAt = &now
	m.tokens[t.ID] = current
	return nil
}
func tokenFixture() (*APITokenService, *memoryTokenStore, primitive.ObjectID, primitive.ObjectID) {
	store := &memoryTokenStore{tokens: map[primitive.ObjectID]models.APIToken{}}
	s := NewAPITokenService(store)
	s.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	return s, store, primitive.NewObjectID(), primitive.NewObjectID()
}
func tokenInput(s *APITokenService) models.CreateAPITokenRequest {
	return models.CreateAPITokenRequest{Name: " CI ", Scopes: []string{"applications:read"}, ExpiresAt: s.now().Add(time.Hour)}
}
func TestAPITokenLifecycle(t *testing.T) {
	s, store, w, u := tokenFixture()
	ctx := context.Background()
	created, err := s.Create(ctx, w, u, tokenInput(s))
	require.NoError(t, err)
	require.Len(t, created.Secret, 46)
	require.Equal(t, "CI", created.Token.Name)
	id, _ := primitive.ObjectIDFromHex(created.Token.ID)
	stored := store.tokens[id]
	require.NotEqual(t, created.Secret, stored.Hash)
	require.Equal(t, 1, stored.HashVersion)
	serialized, _ := json.Marshal(stored)
	require.NotContains(t, string(serialized), created.Secret)
	require.NotContains(t, string(serialized), stored.Hash)
	token, err := s.Authenticate(ctx, created.Secret)
	require.NoError(t, err)
	require.NoError(t, s.MarkUsed(ctx, token))
	token, err = s.Authenticate(ctx, created.Secret)
	require.NoError(t, err)
	require.NoError(t, s.MarkUsed(ctx, token))
	require.Equal(t, 1, store.touches)
	rotated, err := s.Rotate(ctx, w, u, id)
	require.NoError(t, err)
	require.NotEqual(t, created.Secret, rotated.Secret)
	require.Equal(t, 1, rotated.Token.RotationCount)
	_, err = s.Authenticate(ctx, created.Secret)
	require.ErrorIs(t, err, ErrInvalidAPIToken)
	_, err = s.Authenticate(ctx, rotated.Secret)
	require.NoError(t, err)
	require.NoError(t, s.Revoke(ctx, w, u, id, models.MembershipRoleMember))
	require.NoError(t, s.Revoke(ctx, w, u, id, models.MembershipRoleMember))
	_, err = s.Authenticate(ctx, rotated.Secret)
	require.ErrorIs(t, err, ErrInvalidAPIToken)
	_, err = s.Rotate(ctx, w, u, id)
	require.Error(t, err)
	require.Equal(t, u, store.tokens[id].RevokedBy)
}
func TestAPITokenExpiryInvalidHashAndOwnerBoundaries(t *testing.T) {
	s, store, w, u := tokenFixture()
	ctx := context.Background()
	created, err := s.Create(ctx, w, u, tokenInput(s))
	require.NoError(t, err)
	id, _ := primitive.ObjectIDFromHex(created.Token.ID)
	_, err = s.Rotate(ctx, primitive.NewObjectID(), u, id)
	require.ErrorIs(t, err, repositories.ErrAPITokenNotFound)
	_, err = s.Rotate(ctx, w, primitive.NewObjectID(), id)
	require.ErrorIs(t, err, repositories.ErrAPITokenNotFound)
	err = s.Revoke(ctx, w, primitive.NewObjectID(), id, models.MembershipRoleMember)
	require.ErrorIs(t, err, repositories.ErrAPITokenNotFound)
	stored := store.tokens[id]
	stored.HashVersion = 99
	store.tokens[id] = stored
	_, err = s.Authenticate(ctx, created.Secret)
	require.ErrorIs(t, err, ErrInvalidAPIToken)
	stored.HashVersion = 1
	stored.ExpiresAt = s.now()
	store.tokens[id] = stored
	_, err = s.Authenticate(ctx, created.Secret)
	require.ErrorIs(t, err, ErrInvalidAPIToken)
	_, err = s.Rotate(ctx, w, u, id)
	require.Error(t, err)
	for _, credential := range []string{"", created.Secret + "x", "ko_" + created.Secret[4:], "legacy"} {
		_, err = s.Authenticate(ctx, credential)
		require.Error(t, err)
	}
}
func TestAPITokenInputAndPagination(t *testing.T) {
	s, _, w, u := tokenFixture()
	ctx := context.Background()
	for _, mutate := range []func(*models.CreateAPITokenRequest){func(r *models.CreateAPITokenRequest) { r.Name = " " }, func(r *models.CreateAPITokenRequest) { r.Scopes = nil }, func(r *models.CreateAPITokenRequest) { r.Scopes = []string{"tokens:write"} }, func(r *models.CreateAPITokenRequest) { r.Scopes = []string{"applications:read", "applications:read"} }, func(r *models.CreateAPITokenRequest) { r.ExpiresAt = s.now() }, func(r *models.CreateAPITokenRequest) { r.ExpiresAt = s.now().Add(366 * 24 * time.Hour) }, func(r *models.CreateAPITokenRequest) { r.EnvironmentIDs = []string{"invalid"} }} {
		r := tokenInput(s)
		mutate(&r)
		_, err := s.Create(ctx, w, u, r)
		require.ErrorIs(t, err, ErrInvalidAPITokenRequest)
	}
	for i := 0; i < 3; i++ {
		_, err := s.Create(ctx, w, u, tokenInput(s))
		require.NoError(t, err)
	}
	_, err := s.Create(ctx, w, primitive.NewObjectID(), tokenInput(s))
	require.NoError(t, err)
	page, err := s.List(ctx, w, u, models.MembershipRoleMember, 2, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.True(t, page.PageInfo.HasMore)
	next, err := s.List(ctx, w, u, models.MembershipRoleMember, 2, *page.PageInfo.NextCursor)
	require.NoError(t, err)
	require.Len(t, next.Items, 1)
	_, err = s.List(ctx, primitive.NewObjectID(), u, models.MembershipRoleMember, 2, *page.PageInfo.NextCursor)
	require.ErrorIs(t, err, repositories.ErrInvalidCursor)
	_, err = s.List(ctx, w, primitive.NewObjectID(), models.MembershipRoleMember, 2, *page.PageInfo.NextCursor)
	require.ErrorIs(t, err, repositories.ErrInvalidCursor)
	all, err := s.List(ctx, w, u, models.MembershipRoleOwner, 100, "")
	require.NoError(t, err)
	require.Len(t, all.Items, 4)
}

type tokenEnvironmentResolver struct{ environment *models.Environment }

func (r tokenEnvironmentResolver) GetEnvironment(_ context.Context, w, id primitive.ObjectID) (*models.Environment, error) {
	return r.environment, nil
}
func TestAPITokenEnvironmentMustBelongToWorkspace(t *testing.T) {
	s, _, w, u := tokenFixture()
	r := tokenInput(s)
	r.EnvironmentIDs = []string{primitive.NewObjectID().Hex()}
	ctx := context.Background()
	_, err := s.Create(ctx, w, u, r)
	require.Error(t, err)
	s.environments = tokenEnvironmentResolver{&models.Environment{WorkspaceID: primitive.NewObjectID()}}
	_, err = s.Create(ctx, w, u, r)
	require.Error(t, err)
	s.environments = tokenEnvironmentResolver{&models.Environment{WorkspaceID: w}}
	_, err = s.Create(ctx, w, u, r)
	require.NoError(t, err)
}

func TestAPITokenRotateRechecksCurrentRoleScopes(t *testing.T) {
	s, store, w, u := tokenFixture()
	ctx := context.Background()
	input := tokenInput(s)
	input.Scopes = []string{"applications:write"}
	created, err := s.Create(ctx, w, u, input)
	require.NoError(t, err)
	id, _ := primitive.ObjectIDFromHex(created.Token.ID)
	_, err = s.RotateForRole(ctx, w, u, id, models.MembershipRoleViewer)
	require.ErrorIs(t, err, ErrAPITokenForbidden)
	require.Equal(t, 0, store.tokens[id].RotationCount)
	_, err = s.RotateForRole(ctx, w, u, id, models.MembershipRoleOperator)
	require.NoError(t, err)
	require.Equal(t, 1, store.tokens[id].RotationCount)
}
