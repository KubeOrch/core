package services

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/sirupsen/logrus"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// httpClient defines the narrow HTTP dependency used by registry connection checks.
type httpClient interface {
	Do(*http.Request) (*http.Response, error)
}

type RegistryService struct {
	logger     *logrus.Logger
	httpClient httpClient
}

// Construction retains only the private provider transport reused by the current
// workspace probe. It never initializes personal persistence or starts probes.
func NewRegistryService() *RegistryService {
	return &RegistryService{
		logger: logrus.New(),
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			// Credentialed probes must not follow redirects: default Go policy can keep
			// Authorization across same-host/subdomain redirects including HTTPS→HTTP.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) == 0 {
					return nil
				}
				if via[0].Header.Get("Authorization") != "" {
					return fmt.Errorf("redirect not allowed for credentialed registry checks")
				}
				if !strings.EqualFold(req.URL.Scheme, "https") {
					return fmt.Errorf("redirect to non-HTTPS not allowed")
				}
				if len(via) >= 10 {
					return fmt.Errorf("stopped after 10 redirects")
				}
				return nil
			},
		},
	}
}

// ErrLegacyRegistryRetired closes the old personal service even for callers
// carrying a former owner context. Canonical workspace credentials use the
// separate service and current membership/credential revision claims.
var ErrLegacyRegistryRetired = repositories.ErrLegacyRegistryRetired

func (*RegistryService) CreateRegistry(context.Context, *models.Registry) error {
	return ErrLegacyRegistryRetired
}
func (*RegistryService) GetRegistry(context.Context, primitive.ObjectID) (*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryService) GetRegistryByName(context.Context, string) (*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryService) ListRegistries(context.Context) ([]*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryService) GetRegistriesByType(context.Context, models.RegistryType) ([]*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryService) GetDefaultRegistry(context.Context, models.RegistryType) (*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryService) GetRegistryForImage(context.Context, string) (*models.Registry, error) {
	return nil, ErrLegacyRegistryRetired
}
func (*RegistryService) UpdateRegistry(context.Context, primitive.ObjectID, map[string]interface{}) error {
	return ErrLegacyRegistryRetired
}
func (*RegistryService) UpdateRegistryCredentials(context.Context, primitive.ObjectID, models.RegistryCredentials) error {
	return ErrLegacyRegistryRetired
}
func (*RegistryService) SetDefaultRegistry(context.Context, primitive.ObjectID) error {
	return ErrLegacyRegistryRetired
}
func (*RegistryService) DeleteRegistry(context.Context, primitive.ObjectID) error {
	return ErrLegacyRegistryRetired
}
func (*RegistryService) TestRegistryConnection(context.Context, primitive.ObjectID) error {
	return ErrLegacyRegistryRetired
}
func (*RegistryService) GenerateDockerConfigJSON(context.Context, *models.Registry) ([]byte, error) {
	return nil, ErrLegacyRegistryRetired
}

// Helper functions

func (s *RegistryService) validateRegistry(registry *models.Registry) error {
	if registry.Name == "" {
		return fmt.Errorf("registry name is required")
	}

	switch registry.RegistryType {
	case models.RegistryTypeDockerHub, models.RegistryTypeGHCR:
		if registry.Credentials.Username == "" || registry.Credentials.Password == "" {
			return fmt.Errorf("username and password/token are required")
		}
	case models.RegistryTypeECR:
		if registry.Credentials.AccessKeyID == "" || registry.Credentials.SecretAccessKey == "" {
			return fmt.Errorf("AWS access key ID and secret access key are required")
		}
		if registry.Credentials.Region == "" {
			return fmt.Errorf("AWS region is required")
		}
		if registry.RegistryURL == "" {
			return fmt.Errorf("ECR registry URL is required")
		}
	case models.RegistryTypeGCR:
		if registry.Credentials.ServiceAccountJSON == "" {
			return fmt.Errorf("service account JSON is required")
		}
	case models.RegistryTypeACR:
		if registry.RegistryURL == "" {
			return fmt.Errorf("ACR registry URL is required")
		}
		if registry.Credentials.ClientID == "" || registry.Credentials.ClientSecret == "" {
			return fmt.Errorf("client ID and client secret are required")
		}
	case models.RegistryTypeCustom:
		if registry.RegistryURL == "" {
			return fmt.Errorf("registry URL is required")
		}
		if registry.Credentials.Username == "" || registry.Credentials.Password == "" {
			return fmt.Errorf("username and password are required")
		}
	default:
		return fmt.Errorf("unsupported registry type: %s", registry.RegistryType)
	}

	return nil
}

func (s *RegistryService) testConnection(ctx context.Context, registry *models.Registry) error {
	switch registry.RegistryType {
	case models.RegistryTypeDockerHub:
		return s.testDockerHubConnection(ctx, registry)
	case models.RegistryTypeGHCR:
		return s.testGHCRConnection(ctx, registry)
	case models.RegistryTypeECR:
		return s.testECRConnection(ctx, registry)
	case models.RegistryTypeGCR:
		return s.testGCRConnection(ctx, registry)
	case models.RegistryTypeACR:
		return s.testACRConnection(ctx, registry)
	case models.RegistryTypeCustom:
		return s.testCustomRegistryConnection(ctx, registry)
	default:
		return fmt.Errorf("unsupported registry type for connection test: %s", registry.RegistryType)
	}
}

func (s *RegistryService) testDockerHubConnection(ctx context.Context, registry *models.Registry) error {
	return s.testRegistryBearerConnection(ctx, registry, registryBearerProvider{
		name: "Docker Hub", probe: "https://registry-1.docker.io/v2/",
		realm: "https://auth.docker.io/token", service: "registry.docker.io",
	})
}

func (s *RegistryService) testGHCRConnection(ctx context.Context, registry *models.Registry) error {
	return s.testRegistryBearerConnection(ctx, registry, registryBearerProvider{
		name: "GHCR", probe: "https://ghcr.io/v2/",
		realm: "https://ghcr.io/token", service: "ghcr.io",
	})
}

func (s *RegistryService) testECRConnection(ctx context.Context, registry *models.Registry) error {
	if registry.RegistryURL == "" {
		return fmt.Errorf("ECR registry URL is required")
	}

	// Actually test by getting auth token from AWS ECR API
	_, _, err := s.getECRAuthToken(ctx, registry)
	if err != nil {
		return fmt.Errorf("ECR authentication failed: %w", err)
	}

	s.logger.WithFields(logrus.Fields{
		"registry": registry.Name,
		"url":      registry.RegistryURL,
	}).Debug("ECR connection test successful")

	return nil
}

func (s *RegistryService) testGCRConnection(ctx context.Context, registry *models.Registry) error {
	// GCR uses service account JSON
	// For a proper test, we'd need to parse the JSON and use it for OAuth
	// For now, just validate the JSON is valid
	var sa map[string]interface{}
	if err := json.Unmarshal([]byte(registry.Credentials.ServiceAccountJSON), &sa); err != nil {
		return fmt.Errorf("invalid service account JSON: %w", err)
	}

	// Check for required fields
	requiredFields := []string{"client_email", "private_key", "project_id"}
	for _, field := range requiredFields {
		if _, ok := sa[field]; !ok {
			return fmt.Errorf("service account JSON missing required field: %s", field)
		}
	}

	return nil
}

func (s *RegistryService) testACRConnection(ctx context.Context, registry *models.Registry) error {
	// ACR uses Azure AD authentication
	// For a proper test, we'd need Azure SDK
	// For now, just validate the URL is reachable
	if registry.RegistryURL == "" {
		return fmt.Errorf("ACR registry URL is required")
	}

	req, err := http.NewRequestWithContext(ctx, "GET", registry.RegistryURL+"/v2/", nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("connection failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// 401 is expected without proper auth
	if resp.StatusCode == 200 || resp.StatusCode == 401 {
		return nil
	}

	return fmt.Errorf("unexpected status code: %d", resp.StatusCode)
}

func (s *RegistryService) testCustomRegistryConnection(ctx context.Context, registry *models.Registry) error {
	if registry.RegistryURL == "" {
		return fmt.Errorf("registry URL is required")
	}

	// Parse first so URL userinfo cannot bypass credential classification / HTTPS checks.
	parsed, err := url.Parse(registry.RegistryURL)
	if err != nil {
		return fmt.Errorf("invalid registry URL for %q", customRegistryLabel(registry))
	}
	if parsed.User != nil {
		return fmt.Errorf("invalid registry URL for %q: credentials must not be embedded in the URL", customRegistryLabel(registry))
	}

	hasUsername := registry.Credentials.Username != ""
	hasPassword := registry.Credentials.Password != ""
	if hasUsername != hasPassword {
		return fmt.Errorf("incomplete credentials: registry %q requires both username and password, or neither", customRegistryLabel(registry))
	}
	credentialsConfigured := hasUsername && hasPassword

	if credentialsConfigured {
		if !strings.EqualFold(parsed.Scheme, "https") {
			return fmt.Errorf("insecure registry URL: credentials for registry %q require HTTPS", customRegistryLabel(registry))
		}
	}

	req, err := http.NewRequestWithContext(ctx, "GET", registry.RegistryURL+"/v2/", nil)
	if err != nil {
		return fmt.Errorf("failed to create request for registry %q", customRegistryLabel(registry))
	}

	if credentialsConfigured {
		auth := base64.StdEncoding.EncodeToString([]byte(registry.Credentials.Username + ":" + registry.Credentials.Password))
		req.Header.Set("Authorization", "Basic "+auth)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		// Do not wrap the transport error: *http.Client may include URL userinfo/query.
		return fmt.Errorf("connection failed: unable to reach registry %q", customRegistryLabel(registry))
	}
	defer func() { _ = resp.Body.Close() }()

	// Success requires an authenticated 2xx when credentials are configured.
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}

	if credentialsConfigured && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		return fmt.Errorf("authentication failed: registry %q rejected credentials with HTTP %d", customRegistryLabel(registry), resp.StatusCode)
	}

	// Without credentials, 401 indicates the /v2/ endpoint is reachable (auth challenge).
	if !credentialsConfigured && resp.StatusCode == http.StatusUnauthorized {
		return nil
	}

	return fmt.Errorf("unexpected status: registry %q returned HTTP %d", customRegistryLabel(registry), resp.StatusCode)
}

// customRegistryLabel identifies a registry in errors without credential material.
func customRegistryLabel(registry *models.Registry) string {
	if registry.Name != "" {
		return registry.Name
	}
	return sanitizeRegistryURLForLabel(registry.RegistryURL)
}

// sanitizeRegistryURLForLabel strips userinfo, query, and fragment before using a URL as an error label.
func sanitizeRegistryURLForLabel(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "invalid registry URL"
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

// getECRAuthToken retrieves a temporary auth token from AWS ECR
func (s *RegistryService) getECRAuthToken(ctx context.Context, registry *models.Registry) (username, password string, err error) {
	// Create AWS config with static credentials
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion(registry.Credentials.Region),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			registry.Credentials.AccessKeyID,
			registry.Credentials.SecretAccessKey,
			"",
		)),
	)
	if err != nil {
		return "", "", fmt.Errorf("failed to load AWS config: %w", err)
	}

	// Create ECR client and get authorization token
	client := ecr.NewFromConfig(cfg)
	output, err := client.GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return "", "", fmt.Errorf("failed to get ECR auth token: %w", err)
	}

	if len(output.AuthorizationData) == 0 {
		return "", "", fmt.Errorf("no authorization data returned from ECR")
	}

	// Token is base64 encoded "AWS:password"
	authToken := *output.AuthorizationData[0].AuthorizationToken
	decoded, err := base64.StdEncoding.DecodeString(authToken)
	if err != nil {
		return "", "", fmt.Errorf("failed to decode auth token: %w", err)
	}

	parts := strings.SplitN(string(decoded), ":", 2)
	if len(parts) != 2 {
		return "", "", fmt.Errorf("invalid auth token format")
	}

	s.logger.WithFields(logrus.Fields{
		"registry": registry.Name,
		"region":   registry.Credentials.Region,
	}).Debug("Successfully obtained ECR auth token")

	return parts[0], parts[1], nil // "AWS", <token>
}

func (s *RegistryService) getAuthCredentials(ctx context.Context, registry *models.Registry) (username, password string, err error) {
	switch registry.RegistryType {
	case models.RegistryTypeDockerHub, models.RegistryTypeGHCR, models.RegistryTypeCustom:
		return registry.Credentials.Username, registry.Credentials.Password, nil
	case models.RegistryTypeGCR:
		// GCR uses _json_key as username and the service account JSON as password
		return "_json_key", registry.Credentials.ServiceAccountJSON, nil
	case models.RegistryTypeACR:
		// ACR uses client ID and client secret
		return registry.Credentials.ClientID, registry.Credentials.ClientSecret, nil
	case models.RegistryTypeECR:
		// ECR requires temporary token from AWS API
		return s.getECRAuthToken(ctx, registry)
	default:
		return "", "", fmt.Errorf("unsupported registry type: %s", registry.RegistryType)
	}
}

// Singleton instance
var (
	registryServiceInstance *RegistryService
	registryServiceOnce     sync.Once
)

func GetRegistryService() *RegistryService {
	registryServiceOnce.Do(func() {
		registryServiceInstance = NewRegistryService()
	})
	return registryServiceInstance
}
