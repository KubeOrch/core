package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"sort"
	"strings"
	"time"
)

var ErrInvalidAPIToken = errors.New("invalid API token")
var ErrInvalidAPITokenRequest = errors.New("invalid API token request")
var ErrAPITokenForbidden = errors.New("API token action forbidden")
var APITokenScopes = []string{"workspaces:read", "workspaces:write", "memberships:read", "memberships:write", "environments:read", "environments:write", "applications:read", "applications:write", "artifacts:read", "artifacts:write", "releases:read", "releases:write", "plans:read", "plans:write", "plans:approve", "integrations:read", "integrations:write", "costs:read", "agents:read", "agents:write", "agents:events:read", "agents:logs:read", "agents:rollouts:read", "audit:read", "clusters:read", "clusters:write", "resources:read", "context:read", "insights:read"}

type APITokenStore interface {
	Insert(context.Context, models.APIToken) error
	FindHash(context.Context, string) (models.APIToken, error)
	Find(context.Context, primitive.ObjectID, primitive.ObjectID) (models.APIToken, error)
	List(context.Context, primitive.ObjectID, primitive.ObjectID, bool, int, primitive.ObjectID) ([]models.APIToken, error)
	Rotate(context.Context, models.APIToken, string, time.Time) error
	Revoke(context.Context, models.APIToken, time.Time) error
	Touch(context.Context, models.APIToken, time.Time) error
}
type APITokenEnvironmentResolver interface {
	GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error)
}

type APITokenService struct {
	environments APITokenEnvironmentResolver
	store        APITokenStore
	now          func() time.Time
}

func NewAPITokenService(store APITokenStore, resolvers ...APITokenEnvironmentResolver) *APITokenService {
	var environments APITokenEnvironmentResolver
	if len(resolvers) == 1 {
		environments = resolvers[0]
	}
	return &APITokenService{store: store, environments: environments, now: func() time.Time { return time.Now().UTC() }}
}
func tokenHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
func tokenSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "ko_" + base64.RawURLEncoding.EncodeToString(b), nil
}
func (s *APITokenService) Create(ctx context.Context, w, u primitive.ObjectID, r models.CreateAPITokenRequest) (models.APITokenSecretResponse, error) {
	now := s.now()
	if r.Namespaces != nil && models.ValidateNamespaceRestrictions(r.Namespaces) != nil {
		return models.APITokenSecretResponse{}, ErrInvalidAPITokenRequest
	}
	r.Name = strings.TrimSpace(r.Name)
	if len(r.Name) < 1 || len(r.Name) > 100 || len(r.Scopes) == 0 || len(r.Scopes) > len(APITokenScopes) || !r.ExpiresAt.After(now) || r.ExpiresAt.After(now.Add(365*24*time.Hour)) {
		return models.APITokenSecretResponse{}, ErrInvalidAPITokenRequest
	}
	allowed := map[string]bool{}
	for _, scope := range APITokenScopes {
		allowed[scope] = true
	}
	seen := map[string]bool{}
	for _, scope := range r.Scopes {
		if !allowed[scope] || seen[scope] {
			return models.APITokenSecretResponse{}, ErrInvalidAPITokenRequest
		}
		seen[scope] = true
	}
	scopes := append([]string(nil), r.Scopes...)
	sort.Strings(scopes)
	environments := append([]string{}, r.EnvironmentIDs...)
	seenEnv := map[string]bool{}
	if len(environments) > 100 {
		return models.APITokenSecretResponse{}, ErrInvalidAPITokenRequest
	}
	for _, id := range environments {
		if environmentID, err := primitive.ObjectIDFromHex(id); err != nil || environmentID.IsZero() || environmentID.Hex() != id || seenEnv[id] {
			return models.APITokenSecretResponse{}, ErrInvalidAPITokenRequest
		}
		if s.environments == nil {
			return models.APITokenSecretResponse{}, ErrInvalidAPITokenRequest
		}
		environmentID, _ := primitive.ObjectIDFromHex(id)
		environment, err := s.environments.GetEnvironment(ctx, w, environmentID)
		if err != nil || environment == nil || environment.WorkspaceID != w {
			return models.APITokenSecretResponse{}, ErrInvalidAPITokenRequest
		}
		seenEnv[id] = true
	}
	sort.Strings(environments)
	secret, err := tokenSecret()
	if err != nil {
		return models.APITokenSecretResponse{}, err
	}
	t := models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Name: r.Name, Scopes: scopes, HashVersion: 1, EnvironmentIDs: environments, Namespaces: r.Namespaces, Hash: tokenHash(secret), ExpiresAt: r.ExpiresAt.UTC(), CreatedAt: now, UpdatedAt: now}
	if err = s.store.Insert(ctx, t); err != nil {
		return models.APITokenSecretResponse{}, err
	}
	return models.APITokenSecretResponse{Token: t.Response(), Secret: secret}, nil
}
func (s *APITokenService) Authenticate(ctx context.Context, secret string) (models.APIToken, error) {
	if len(secret) != 46 || !strings.HasPrefix(secret, "ko_") {
		return models.APIToken{}, ErrInvalidAPIToken
	}
	t, err := s.store.FindHash(ctx, tokenHash(secret))
	if err != nil {
		return models.APIToken{}, ErrInvalidAPIToken
	}
	if t.HashVersion != 1 || subtle.ConstantTimeCompare([]byte(t.Hash), []byte(tokenHash(secret))) != 1 || t.RevokedAt != nil || !t.ExpiresAt.After(s.now()) {
		return models.APIToken{}, ErrInvalidAPIToken
	}
	return t, nil
}
func (s *APITokenService) MarkUsed(ctx context.Context, t models.APIToken) error {
	if t.LastUsedAt != nil && s.now().Sub(*t.LastUsedAt) < 5*time.Minute {
		return nil
	}
	return s.store.Touch(ctx, t, s.now())
}
func (s *APITokenService) List(ctx context.Context, w, u primitive.ObjectID, role models.MembershipRole, limit int, cursor string) (models.APITokenListResponse, error) {
	after := primitive.NilObjectID
	if cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || len(decoded) != 36 {
			return models.APITokenListResponse{}, repositories.ErrInvalidCursor
		}
		var bound primitive.ObjectID
		copy(bound[:], decoded[:12])
		var actor primitive.ObjectID
		copy(actor[:], decoded[12:24])
		if bound != w || actor != u {
			return models.APITokenListResponse{}, repositories.ErrInvalidCursor
		}
		copy(after[:], decoded[24:])
	}
	items, err := s.store.List(ctx, w, u, role.CanManageMembers(), limit+1, after)
	if err != nil {
		return models.APITokenListResponse{}, err
	}
	response := models.APITokenListResponse{Items: []models.APITokenResponse{}}
	if len(items) > limit {
		items = items[:limit]
		response.PageInfo.HasMore = true
		bytes := append(append(append([]byte{}, w[:]...), u[:]...), items[len(items)-1].ID[:]...)
		next := base64.RawURLEncoding.EncodeToString(bytes)
		response.PageInfo.NextCursor = &next
	}
	for _, t := range items {
		response.Items = append(response.Items, t.Response())
	}
	return response, nil
}
func (s *APITokenService) Rotate(ctx context.Context, w, u, id primitive.ObjectID) (models.APITokenSecretResponse, error) {
	return s.rotate(ctx, w, u, id, models.MembershipRoleOwner)
}

// RotateForRole rechecks every stored scope against the caller's current role so demotions cannot rotate an over-privileged credential.
func (s *APITokenService) RotateForRole(ctx context.Context, w, u, id primitive.ObjectID, role models.MembershipRole) (models.APITokenSecretResponse, error) {
	return s.rotate(ctx, w, u, id, role)
}
func (s *APITokenService) rotate(ctx context.Context, w, u, id primitive.ObjectID, role models.MembershipRole) (models.APITokenSecretResponse, error) {
	t, err := s.store.Find(ctx, w, id)
	if err != nil {
		return models.APITokenSecretResponse{}, err
	}
	if t.UserID != u {
		return models.APITokenSecretResponse{}, repositories.ErrAPITokenNotFound
	}
	now := s.now()
	if t.RevokedAt != nil || !t.ExpiresAt.After(now) {
		return models.APITokenSecretResponse{}, repositories.ErrAPITokenNotFound
	}
	for _, scope := range t.Scopes {
		if !role.AllowsScope(scope) {
			return models.APITokenSecretResponse{}, ErrAPITokenForbidden
		}
	}
	secret, err := tokenSecret()
	if err != nil {
		return models.APITokenSecretResponse{}, err
	}
	if err = s.store.Rotate(ctx, t, tokenHash(secret), now); err != nil {
		return models.APITokenSecretResponse{}, err
	}
	t.UpdatedAt = now
	t.LastUsedAt = nil
	t.RotationCount++
	return models.APITokenSecretResponse{Token: t.Response(), Secret: secret}, nil
}
func (s *APITokenService) Revoke(ctx context.Context, w, u, id primitive.ObjectID, role models.MembershipRole) error {
	t, err := s.store.Find(ctx, w, id)
	if err != nil {
		return err
	}
	if t.UserID != u && !role.CanManageMembers() {
		return repositories.ErrAPITokenNotFound
	}
	t.RevokedBy = u
	return s.store.Revoke(ctx, t, s.now())
}
