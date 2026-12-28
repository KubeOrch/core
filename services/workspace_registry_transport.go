package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
)

// Custom credential destinations are exact origins approved by an operator.
// An explicit origin may include local HTTP for disposable registry fixtures.
func registryOriginPolicy(raw string) (*url.URL, bool, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || u.RawPath != "" || (u.Path != "" && u.Path != "/") || strings.ContainsAny(raw, "\r\n\\") || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, false, ErrRegistryInvalid
	}
	u.Path = ""
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	for _, entry := range strings.Split(os.Getenv("REGISTRY_ALLOWED_ORIGINS"), ",") {
		a, e := url.Parse(strings.TrimSpace(entry))
		if e == nil && a.User == nil && a.RawQuery == "" && !a.ForceQuery && a.Fragment == "" && (a.Path == "" || a.Path == "/") && strings.ToLower(a.Scheme+"://"+a.Host) == origin {
			return u, true, nil
		}
	}
	return nil, false, ErrRegistryInvalid
}
func safeLegacyRegistryOrigin(kind models.RegistryType, raw string) string {
	switch kind {
	case models.RegistryTypeDockerHub:
		return "https://docker.io"
	case models.RegistryTypeGHCR:
		return "https://ghcr.io"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
func pinnedRegistryClient(ctx context.Context, target *url.URL, allowPrivate bool) (*http.Client, func(), error) {
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, target.Hostname())
	if err != nil || len(addresses) == 0 || len(addresses) > 32 {
		return nil, nil, ErrRegistryAuthentication
	}
	for _, addr := range addresses {
		ip := addr.IP
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || (!allowPrivate && (ip.IsPrivate() || ip.IsLoopback() || !ip.IsGlobalUnicast())) {
			return nil, nil, ErrRegistryAuthentication
		}
	}
	port := target.Port()
	if port == "" {
		port = "443"
		if target.Scheme == "http" {
			port = "80"
		}
	}
	expected := net.JoinHostPort(target.Hostname(), port)
	transport := &http.Transport{Proxy: nil, DisableCompression: true, DisableKeepAlives: true, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 8 * time.Second, MaxResponseHeaderBytes: 32 << 10, DialContext: func(dialCtx context.Context, network, address string) (net.Conn, error) {
		if address != expected {
			return nil, errors.New("registry destination rejected")
		}
		return dialCheckedRegistryAddresses(dialCtx, network, addresses, port)
	}}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return client, transport.CloseIdleConnections, nil
}

// All addresses were validated by the caller before any credentialed request.
// A dual-stack hostname may have an unreachable first address; retry only those
// checked answers under the original deadline, without resolving DNS again.
func dialCheckedRegistryAddresses(ctx context.Context, network string, addresses []net.IPAddr, port string) (net.Conn, error) {
	for _, address := range addresses {
		connection, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, net.JoinHostPort(address.IP.String(), port))
		if err == nil {
			return connection, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.New("registry connection failed")
}

// fixedRegistryClient chooses each provider destination before checking DNS.
// Challenges cannot alter those relationships.
type fixedRegistryClient struct{}

func (fixedRegistryClient) Do(req *http.Request) (*http.Response, error) {
	allowed := req.URL.Scheme == "https" && req.URL.User == nil && req.URL.Port() == "" && (req.URL.Host == "ghcr.io" || req.URL.Host == "registry-1.docker.io" || req.URL.Host == "auth.docker.io")
	if !allowed {
		return nil, ErrRegistryAuthentication
	}
	client, close, err := pinnedRegistryClient(req.Context(), req.URL, false)
	if err != nil {
		return nil, err
	}
	defer close()
	return client.Do(req)
}
func probeWorkspaceRegistry(ctx context.Context, row models.WorkspaceRegistry, values map[string]string) error {
	registry := &models.Registry{RegistryType: row.RegistryType, RegistryURL: row.RegistryURL, Credentials: models.RegistryCredentials{Username: values["username"], Password: values["password"]}}
	service := &RegistryService{httpClient: fixedRegistryClient{}}
	switch row.RegistryType {
	case models.RegistryTypeDockerHub:
		return service.testDockerHubConnection(ctx, registry)
	case models.RegistryTypeGHCR:
		return service.testGHCRConnection(ctx, registry)
	case models.RegistryTypeCustom:
		target, allow, err := registryOriginPolicy(row.RegistryURL)
		if err != nil {
			return err
		}
		client, close, err := pinnedRegistryClient(ctx, target, allow)
		if err != nil {
			return err
		}
		defer close()
		endpoint := *target
		endpoint.Path = "/v2/"
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return ErrRegistryAuthentication
		}
		// Reachability of an anonymously accessible endpoint cannot prove that
		// supplied credentials work. Require an authentication challenge first.
		anonymous, err := client.Do(request)
		if err != nil {
			return ErrRegistryAuthentication
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(anonymous.Body, 4096))
		_ = anonymous.Body.Close()
		if anonymous.StatusCode != http.StatusUnauthorized {
			return ErrRegistryAuthentication
		}
		request.SetBasicAuth(values["username"], values["password"])
		response, err := client.Do(request)
		if err != nil {
			return ErrRegistryAuthentication
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
		if err != nil || len(body) > 64<<10 || response.StatusCode != http.StatusOK {
			return ErrRegistryAuthentication
		}
		return nil
	default:
		return ErrRegistryInvalid
	}
}

var registryRepositoryPath = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)
var registryServerTag = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
var registryManifestDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// VerifyBuildManifest reads bytes from the registry after push. A mutable tag or
// client-reported digest can never substitute for this independently read digest.
func VerifyBuildManifest(ctx context.Context, credential RegistryBuildCredential, repository, serverTag string) (string, error) {
	if credential.RegistryID.IsZero() || credential.Revision < 1 || credential.Username == "" || credential.Password == "" || len(repository) > 255 || !registryRepositoryPath.MatchString(repository) || !registryServerTag.MatchString(serverTag) {
		return "", ErrRegistryInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var endpoint, realm, service string
	var client httpClient
	close := func() {}
	switch credential.Provider {
	case models.RegistryTypeDockerHub:
		if credential.Origin != "https://docker.io" {
			return "", ErrRegistryInvalid
		}
		endpoint = "https://registry-1.docker.io/v2/" + repository + "/manifests/" + serverTag
		realm = "https://auth.docker.io/token"
		service = "registry.docker.io"
		client = fixedRegistryClient{}
	case models.RegistryTypeGHCR:
		if credential.Origin != "https://ghcr.io" {
			return "", ErrRegistryInvalid
		}
		endpoint = "https://ghcr.io/v2/" + repository + "/manifests/" + serverTag
		realm = "https://ghcr.io/token"
		service = "ghcr.io"
		client = fixedRegistryClient{}
	case models.RegistryTypeCustom:
		target, allow, err := registryOriginPolicy(credential.Origin)
		if err != nil {
			return "", err
		}
		target.Path = "/v2/" + repository + "/manifests/" + serverTag
		c, cleanup, err := pinnedRegistryClient(ctx, target, allow)
		if err != nil {
			return "", err
		}
		client = c
		close = cleanup
		endpoint = target.String()
	default:
		return "", ErrRegistryInvalid
	}
	defer close()
	request := func(raw, bearer string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return nil, ErrRegistryAuthentication
		}
		req.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json, application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json")
		if bearer == "" {
			req.SetBasicAuth(credential.Username, credential.Password)
		} else {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := client.Do(req)
		if err != nil || resp == nil || resp.Body == nil {
			return nil, ErrRegistryAuthentication
		}
		return resp, nil
	}
	response, err := request(endpoint, "")
	if err != nil {
		return "", err
	}
	if response.StatusCode == http.StatusUnauthorized && realm != "" {
		challenge := ""
		for _, header := range response.Header.Values("WWW-Authenticate") {
			scheme, _, _ := strings.Cut(strings.TrimSpace(header), " ")
			if strings.EqualFold(scheme, "Bearer") {
				if challenge != "" {
					_ = response.Body.Close()
					return "", ErrRegistryAuthentication
				}
				challenge = header
			}
		}
		_ = response.Body.Close()
		params, err := parseRegistryBearerChallenge(challenge)
		expectedScope := "repository:" + repository + ":pull"
		if err != nil || params["realm"] != realm || params["service"] != service || params["scope"] != expectedScope {
			return "", ErrRegistryAuthentication
		}
		tokenURL, _ := url.Parse(realm)
		tokenURL.RawQuery = url.Values{"service": {service}, "scope": {expectedScope}, "client_id": {"kubeorch"}}.Encode()
		exchange, err := request(tokenURL.String(), "")
		if err != nil {
			return "", err
		}
		raw, readErr := io.ReadAll(io.LimitReader(exchange.Body, (64<<10)+1))
		_ = exchange.Body.Close()
		if readErr != nil || len(raw) > 64<<10 || exchange.StatusCode != http.StatusOK {
			return "", ErrRegistryAuthentication
		}
		token, err := parseRegistryTokenResponse(raw)
		if err != nil {
			return "", ErrRegistryAuthentication
		}
		response, err = request(endpoint, token)
		if err != nil {
			return "", err
		}
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 || response.StatusCode != http.StatusOK {
		return "", ErrRegistryAuthentication
	}
	if len(response.Header.Values("Content-Type")) != 1 || !validRegistryImageDocument(raw, response.Header.Get("Content-Type")) {
		return "", ErrRegistryAuthentication
	}
	hash := sha256.Sum256(raw)
	digest := "sha256:" + hex.EncodeToString(hash[:])
	reported := response.Header.Get("Docker-Content-Digest")
	if len(response.Header.Values("Docker-Content-Digest")) != 1 || !registryManifestDigest.MatchString(reported) || reported != digest {
		return "", ErrRegistryAuthentication
	}
	return digest, nil
}

func registryJSONObject(raw []byte) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, false
	}
	object := map[string]json.RawMessage{}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		name, ok := key.(string)
		if !ok {
			return nil, false
		}
		if _, duplicate := object[name]; duplicate {
			return nil, false
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, false
		}
		object[name] = value
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		return nil, false
	}
	_, err = decoder.Token()
	return object, err == io.EOF
}
func registryDescriptor(raw []byte, mediaTypes map[string]bool) bool {
	descriptor, ok := registryJSONObject(raw)
	if !ok {
		return false
	}
	var mediaType, digest string
	var size int64
	if json.Unmarshal(descriptor["mediaType"], &mediaType) != nil || !mediaTypes[mediaType] || json.Unmarshal(descriptor["digest"], &digest) != nil || !registryManifestDigest.MatchString(digest) || json.Unmarshal(descriptor["size"], &size) != nil || size <= 0 {
		return false
	}
	return true
}
func registryDescriptors(raw []byte, min, max int, mediaTypes map[string]bool) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return false
	}
	var descriptors []json.RawMessage
	if json.Unmarshal(trimmed, &descriptors) != nil || len(descriptors) < min || len(descriptors) > max {
		return false
	}
	for _, descriptor := range descriptors {
		if !registryDescriptor(descriptor, mediaTypes) {
			return false
		}
	}
	return true
}

// Image document shape must support an actual OCI/Docker pull, not merely hash
// an arbitrary object. Unknown extension metadata is opaque and never returned.
func validRegistryImageDocument(raw []byte, contentType string) bool {
	document, ok := registryJSONObject(raw)
	if !ok {
		return false
	}
	var schemaVersion int
	var mediaType string
	if json.Unmarshal(document["schemaVersion"], &schemaVersion) != nil || schemaVersion != 2 || json.Unmarshal(document["mediaType"], &mediaType) != nil {
		return false
	}
	headerType, _, err := mime.ParseMediaType(contentType)
	if err != nil || headerType != mediaType {
		return false
	}
	imageTypes := map[string]bool{"application/vnd.oci.image.manifest.v1+json": true, "application/vnd.docker.distribution.manifest.v2+json": true}
	indexTypes := map[string]bool{"application/vnd.oci.image.index.v1+json": true, "application/vnd.docker.distribution.manifest.list.v2+json": true}
	if imageTypes[mediaType] {
		configTypes := map[string]bool{"application/vnd.oci.image.config.v1+json": true, "application/vnd.docker.container.image.v1+json": true}
		layerTypes := map[string]bool{"application/vnd.oci.image.layer.v1.tar": true, "application/vnd.oci.image.layer.v1.tar+gzip": true, "application/vnd.oci.image.layer.v1.tar+zstd": true, "application/vnd.docker.image.rootfs.diff.tar.gzip": true}
		return registryDescriptor(document["config"], configTypes) && registryDescriptors(document["layers"], 0, 256, layerTypes)
	}
	if indexTypes[mediaType] {
		for typ := range indexTypes {
			imageTypes[typ] = true
		}
		return registryDescriptors(document["manifests"], 1, 128, imageTypes)
	}
	return false
}
