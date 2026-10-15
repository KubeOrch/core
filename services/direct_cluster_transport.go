package services

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/apimachinery/pkg/util/validation"
)

// These errors deliberately exclude upstream URLs, TLS errors, response bodies
// and credentials. Callers may safely map them to finite API problem types.
var ErrDirectClusterTransportInvalid = errors.New("invalid direct cluster connection")
var ErrDirectClusterTransportUnavailable = errors.New("direct cluster inventory unavailable")
var ErrDirectClusterOriginDenied = errors.New("direct cluster origin is not approved")

const directClusterResponseLimit = 2 << 20
const directClusterObjectLimit = 128
const directClusterReadTimeout = 10 * time.Second

var directClusterOpaqueIdentity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
var directClusterBearer = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

// DirectClusterReader has no global client, cache, discovery, REST config or
// watcher. Ownership and current membership claims belong to its caller.
type DirectClusterReader struct{}

func NewDirectClusterReader() *DirectClusterReader { return &DirectClusterReader{} }

func directClusterOrigin(value string) (string, error) {
	if value == "" || len(value) > 256 || strings.TrimSpace(value) != value {
		return "", ErrDirectClusterTransportInvalid
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Host == "" || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", ErrDirectClusterTransportInvalid
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || ip.Zone() != "" || ip.Is4In6() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || (!ip.IsGlobalUnicast() && !ip.IsLoopback()) {
		return "", ErrDirectClusterTransportInvalid
	}
	// Explicitly deny metadata/reserved destinations even when an operator
	// accidentally adds one to the otherwise exact origin allowlist.
	if netip.MustParsePrefix("0.0.0.0/8").Contains(ip) || ip == netip.MustParseAddr("100.100.100.200") {
		return "", ErrDirectClusterTransportInvalid
	}
	host := ip.String()
	if ip.Is6() {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		n, parseErr := strconv.Atoi(port)
		if parseErr != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", ErrDirectClusterTransportInvalid
		}
		host += ":" + port
	}
	canonical := "https://" + host
	if canonical != value {
		return "", ErrDirectClusterTransportInvalid
	}
	return canonical, nil
}

func directClusterApprovedOrigins() (map[string]struct{}, bool) {
	raw := os.Getenv("DIRECT_CLUSTER_ALLOWED_ORIGINS")
	if raw == "" || len(raw) > 32768 {
		return nil, false
	}
	entries := strings.Split(raw, ",")
	if len(entries) > 128 {
		return nil, false
	}
	origins := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		origin, err := directClusterOrigin(strings.TrimSpace(entry))
		if err != nil {
			return nil, false
		}
		origins[origin] = struct{}{}
	}
	return origins, len(origins) > 0
}

// DirectClusterTransportConfigured checks the entire current operator policy.
// A missing or malformed entry fails the whole policy closed.
func DirectClusterTransportConfigured() bool {
	_, configured := directClusterApprovedOrigins()
	return configured
}

func directClusterTrust(caPEM string) (*x509.CertPool, error) {
	if caPEM == "" || len(caPEM) > 64<<10 {
		return nil, ErrDirectClusterTransportInvalid
	}
	pool := x509.NewCertPool()
	remaining := []byte(caPEM)
	certificates := 0
	for len(strings.TrimSpace(string(remaining))) > 0 {
		// pem.Decode accepts discarded text before a block. Inline CA input is
		// deliberately narrower and never accepts a local path or extra data.
		remaining = []byte(strings.TrimSpace(string(remaining)))
		if !strings.HasPrefix(string(remaining), "-----BEGIN CERTIFICATE-----") {
			return nil, ErrDirectClusterTransportInvalid
		}
		block, rest := pem.Decode(remaining)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, ErrDirectClusterTransportInvalid
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !certificate.IsCA {
			return nil, ErrDirectClusterTransportInvalid
		}
		pool.AddCert(certificate)
		certificates++
		if certificates > 16 {
			return nil, ErrDirectClusterTransportInvalid
		}
		remaining = rest
	}
	if certificates == 0 {
		return nil, ErrDirectClusterTransportInvalid
	}
	return pool, nil
}

// ValidateDirectClusterOrigin performs no network or filesystem access. The
// complete operator origin policy is checked afresh rather than cached.
func ValidateDirectClusterOrigin(endpoint string) (string, error) {
	origin, err := directClusterOrigin(endpoint)
	if err != nil {
		return "", err
	}
	origins, configured := directClusterApprovedOrigins()
	if _, approved := origins[origin]; !configured || !approved {
		return "", ErrDirectClusterOriginDenied
	}
	return origin, nil
}

// ValidateDirectClusterCredentials accepts only inline static bearer and CA
// data. Neither an auth-provider nor a local/default file is ever consulted.
func ValidateDirectClusterCredentials(endpoint, token, caPEM string) (string, error) {
	origin, err := ValidateDirectClusterOrigin(endpoint)
	if err != nil {
		return "", err
	}
	if len(token) < 1 || len(token) > 16384 || !directClusterBearer.MatchString(token) {
		return "", ErrDirectClusterTransportInvalid
	}
	if _, err := directClusterTrust(caPEM); err != nil {
		return "", err
	}
	return origin, nil
}

type directClusterKind struct{ groupVersion, resource, kind, path string }

func directClusterKinds(namespace string) []directClusterKind {
	return []directClusterKind{
		{"v1", "pods", "Pod", "/api/v1/namespaces/" + namespace + "/pods"},
		{"v1", "services", "Service", "/api/v1/namespaces/" + namespace + "/services"},
		{"apps/v1", "deployments", "Deployment", "/apis/apps/v1/namespaces/" + namespace + "/deployments"},
		{"batch/v1", "jobs", "Job", "/apis/batch/v1/namespaces/" + namespace + "/jobs"},
	}
}

// Read returns a complete, fresh, positive projection or no inventory. It never
// exposes a client capable of Kubernetes writes to another service.
func (r *DirectClusterReader) Read(ctx context.Context, workspace, environment, source primitive.ObjectID, namespace, endpoint, token, caPEM string) ([]models.ObservedResource, error) {
	if workspace.IsZero() || environment.IsZero() || source.IsZero() || len(validation.IsDNS1123Label(namespace)) != 0 {
		return nil, ErrDirectClusterTransportInvalid
	}
	origin, err := ValidateDirectClusterCredentials(endpoint, token, caPEM)
	if err != nil {
		return nil, err
	}
	trust, err := directClusterTrust(caPEM)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, directClusterReadTimeout)
	defer cancel()
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: -1}).DialContext,
		TLSClientConfig:        &tls.Config{RootCAs: trust, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    3 * time.Second,
		ResponseHeaderTimeout:  3 * time.Second,
		MaxResponseHeaderBytes: 32 << 10,
		DisableCompression:     true,
		DisableKeepAlives:      true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   directClusterReadTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	objects := []models.ObservedResource{}
	seen := map[string]bool{}
	observedAt := time.Now().UTC()
	for _, kind := range directClusterKinds(namespace) {
		if _, err := ValidateDirectClusterOrigin(origin); err != nil {
			return nil, err
		}
		items, readErr := directClusterReadList(ctx, client, origin, token, kind)
		if readErr != nil {
			return nil, ErrDirectClusterTransportUnavailable
		}
		for _, item := range items {
			object, projectErr := directClusterProject(item, kind, namespace, observedAt)
			if projectErr != nil {
				return nil, ErrDirectClusterTransportUnavailable
			}
			// Managed ownership labels are only an extra exclusion boundary.
			// They are never returned as inventory or used to grant access.
			if !observationManagedScopeAllowed(object, workspace, environment) {
				continue
			}
			object.Labels, object.Annotations = nil, nil
			id := directClusterResourceID(source, object)
			if seen[id] {
				return nil, ErrDirectClusterTransportUnavailable
			}
			seen[id] = true
			objects = append(objects, models.ObservedResource{ID: id, AgentObservedObject: object})
		}
	}
	if ctx.Err() != nil {
		return nil, ErrDirectClusterTransportUnavailable
	}
	if _, err := ValidateDirectClusterOrigin(origin); err != nil {
		return nil, err
	}
	sort.Slice(objects, func(i, j int) bool {
		a, b := objects[i], objects[j]
		return a.GroupVersion+"/"+a.Resource+"/"+a.Namespace+"/"+a.Name+"/"+a.UID < b.GroupVersion+"/"+b.Resource+"/"+b.Namespace+"/"+b.Name+"/"+b.UID
	})
	return objects, nil
}

func directClusterReadList(ctx context.Context, client *http.Client, origin, token string, kind directClusterKind) ([]directClusterObject, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+kind.path+"?limit=129", nil)
	if err != nil {
		return nil, ErrDirectClusterTransportUnavailable
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "KubeOrch-direct-observe/1")
	response, err := client.Do(request)
	if err != nil {
		return nil, ErrDirectClusterTransportUnavailable
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || response.ContentLength > directClusterResponseLimit {
		return nil, ErrDirectClusterTransportUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, directClusterResponseLimit+1))
	if err != nil || len(body) > directClusterResponseLimit || !directClusterUniqueJSON(body) {
		return nil, ErrDirectClusterTransportUnavailable
	}
	var list directClusterList
	if err = json.Unmarshal(body, &list); err != nil || list.Kind != kind.kind+"List" || list.APIVersion != kind.groupVersion || list.Metadata.Continue != "" || list.Items == nil || len(list.Items) > directClusterObjectLimit {
		return nil, ErrDirectClusterTransportUnavailable
	}
	return list.Items, nil
}

func directClusterResourceID(source primitive.ObjectID, object models.AgentObservedObject) string {
	digest := sha256.Sum256([]byte(source.Hex() + "\x00" + object.GroupVersion + "\x00" + object.Resource + "\x00" + object.Namespace + "\x00" + object.UID))
	return hex.EncodeToString(digest[:])
}
