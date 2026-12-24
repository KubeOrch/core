package services

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
)

type registryBearerProvider struct{ name, probe, realm, service string }

// Official provider trust relationships are fixed. A challenge cannot select an
// arbitrary credential receiver, scope service, redirect or HTTPS downgrade.
func (s *RegistryService) testRegistryBearerConnection(ctx context.Context, registry *models.Registry, provider registryBearerProvider) error {
	if registry == nil || registry.Credentials.Username == "" || registry.Credentials.Password == "" || strings.ContainsAny(registry.Credentials.Username, ":\r\n") {
		return fmt.Errorf("%s username and password/token are required", provider.name)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := s.httpClient
	if configured, ok := client.(*http.Client); ok {
		copy := *configured
		copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &copy
	}
	if client == nil {
		return fmt.Errorf("%s connection failed", provider.name)
	}
	request := func(endpoint, bearer string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, fmt.Errorf("%s connection failed", provider.name)
		}
		req.Header.Set("Accept", "application/json")
		if bearer == "" {
			req.SetBasicAuth(registry.Credentials.Username, registry.Credentials.Password)
		} else {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		response, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("%s connection failed: %w", provider.name, ctx.Err())
			}
			return nil, fmt.Errorf("%s connection failed", provider.name)
		}
		if response == nil || response.Body == nil {
			return nil, fmt.Errorf("%s invalid registry response", provider.name)
		}
		return response, nil
	}
	first, err := request(provider.probe, "")
	if err != nil {
		return err
	}
	if first.StatusCode == http.StatusOK {
		_ = first.Body.Close()
		return nil
	}
	if first.StatusCode != http.StatusUnauthorized {
		_ = first.Body.Close()
		return fmt.Errorf("%s authentication rejected (HTTP %d)", provider.name, first.StatusCode)
	}
	var challenge string
	for _, value := range first.Header.Values("WWW-Authenticate") {
		scheme, _, _ := strings.Cut(strings.TrimSpace(value), " ")
		if strings.EqualFold(scheme, "Bearer") {
			if challenge != "" {
				_ = first.Body.Close()
				return fmt.Errorf("%s invalid authentication challenge", provider.name)
			}
			challenge = value
		}
	}
	_ = first.Body.Close()
	parameters, err := parseRegistryBearerChallenge(challenge)
	if err != nil || parameters["realm"] != provider.realm || parameters["service"] != provider.service {
		return fmt.Errorf("%s invalid or untrusted authentication challenge", provider.name)
	}
	endpoint, _ := url.Parse(provider.realm)
	query := url.Values{"service": {provider.service}, "client_id": {"kubeorch"}}
	for _, scope := range strings.Fields(parameters["scope"]) {
		query.Add("scope", scope)
	}
	endpoint.RawQuery = query.Encode()
	exchange, err := request(endpoint.String(), "")
	if err != nil {
		return err
	}
	if exchange.StatusCode != http.StatusOK {
		_ = exchange.Body.Close()
		return fmt.Errorf("%s token authentication rejected (HTTP %d)", provider.name, exchange.StatusCode)
	}
	body, readErr := io.ReadAll(io.LimitReader(exchange.Body, (64<<10)+1))
	_ = exchange.Body.Close()
	if readErr != nil || len(body) > 64<<10 {
		return fmt.Errorf("%s invalid token response", provider.name)
	}
	token, tokenErr := parseRegistryTokenResponse(body)
	if tokenErr != nil {
		return fmt.Errorf("%s invalid token response", provider.name)
	}
	verified, err := request(provider.probe, token)
	if err != nil {
		return err
	}
	_ = verified.Body.Close()
	if verified.StatusCode != http.StatusOK {
		return fmt.Errorf("%s bearer authentication rejected (HTTP %d)", provider.name, verified.StatusCode)
	}
	return nil
}

func parseRegistryTokenResponse(body []byte) (string, error) {
	invalid := func() (string, error) { return "", fmt.Errorf("invalid registry token response") }
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return invalid()
	}
	seen := map[string]bool{}
	values := map[string]string{}
	for decoder.More() {
		field, err := decoder.Token()
		if err != nil {
			return invalid()
		}
		key, ok := field.(string)
		if !ok || seen[strings.ToLower(key)] {
			return invalid()
		}
		seen[strings.ToLower(key)] = true
		var raw json.RawMessage
		if decoder.Decode(&raw) != nil {
			return invalid()
		}
		if strings.EqualFold(key, "token") || strings.EqualFold(key, "access_token") {
			if key != "token" && key != "access_token" {
				return invalid()
			}
			var token string
			if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &token) != nil || !validRegistryBearerToken(token) {
				return invalid()
			}
			values[key] = token
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || decoder.Decode(new(any)) != io.EOF {
		return invalid()
	}
	token := values["token"]
	if token == "" {
		token = values["access_token"]
	}
	if token == "" || values["token"] != "" && values["access_token"] != "" && values["token"] != values["access_token"] {
		return invalid()
	}
	return token, nil
}

func validRegistryBearerToken(token string) bool {
	if token == "" || len(token) > 32<<10 {
		return false
	}
	padding := false
	useful := 0
	for _, character := range token {
		if character == '=' {
			padding = true
			continue
		}
		allowed := character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || strings.ContainsRune("._~+/-", character)
		if padding || !allowed {
			return false
		}
		useful++
	}
	return useful > 0
}

// Parse quoted auth-params without splitting repository action commas inside
// scope values. Duplicated/unknown keys and malformed quoting fail closed.
func parseRegistryBearerChallenge(header string) (map[string]string, error) {
	invalid := func() (map[string]string, error) { return nil, fmt.Errorf("invalid registry bearer challenge") }
	if len(header) > 8192 || strings.ContainsAny(header, "\r\n") {
		return invalid()
	}
	scheme, rest, found := strings.Cut(strings.TrimSpace(header), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return invalid()
	}
	parameters := map[string]string{}
	for strings.TrimSpace(rest) != "" {
		rest = strings.TrimSpace(rest)
		equal := strings.IndexByte(rest, '=')
		if equal < 1 {
			return invalid()
		}
		key := strings.ToLower(strings.TrimSpace(rest[:equal]))
		if key != "realm" && key != "service" && key != "scope" {
			return invalid()
		}
		if _, exists := parameters[key]; exists {
			return invalid()
		}
		rest = strings.TrimSpace(rest[equal+1:])
		if rest == "" {
			return invalid()
		}
		var value string
		if rest[0] == '"' {
			end := 1
			for ; end < len(rest); end++ {
				if rest[end] == '\\' {
					end++
					continue
				}
				if rest[end] == '"' {
					break
				}
			}
			if end >= len(rest) {
				return invalid()
			}
			var decoded strings.Builder
			for index := 1; index < end; index++ {
				if rest[index] == '\\' {
					index++
				}
				if index >= end {
					return invalid()
				}
				decoded.WriteByte(rest[index])
			}
			value = decoded.String()
			rest = strings.TrimSpace(rest[end+1:])
		} else {
			end := strings.IndexByte(rest, ',')
			if end < 0 {
				end = len(rest)
			}
			value, rest = strings.TrimSpace(rest[:end]), strings.TrimSpace(rest[end:])
			if value == "" || strings.ContainsAny(value, " \t\"") {
				return invalid()
			}
		}
		for _, character := range value {
			if character < 32 || character >= 127 {
				return invalid()
			}
		}
		parameters[key] = value
		if rest != "" {
			if rest[0] != ',' {
				return invalid()
			}
			rest = strings.TrimSpace(rest[1:])
			if rest == "" {
				return invalid()
			}
		}
	}
	if parameters["realm"] == "" || parameters["service"] == "" || len(strings.Fields(parameters["scope"])) > 16 {
		return invalid()
	}
	return parameters, nil
}
