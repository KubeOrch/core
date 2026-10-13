package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const (
	OpenCostProvider             = "opencost"
	openCostAllocationPath       = "/allocation/compute"
	openCostHealthPath           = "/installInfo"
	openCostMaxBodyBytes   int64 = 4 << 20
	openCostMaxWindow            = 7 * 24 * time.Hour
)

var (
	ErrOpenCostInvalidConfig   = errors.New("invalid OpenCost configuration")
	ErrOpenCostUnauthorized    = errors.New("OpenCost authorization failed")
	ErrOpenCostDisconnected    = errors.New("OpenCost is unavailable")
	ErrOpenCostUnsupported     = errors.New("OpenCost API is unsupported")
	ErrOpenCostInvalidWindow   = errors.New("invalid OpenCost query window")
	ErrOpenCostUnavailable     = errors.New("OpenCost data is unavailable")
	ErrOpenCostStale           = errors.New("OpenCost data is stale")
	ErrOpenCostCredentialStore = errors.New("OpenCost credentials are unavailable")
)

// OpenCostAdapterConfig controls the bounded provider client. A caller can
// inject an httptest client in tests; production uses a normal HTTP client.
type OpenCostAdapterConfig struct {
	Client       *http.Client
	Timeout      time.Duration
	MaxBodySize  int64
	MaxRetries   int
	RetryBackoff time.Duration
	Now          func() time.Time
	AllowedHosts []string
	AgentCosts   *AgentCostService
}

// OpenCostAdapter implements both IntegrationAdapter discovery and bounded
// allocation queries. It intentionally does not persist provider credentials.
type OpenCostAdapter struct {
	client       *http.Client
	timeout      time.Duration
	maxBodySize  int64
	maxRetries   int
	retryBackoff time.Duration
	now          func() time.Time
	allowedHosts map[string]bool
	agentCosts   *AgentCostService
}

func NewOpenCostAdapter(config ...OpenCostAdapterConfig) *OpenCostAdapter {
	c := OpenCostAdapterConfig{MaxRetries: 2}
	if len(config) > 0 {
		c = config[0]
	}
	if c.Client == nil {
		c.Client = &http.Client{}
	}
	if c.Timeout <= 0 {
		c.Timeout = 5 * time.Second
	}
	if c.MaxBodySize <= 0 || c.MaxBodySize > openCostMaxBodyBytes {
		c.MaxBodySize = openCostMaxBodyBytes
	}
	if c.MaxRetries < 0 || c.MaxRetries > 3 {
		c.MaxRetries = 2
	}
	if c.RetryBackoff <= 0 {
		c.RetryBackoff = 100 * time.Millisecond
	}
	if c.Now == nil {
		c.Now = func() time.Time { return time.Now().UTC() }
	}
	hosts := map[string]bool{}
	for _, host := range c.AllowedHosts {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			hosts[host] = true
		}
	}
	return &OpenCostAdapter{client: c.Client, timeout: c.Timeout, maxBodySize: c.MaxBodySize, maxRetries: c.MaxRetries, retryBackoff: c.RetryBackoff, now: c.Now, allowedHosts: hosts, agentCosts: c.AgentCosts}
}

func (a *OpenCostAdapter) Provider() string { return OpenCostProvider }

type OpenCostDiscovery struct {
	Status       models.IntegrationStatus
	Version      string
	Capabilities []string
	Source       string
}

// Check performs a safe health/version capability handshake. Provider states
// are returned as values so connection creation can retain useful state even
// when a configured endpoint is temporarily down.
func (a *OpenCostAdapter) Check(ctx context.Context, credentials map[string]string) (IntegrationCheckResult, error) {
	discovery, err := a.Detect(ctx, credentials)
	if err != nil {
		if errors.Is(err, ErrOpenCostInvalidConfig) {
			return IntegrationCheckResult{}, err
		}
		return IntegrationCheckResult{Status: statusForOpenCostError(err), Capabilities: []string{}}, nil
	}
	return IntegrationCheckResult{Status: discovery.Status, Capabilities: append([]string(nil), discovery.Capabilities...), Permissions: []string{"costs:read"}}, nil
}

func (a *OpenCostAdapter) Detect(ctx context.Context, credentials map[string]string) (OpenCostDiscovery, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*a.timeout)
	defer cancel()
	base, token, err := a.scopedCredentials(ctx, credentials)
	if err != nil {
		return OpenCostDiscovery{}, err
	}
	_, body, err := a.doJSON(ctx, base, token, http.MethodGet, openCostHealthPath, nil)
	if err != nil {
		return OpenCostDiscovery{}, err
	}
	status := models.IntegrationHealthy
	version := discoverVersion(body)
	capabilities := []string{}
	if version == "" {
		status = models.IntegrationDegraded
	} else if !supportedOpenCostVersion(version) {
		return OpenCostDiscovery{}, ErrOpenCostUnsupported
	}
	probe := url.Values{}
	now := a.now().UTC().Truncate(time.Minute)
	probe.Set("window", now.Add(-time.Hour).Format(time.RFC3339)+","+now.Format(time.RFC3339))
	probe.Set("accumulate", "true")
	probe.Set("aggregate", "namespace")
	_, allocationBody, probeErr := a.doJSON(ctx, base, token, http.MethodGet, openCostAllocationPath, probe)
	if probeErr != nil {
		return OpenCostDiscovery{}, probeErr
	}
	var allocationProbe struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if json.Unmarshal(allocationBody, &allocationProbe) != nil || allocationProbe.Data == nil {
		return OpenCostDiscovery{}, ErrOpenCostUnsupported
	}
	capabilities = append(capabilities, "cost.allocation", "cost.labels")
	return OpenCostDiscovery{Status: status, Version: version, Capabilities: capabilities, Source: base.Hostname()}, nil
}

func supportedOpenCostVersion(version string) bool {
	return len(version) <= 80 && supportedOpenCostVersionPattern.MatchString(strings.TrimSpace(version))
}

var supportedOpenCostVersionPattern = regexp.MustCompile(`^v?1\.[0-9]+\.[0-9]+(?:[-+][A-Za-z0-9.-]+)?$`)

type OpenCostQuery struct {
	Start           time.Time
	End             time.Time
	WorkspaceID     string
	ApplicationID   string
	EnvironmentID   string
	GroupBy         []string
	Limit           int
	IncludeSevenDay bool
}

// Query fetches one bounded allocation window and optionally compares it to
// the equivalent window seven days earlier. Every returned response retains the
// exact current source query window for reconciliation.
func (a *OpenCostAdapter) Query(ctx context.Context, credentials map[string]string, query OpenCostQuery) (models.OpenCostCostResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*a.timeout)
	defer cancel()
	window, err := normalizeOpenCostWindow(query.Start, query.End)
	if err != nil {
		return models.OpenCostCostResponse{}, err
	}
	if query.Limit < 0 || query.Limit > 1000 {
		return models.OpenCostCostResponse{}, fmt.Errorf("%w: limit must be between 0 and 1000", ErrOpenCostInvalidWindow)
	}
	if query.Limit == 0 {
		query.Limit = 1000
	}
	if window.End.After(a.now().Add(time.Minute)) {
		return models.OpenCostCostResponse{}, ErrOpenCostInvalidWindow
	}
	if len(query.GroupBy) > 8 {
		return models.OpenCostCostResponse{}, fmt.Errorf("%w: too many dimensions", ErrOpenCostInvalidWindow)
	}
	base, token, err := a.scopedCredentials(ctx, credentials)
	if err != nil {
		return models.OpenCostCostResponse{}, err
	}
	query.WorkspaceID = strings.TrimSpace(query.WorkspaceID)
	if query.WorkspaceID == "" {
		return models.OpenCostCostResponse{}, fmt.Errorf("%w: workspace is required", ErrOpenCostInvalidWindow)
	}
	if query.ApplicationID != "" && query.EnvironmentID == "" {
		return models.OpenCostCostResponse{}, fmt.Errorf("%w: application requires an environment", ErrOpenCostInvalidWindow)
	}
	for _, dimension := range query.GroupBy {
		if !validOpenCostDimension(dimension) {
			return models.OpenCostCostResponse{}, fmt.Errorf("%w: unsupported dimension", ErrOpenCostInvalidWindow)
		}
	}
	currency := strings.ToUpper(strings.TrimSpace(credentials["currency"]))
	if len(currency) != 3 || strings.IndexFunc(currency, func(r rune) bool { return r < 'A' || r > 'Z' }) >= 0 {
		return models.OpenCostCostResponse{}, fmt.Errorf("%w: explicit three-letter currency is required", ErrOpenCostInvalidConfig)
	}
	discovery, err := a.Detect(ctx, credentials)
	if err != nil {
		return models.OpenCostCostResponse{}, err
	}
	current, err := a.queryWindow(ctx, base, token, currency, window, query)
	if err != nil {
		return models.OpenCostCostResponse{}, err
	}
	current.Source.Version = discovery.Version
	if len(query.GroupBy) > 0 {
		current.Items = aggregateCostDimensions(current.Items, query.GroupBy)
		current.Summary.AllocationCount = len(current.Items)
	}
	if query.Limit > 0 && len(current.Items) > query.Limit {
		return models.OpenCostCostResponse{}, fmt.Errorf("%w: result exceeds the allocation limit", ErrOpenCostUnavailable)
	}
	current.Source.AttributionDimensions = append([]string(nil), query.GroupBy...)
	if len(current.Source.AttributionDimensions) == 0 {
		current.Source.AttributionDimensions = []string{"workspace", "application", "environment", "component", "release"}
	}
	if query.IncludeSevenDay {
		previous := OpenCostQuery{Start: window.Start.Add(-7 * 24 * time.Hour), End: window.End.Add(-7 * 24 * time.Hour), WorkspaceID: query.WorkspaceID, ApplicationID: query.ApplicationID, EnvironmentID: query.EnvironmentID, GroupBy: query.GroupBy, Limit: query.Limit}
		prior, priorErr := a.queryWindow(ctx, base, token, currency, OpenCostQueryWindow{Start: previous.Start, End: previous.End}, previous)
		if priorErr != nil {
			current.SevenDay = &models.CostComparison{Status: statusForCostError(priorErr), Currency: current.Currency, CurrentWindow: window, PreviousWindow: OpenCostQueryWindow{Start: previous.Start, End: previous.End}}
			if current.Status == models.CostAvailable || current.Status == models.CostStale {
				current.SevenDay.CurrentCost = &current.Summary.TotalCost
			}
		} else {
			comparison := models.CostComparison{Status: prior.Status, Currency: current.Currency}
			if current.Currency != prior.Currency {
				prior.Status = models.CostUnavailable
				comparison.Status = models.CostUnavailable
			}
			if current.Status == models.CostAvailable && prior.Status == models.CostAvailable {
				comparison = compareCosts(current.Summary.TotalCost, prior.Summary.TotalCost, current.Currency)
			} else {
				if current.Status != models.CostAvailable {
					comparison.Status = current.Status
				}
				if current.Status == models.CostAvailable || current.Status == models.CostStale {
					comparison.CurrentCost = &current.Summary.TotalCost
				}
				if prior.Status == models.CostAvailable || prior.Status == models.CostStale {
					comparison.PreviousCost = &prior.Summary.TotalCost
				}
			}
			comparison.CurrentWindow = window
			comparison.PreviousWindow = OpenCostQueryWindow{Start: previous.Start, End: previous.End}
			current.SevenDay = &comparison
		}
	}
	return current, nil
}

type OpenCostQueryWindow = models.OpenCostQueryWindow

func (a *OpenCostAdapter) queryWindow(ctx context.Context, base *url.URL, token, currency string, window OpenCostQueryWindow, query OpenCostQuery) (models.OpenCostCostResponse, error) {
	values := url.Values{}
	values.Set("window", window.Start.UTC().Format(time.RFC3339)+","+window.End.UTC().Format(time.RFC3339))
	values.Set("accumulate", "true")
	// Preserve labels on the allocation properties by querying at container
	// granularity. Aggregation is performed locally after workspace isolation.
	values.Set("aggregate", "container")
	response, body, err := a.doJSON(ctx, base, token, http.MethodGet, openCostAllocationPath, values)
	if err != nil {
		return models.OpenCostCostResponse{}, err
	}
	if response.StatusCode == http.StatusNoContent {
		return models.OpenCostCostResponse{}, ErrOpenCostUnavailable
	}
	result, err := parseScopedAllocationResponse(body, query, currency, window, a.now())
	if err != nil {
		return models.OpenCostCostResponse{}, err
	}
	result.Source.QueryParameters = map[string]string{"window": values.Get("window"), "accumulate": "true", "aggregate": "container"}
	return result, nil
}

func (a *OpenCostAdapter) doJSON(ctx context.Context, base *url.URL, token, method, path string, values url.Values) (*http.Response, []byte, error) {
	if base.Scheme == "agent" {
		if a.agentCosts == nil || method != http.MethodGet {
			return nil, nil, ErrOpenCostInvalidConfig
		}
		req := models.AgentCostRequest{}
		switch path {
		case openCostHealthPath:
			req.Operation = "installInfo"
			if len(values) > 0 {
				return nil, nil, ErrOpenCostInvalidConfig
			}
		case openCostAllocationPath:
			req.Operation = "allocation"
			parts := strings.Split(values.Get("window"), ",")
			if len(parts) != 2 || len(values) != 3 || values.Get("accumulate") != "true" {
				return nil, nil, ErrOpenCostInvalidWindow
			}
			var err error
			req.Start, err = time.Parse(time.RFC3339, parts[0])
			if err != nil {
				return nil, nil, ErrOpenCostInvalidWindow
			}
			req.End, err = time.Parse(time.RFC3339, parts[1])
			if err != nil {
				return nil, nil, ErrOpenCostInvalidWindow
			}
			req.Aggregate = values.Get("aggregate")
		default:
			return nil, nil, ErrOpenCostInvalidConfig
		}
		return a.agentCosts.Request(ctx, req)
	}
	requestURL := *base
	requestURL.Path = strings.TrimRight(base.Path, "/") + path
	requestURL.RawQuery = values.Encode()
	attempts := a.maxRetries + 1
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		requestCtx, cancel := context.WithTimeout(ctx, a.timeout)
		req, err := http.NewRequestWithContext(requestCtx, method, requestURL.String(), nil)
		if err != nil {
			cancel()
			return nil, nil, err
		}
		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		client := *a.client
		client.CheckRedirect = func(next *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}
		response, requestErr := client.Do(req)
		if requestErr != nil {
			cancel()
			lastErr = requestErr
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			if attempt+1 < attempts {
				if !sleepWithContext(ctx, a.retryBackoff, attempt) {
					return nil, nil, ctx.Err()
				}
				continue
			}
			return nil, nil, ErrOpenCostDisconnected
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, a.maxBodySize+1))
		response.Body.Close()
		cancel()
		if readErr != nil {
			return nil, nil, fmt.Errorf("%w: response read failed", ErrOpenCostDisconnected)
		}
		if int64(len(body)) > a.maxBodySize {
			return nil, nil, fmt.Errorf("%w: response too large", ErrOpenCostUnavailable)
		}
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			return response, nil, ErrOpenCostUnauthorized
		}
		if response.StatusCode >= 500 {
			lastErr = fmt.Errorf("OpenCost returned HTTP %d", response.StatusCode)
			if attempt+1 < attempts {
				if !sleepWithContext(ctx, a.retryBackoff, attempt) {
					return nil, nil, ctx.Err()
				}
				continue
			}
			return response, nil, fmt.Errorf("%w: %v", ErrOpenCostDisconnected, lastErr)
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			if response.StatusCode == http.StatusNotFound {
				return response, body, ErrOpenCostUnsupported
			}
			return response, body, fmt.Errorf("%w: HTTP %d", ErrOpenCostUnavailable, response.StatusCode)
		}
		return response, body, nil
	}
	return nil, nil, fmt.Errorf("%w: request failed", ErrOpenCostDisconnected)
}

func sleepWithContext(ctx context.Context, delay time.Duration, attempt int) bool {
	delay *= time.Duration(1 << attempt)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (a *OpenCostAdapter) credentials(credentials map[string]string) (*url.URL, string, error) {
	baseValue := strings.TrimSpace(firstCredential(credentials, "baseUrl", "baseURL", "url", "endpoint"))
	if baseValue == "" {
		return nil, "", fmt.Errorf("%w: base URL is required", ErrOpenCostInvalidConfig)
	}
	base, err := url.Parse(baseValue)
	if err != nil || base.Host == "" || base.User != nil || base.Scheme != "https" {
		return nil, "", fmt.Errorf("%w: base URL must be an HTTPS origin", ErrOpenCostInvalidConfig)
	}
	if base.RawQuery != "" || base.Fragment != "" {
		return nil, "", fmt.Errorf("%w: base URL cannot contain query or fragment", ErrOpenCostInvalidConfig)
	}
	if !a.allowedHosts[strings.ToLower(base.Hostname())] && !a.allowedHosts[strings.ToLower(base.Host)] {
		return nil, "", fmt.Errorf("%w: host is not in the configured OpenCost egress allowlist", ErrOpenCostInvalidConfig)
	}
	if ip := net.ParseIP(base.Hostname()); ip != nil && (ip.IsUnspecified() || ip.IsMulticast()) {
		return nil, "", ErrOpenCostInvalidConfig
	}
	token := strings.TrimSpace(firstCredential(credentials, "token", "apiToken", "apiKey", "bearerToken"))
	if strings.ContainsAny(token, "\r\n") {
		return nil, "", ErrOpenCostInvalidConfig
	}
	return base, token, nil
}

func (a *OpenCostAdapter) scopedCredentials(ctx context.Context, credentials map[string]string) (*url.URL, string, error) {
	if scope, ok := ctx.Value(agentCostScopeKey{}).(agentCostScope); ok {
		if a.agentCosts == nil || len(credentials) != 1 || !validCostCurrency(credentials["currency"]) || scope.registration.IsZero() {
			return nil, "", ErrOpenCostInvalidConfig
		}
		return &url.URL{Scheme: "agent", Host: "private-opencost"}, "", nil
	}
	return a.credentials(credentials)
}

func validOpenCostDimension(value string) bool {
	switch value {
	case "workspace", "application", "environment", "component", "release":
		return true
	default:
		return false
	}
}

func firstCredential(credentials map[string]string, keys ...string) string {
	for _, key := range keys {
		if value := credentials[key]; value != "" {
			return value
		}
	}
	return ""
}

func normalizeOpenCostWindow(start, end time.Time) (OpenCostQueryWindow, error) {
	if start.IsZero() || end.IsZero() || !end.After(start) || end.Sub(start) > openCostMaxWindow {
		return OpenCostQueryWindow{}, fmt.Errorf("%w: window must be positive and at most seven days", ErrOpenCostInvalidWindow)
	}
	return OpenCostQueryWindow{Start: start.UTC(), End: end.UTC()}, nil
}

func discoverVersion(body []byte) string {
	var value any
	if json.Unmarshal(body, &value) != nil {
		return ""
	}
	var walk func(any) string
	walk = func(candidate any) string {
		switch item := candidate.(type) {
		case map[string]any:
			for _, key := range []string{"version", "opencostVersion", "openCostVersion"} {
				if version, ok := item[key].(string); ok && strings.TrimSpace(version) != "" {
					return strings.TrimSpace(version)
				}
			}
			for _, child := range item {
				if version := walk(child); version != "" {
					return version
				}
			}
		case []any:
			for _, child := range item {
				if version := walk(child); version != "" {
					return version
				}
			}
		}
		return ""
	}
	return walk(value)
}

func parseAllocationResponse(body []byte, workspaceID, configuredCurrency string, window OpenCostQueryWindow, retrieved time.Time) (models.OpenCostCostResponse, error) {
	return parseScopedAllocationResponse(body, OpenCostQuery{WorkspaceID: workspaceID}, configuredCurrency, window, retrieved)
}

func parseScopedAllocationResponse(body []byte, query OpenCostQuery, configuredCurrency string, window OpenCostQueryWindow, retrieved time.Time) (models.OpenCostCostResponse, error) {
	workspaceID := query.WorkspaceID
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return models.OpenCostCostResponse{}, fmt.Errorf("%w: invalid allocation JSON", ErrOpenCostUnavailable)
	}
	if code, ok := jsonNumber(envelope["code"]); ok && code >= 400 {
		return models.OpenCostCostResponse{}, fmt.Errorf("%w: provider code %.0f", ErrOpenCostUnavailable, code)
	}
	data := envelope["data"]
	if len(data) == 0 {
		return models.OpenCostCostResponse{}, fmt.Errorf("%w: allocation data missing", ErrOpenCostUnavailable)
	}
	currency := jsonString(envelope["currency"])
	if currency == "" {
		currency = configuredCurrency
	}
	if len(currency) != 3 || strings.IndexFunc(currency, func(r rune) bool { return r < 'A' || r > 'Z' }) >= 0 {
		return models.OpenCostCostResponse{}, ErrOpenCostUnavailable
	}
	allocations := []rawAllocation{}
	var list []map[string]json.RawMessage
	if json.Unmarshal(data, &list) == nil {
		for _, item := range list {
			for name, raw := range item {
				var allocation map[string]json.RawMessage
				if json.Unmarshal(raw, &allocation) == nil {
					allocations = append(allocations, rawAllocation{Name: name, Data: allocation})
				}
			}
		}
	} else {
		var object map[string]json.RawMessage
		if json.Unmarshal(data, &object) != nil {
			return models.OpenCostCostResponse{}, fmt.Errorf("%w: allocation data has unsupported shape", ErrOpenCostUnavailable)
		}
		if nested := object["allocations"]; len(nested) > 0 && json.Unmarshal(nested, &list) == nil {
			for _, item := range list {
				for name, raw := range item {
					var allocation map[string]json.RawMessage
					if json.Unmarshal(raw, &allocation) == nil {
						allocations = append(allocations, rawAllocation{Name: name, Data: allocation})
					}
				}
			}
		} else {
			for name, raw := range object {
				var allocation map[string]json.RawMessage
				if json.Unmarshal(raw, &allocation) == nil {
					allocations = append(allocations, rawAllocation{Name: name, Data: allocation})
				}
			}
		}
	}
	itemsByKey := map[string]models.CostAllocation{}
	unmapped := false
	stale := false
	for _, raw := range allocations {
		if err := rejectCanonicalAliasConflicts(raw); err != nil {
			return models.OpenCostCostResponse{}, err
		}
		item := parseRawAllocation(raw, currency)
		if query.EnvironmentID != "" {
			canonicalWorkspace := canonicalAllocationWorkspace(raw)
			if canonicalWorkspace == "" {
				unmapped = true
				continue
			}
			if canonicalWorkspace != workspaceID {
				continue
			}
			item.Attribution.WorkspaceID = canonicalWorkspace
		}
		if workspaceID != "" && item.Attribution.WorkspaceID != "" && item.Attribution.WorkspaceID != workspaceID {
			continue
		}
		// Unattributed records cannot be proven to belong to this workspace,
		// so they never contribute amounts to its cost response.
		if workspaceID != "" && item.Attribution.WorkspaceID == "" {
			unmapped = true
			continue
		}
		if query.EnvironmentID != "" {
			application, environment := canonicalAllocationScope(raw)
			if environment == "" || query.ApplicationID != "" && application == "" {
				unmapped = true
				continue
			}
			if environment != query.EnvironmentID || query.ApplicationID != "" && application != query.ApplicationID {
				continue
			}
			if application != "" {
				item.Attribution.Application = application
			}
			item.Attribution.Environment = environment
		}
		if _, hasCost := firstNumberOK(raw.Data, "totalCost", "cost"); !hasCost {
			return models.OpenCostCostResponse{}, fmt.Errorf("%w: allocation cost missing", ErrOpenCostUnavailable)
		}
		if endRaw := jsonString(raw.Data["end"]); endRaw != "" {
			if end, parseErr := time.Parse(time.RFC3339, endRaw); parseErr == nil && end.Before(window.End.Add(-10*time.Minute)) {
				stale = true
			}
		}
		key := allocationKey(item.Attribution)
		if prior, exists := itemsByKey[key]; exists {
			prior.Cost += item.Cost
			prior.Efficiency = mergeEfficiency(prior.Efficiency, item.Efficiency)
			itemsByKey[key] = prior
		} else {
			itemsByKey[key] = item
		}
	}
	items := make([]models.CostAllocation, 0, len(itemsByKey))
	for _, item := range itemsByKey {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return allocationKey(items[i].Attribution) < allocationKey(items[j].Attribution) })
	total := 0.0
	summaryEfficiency := models.CostEfficiency{Status: models.CostUnavailable}
	for _, item := range items {
		total += item.Cost
		summaryEfficiency = mergeEfficiency(summaryEfficiency, item.Efficiency)
	}
	status := models.CostAvailable
	if len(items) == 0 {
		status = models.CostUnavailable
		if unmapped {
			status = models.CostUnmapped
		}
	} else if stale {
		status = models.CostStale
	}
	return models.OpenCostCostResponse{Status: status, Currency: currency, Source: models.OpenCostSource{Provider: OpenCostProvider, Version: jsonString(envelope["version"]), QueryPath: openCostAllocationPath, QueryWindow: window, RetrievedAt: retrieved.UTC()}, Items: items, Summary: models.CostSummary{Status: status, TotalCost: total, Currency: currency, AllocationCount: len(items), Efficiency: summaryEfficiency}}, nil
}

type rawAllocation struct {
	Name string
	Data map[string]json.RawMessage
}

func canonicalAllocationScope(raw rawAllocation) (string, string) {
	var properties struct {
		Labels map[string]string `json:"labels"`
	}
	if json.Unmarshal(raw.Data["properties"], &properties) != nil {
		return "", ""
	}
	return firstProperty(properties.Labels, "kubeorch.io/application-id", "kubeorch_io_application_id"), firstProperty(properties.Labels, "kubeorch.io/environment-id", "kubeorch_io_environment_id")
}

func canonicalAllocationWorkspace(raw rawAllocation) string {
	var properties struct {
		Labels map[string]string `json:"labels"`
	}
	if json.Unmarshal(raw.Data["properties"], &properties) != nil {
		return ""
	}
	return firstProperty(properties.Labels, "kubeorch.io/workspace-id", "kubeorch_io_workspace_id")
}

func rejectCanonicalAliasConflicts(raw rawAllocation) error {
	var properties struct {
		Labels map[string]string `json:"labels"`
	}
	if json.Unmarshal(raw.Data["properties"], &properties) != nil {
		return nil
	}
	for _, suffix := range []string{"workspace-id", "application-id", "environment-id", "component", "release"} {
		canonical, hasCanonical := properties.Labels["kubeorch.io/"+suffix]
		sanitized, hasSanitized := properties.Labels["kubeorch_io_"+strings.ReplaceAll(suffix, "-", "_")]
		if hasCanonical && hasSanitized && canonical != sanitized {
			return fmt.Errorf("%w: conflicting canonical attribution labels", ErrOpenCostUnavailable)
		}
	}
	return nil
}

func parseRawAllocation(raw rawAllocation, currency string) models.CostAllocation {
	properties := map[string]string{}
	if rawProperties := raw.Data["properties"]; len(rawProperties) > 0 {
		var value map[string]any
		if json.Unmarshal(rawProperties, &value) == nil {
			for key, item := range value {
				if text, ok := item.(string); ok {
					properties[strings.ToLower(key)] = strings.TrimSpace(text)
				}
				if key == "labels" {
					if labels, ok := item.(map[string]any); ok {
						for label, labelValue := range labels {
							if text, ok := labelValue.(string); ok {
								properties[strings.ToLower(label)] = strings.TrimSpace(text)
							}
						}
					}
				}
			}
		}
	}
	attribution := models.CostAttribution{Status: models.CostAvailable, WorkspaceID: firstProperty(properties, "kubeorch.io/workspace-id", "kubeorch_io_workspace_id", "kubeorch.io/workspace", "workspace_id", "workspace"), Application: firstProperty(properties, "kubeorch.io/application-id", "kubeorch_io_application_id", "kubeorch.io/application", "application", "app", "app.kubernetes.io/name"), Environment: firstProperty(properties, "kubeorch.io/environment-id", "kubeorch_io_environment_id", "kubeorch.io/environment", "environment", "env", "namespace"), Component: firstProperty(properties, "kubeorch.io/component", "kubeorch_io_component", "component", "app.kubernetes.io/component", "workload", "controller"), Release: firstProperty(properties, "kubeorch.io/release", "kubeorch_io_release", "release", "app.kubernetes.io/version", "version")}
	if attribution.Application == "" || attribution.Environment == "" {
		attribution.Status = models.CostUnmapped
		attribution.UnmappedKeys = []string{}
		for key := range properties {
			attribution.UnmappedKeys = append(attribution.UnmappedKeys, key)
		}
		sort.Strings(attribution.UnmappedKeys)
	}
	total := firstNumber(raw.Data, "totalCost", "cost")
	efficiency := models.CostEfficiency{Status: models.CostUnavailable}
	if value, ok := firstNumberOK(raw.Data, "totalEfficiency", "efficiency"); ok {
		efficiency.Status = models.CostAvailable
		efficiency.TotalEfficiency = &value
	}
	if value, ok := firstNumberOK(raw.Data, "cpuEfficiency"); ok {
		efficiency.Status = models.CostAvailable
		efficiency.CPUEfficiency = &value
	}
	if value, ok := firstNumberOK(raw.Data, "ramEfficiency"); ok {
		efficiency.Status = models.CostAvailable
		efficiency.RAMEfficiency = &value
	}
	if value, ok := firstNumberOK(raw.Data, "requestCost"); ok {
		efficiency.RequestCost = &value
	}
	if value, ok := firstNumberOK(raw.Data, "usageCost"); ok {
		efficiency.UsageCost = &value
	}
	if request, ok := firstNumberOK(raw.Data, "cpuCoreRequestAverage"); ok {
		if usage, ok := firstNumberOK(raw.Data, "cpuCoreUsageAverage"); ok && request > 0 {
			value := usage / request
			efficiency.CPUEfficiency = &value
			efficiency.Status = models.CostAvailable
			if cost, ok := firstNumberOK(raw.Data, "cpuCost"); ok && cost+firstNumber(raw.Data, "cpuCostAdjustment") > 0 {
				cost += firstNumber(raw.Data, "cpuCostAdjustment")
				efficiency.CPUCostWeight = cost
				efficiency.CPUWeightedEfficiency = cost * value
			}
		}
	}
	if request, ok := firstNumberOK(raw.Data, "ramByteRequestAverage"); ok {
		if usage, ok := firstNumberOK(raw.Data, "ramByteUsageAverage"); ok && request > 0 {
			value := usage / request
			efficiency.RAMEfficiency = &value
			efficiency.Status = models.CostAvailable
			if cost, ok := firstNumberOK(raw.Data, "ramCost"); ok && cost+firstNumber(raw.Data, "ramCostAdjustment") > 0 {
				cost += firstNumber(raw.Data, "ramCostAdjustment")
				efficiency.RAMCostWeight = cost
				efficiency.RAMWeightedEfficiency = cost * value
			}
		}
	}
	if efficiency.CPUCostWeight+efficiency.RAMCostWeight > 0 {
		value := (efficiency.CPUWeightedEfficiency + efficiency.RAMWeightedEfficiency) / (efficiency.CPUCostWeight + efficiency.RAMCostWeight)
		efficiency.TotalEfficiency = &value
	}
	return models.CostAllocation{Attribution: attribution, Cost: total, Currency: currency, Efficiency: efficiency}
}

func mergeEfficiency(left, right models.CostEfficiency) models.CostEfficiency {
	// Resource cost weights preserve OpenCost's CPU/RAM efficiency formula.
	// Ratios without weights remain available only on individual allocations.
	result := models.CostEfficiency{Status: models.CostUnavailable}
	add := func(a, b *float64) *float64 {
		if a == nil && b == nil {
			return nil
		}
		value := 0.0
		if a != nil {
			value += *a
		}
		if b != nil {
			value += *b
		}
		return &value
	}
	result.RequestCost = add(left.RequestCost, right.RequestCost)
	result.UsageCost = add(left.UsageCost, right.UsageCost)
	result.CPUCostWeight = left.CPUCostWeight + right.CPUCostWeight
	result.CPUWeightedEfficiency = left.CPUWeightedEfficiency + right.CPUWeightedEfficiency
	result.RAMCostWeight = left.RAMCostWeight + right.RAMCostWeight
	result.RAMWeightedEfficiency = left.RAMWeightedEfficiency + right.RAMWeightedEfficiency
	if result.CPUCostWeight > 0 {
		value := result.CPUWeightedEfficiency / result.CPUCostWeight
		result.CPUEfficiency = &value
		result.Status = models.CostAvailable
	}
	if result.RAMCostWeight > 0 {
		value := result.RAMWeightedEfficiency / result.RAMCostWeight
		result.RAMEfficiency = &value
		result.Status = models.CostAvailable
	}
	if result.CPUCostWeight+result.RAMCostWeight > 0 {
		value := (result.CPUWeightedEfficiency + result.RAMWeightedEfficiency) / (result.CPUCostWeight + result.RAMCostWeight)
		result.TotalEfficiency = &value
		result.Status = models.CostAvailable
	}
	if result.RequestCost != nil && result.UsageCost != nil && *result.RequestCost > 0 {
		value := *result.UsageCost / *result.RequestCost
		result.TotalEfficiency = &value
		result.Status = models.CostAvailable
	}
	return result
}

func aggregateCostDimensions(items []models.CostAllocation, dimensions []string) []models.CostAllocation {
	keep := map[string]bool{}
	for _, dimension := range dimensions {
		keep[dimension] = true
	}
	grouped := map[string]models.CostAllocation{}
	for _, item := range items {
		if !keep["application"] {
			item.Attribution.Application = ""
		}
		if !keep["environment"] {
			item.Attribution.Environment = ""
		}
		if !keep["component"] {
			item.Attribution.Component = ""
		}
		if !keep["release"] {
			item.Attribution.Release = ""
		}
		key := allocationKey(item.Attribution)
		if prior, ok := grouped[key]; ok {
			prior.Cost += item.Cost
			prior.Efficiency = mergeEfficiency(prior.Efficiency, item.Efficiency)
			grouped[key] = prior
		} else {
			grouped[key] = item
		}
	}
	result := make([]models.CostAllocation, 0, len(grouped))
	for _, item := range grouped {
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool {
		return allocationKey(result[i].Attribution) < allocationKey(result[j].Attribution)
	})
	return result
}

func firstProperty(properties map[string]string, keys ...string) string {
	for _, key := range keys {
		if value := properties[strings.ToLower(key)]; value != "" {
			return value
		}
		if value := properties[strings.NewReplacer("/", "_", ".", "_", "-", "_").Replace(strings.ToLower(key))]; value != "" {
			return value
		}
	}
	return ""
}

func allocationKey(value models.CostAttribution) string {
	return strings.Join([]string{string(value.Status), value.WorkspaceID, value.Application, value.Environment, value.Component, value.Release}, "\x00")
}

func efficiencyStatus(items []models.CostAllocation) models.CostDataStatus {
	for _, item := range items {
		if item.Efficiency.Status == models.CostAvailable {
			return models.CostAvailable
		}
	}
	return models.CostUnavailable
}

func compareCosts(current, previous float64, currency string) models.CostComparison {
	change := current - previous
	comparison := models.CostComparison{Status: models.CostAvailable, CurrentCost: &current, PreviousCost: &previous, Change: &change, Currency: currency}
	if previous != 0 {
		percent := change / math.Abs(previous) * 100
		comparison.ChangePercent = &percent
	}
	return comparison
}

func jsonString(raw json.RawMessage) string {
	var value string
	if len(raw) > 0 && json.Unmarshal(raw, &value) == nil {
		return strings.TrimSpace(value)
	}
	return ""
}

func jsonNumber(raw json.RawMessage) (float64, bool) {
	// JSON null unmarshals into a float64 without an error and leaves zero.
	// A pointer preserves the distinction between null and an observed zero;
	// decoding into a typed number also rejects strings, booleans and objects.
	var value *float64
	if len(raw) > 0 && json.Unmarshal(raw, &value) == nil && value != nil {
		return *value, true
	}
	return 0, false
}

func firstNumber(values map[string]json.RawMessage, keys ...string) float64 {
	value, _ := firstNumberOK(values, keys...)
	return value
}

func firstNumberOK(values map[string]json.RawMessage, keys ...string) (float64, bool) {
	for _, key := range keys {
		if value, ok := jsonNumber(values[key]); ok {
			return value, true
		}
	}
	return 0, false
}

func statusForOpenCostError(err error) models.IntegrationStatus {
	switch {
	case errors.Is(err, ErrOpenCostUnauthorized):
		return models.IntegrationUnauthorized
	case errors.Is(err, ErrOpenCostUnsupported):
		return models.IntegrationUnsupported
	case errors.Is(err, ErrOpenCostDisconnected), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return models.IntegrationDisconnected
	default:
		return models.IntegrationDegraded
	}
}

func statusForCostError(err error) models.CostDataStatus {
	switch {
	case errors.Is(err, ErrOpenCostUnauthorized):
		return models.CostUnauthorized
	case errors.Is(err, ErrOpenCostStale):
		return models.CostStale
	default:
		return models.CostUnavailable
	}
}

// OpenCostCostService resolves an encrypted IntegrationConnection and delegates
// the request to an adapter. Credentials are decrypted only in memory for the
// duration of the request and never included in the response.
type OpenCostCostService struct {
	connections IntegrationConnectionStore
	decryptor   CredentialDecryptor
	adapter     *OpenCostAdapter
}

func NewOpenCostCostService(connections IntegrationConnectionStore, decryptor CredentialDecryptor, adapter *OpenCostAdapter) *OpenCostCostService {
	if adapter == nil {
		adapter = NewOpenCostAdapter()
	}
	return &OpenCostCostService{connections: connections, decryptor: decryptor, adapter: adapter}
}

func (s *OpenCostCostService) Query(ctx context.Context, workspaceID, integrationID primitive.ObjectID, query OpenCostQuery) (models.OpenCostCostResponse, error) {
	connection, err := s.connections.Find(ctx, workspaceID, integrationID)
	if err != nil {
		return models.OpenCostCostResponse{}, err
	}
	if connection.Provider != OpenCostProvider {
		return models.OpenCostCostResponse{}, ErrOpenCostUnsupported
	}
	if connection.RevokedAt != nil {
		return models.OpenCostCostResponse{}, ErrIntegrationRevoked
	}
	if s.decryptor == nil || connection.EncryptedCredentials == "" {
		return models.OpenCostCostResponse{}, ErrOpenCostCredentialStore
	}
	credentials, err := s.decryptor.Decrypt(connection.EncryptedCredentials)
	if err != nil {
		return models.OpenCostCostResponse{}, ErrOpenCostCredentialStore
	}
	query.WorkspaceID = workspaceID.Hex()
	if connection.Transport == "agent" {
		if connection.EnvironmentID.IsZero() || connection.AgentRegistrationID.IsZero() || (query.EnvironmentID != "" && query.EnvironmentID != connection.EnvironmentID.Hex()) {
			return models.OpenCostCostResponse{}, ErrOpenCostInvalidConfig
		}
		query.EnvironmentID = connection.EnvironmentID.Hex()
		ctx = agentCostConnectionContext(ctx, connection)
	}
	result, err := s.adapter.Query(ctx, credentials, query)
	if liveErr := s.validateLive(ctx, connection); liveErr != nil {
		return models.OpenCostCostResponse{}, liveErr
	}
	return result, err
}

func (s *OpenCostCostService) Detect(ctx context.Context, workspaceID, integrationID primitive.ObjectID) (models.OpenCostDiscoveryResponse, error) {
	connection, err := s.connections.Find(ctx, workspaceID, integrationID)
	if err != nil {
		return models.OpenCostDiscoveryResponse{}, err
	}
	if connection.Provider != OpenCostProvider {
		return models.OpenCostDiscoveryResponse{}, ErrOpenCostUnsupported
	}
	if connection.RevokedAt != nil {
		return models.OpenCostDiscoveryResponse{}, ErrIntegrationRevoked
	}
	if s.decryptor == nil || connection.EncryptedCredentials == "" {
		return models.OpenCostDiscoveryResponse{}, ErrOpenCostCredentialStore
	}
	credentials, err := s.decryptor.Decrypt(connection.EncryptedCredentials)
	if err != nil {
		return models.OpenCostDiscoveryResponse{}, ErrOpenCostCredentialStore
	}
	if connection.Transport == "agent" {
		ctx = agentCostConnectionContext(ctx, connection)
	}
	discovery, err := s.adapter.Detect(ctx, credentials)
	if liveErr := s.validateLive(ctx, connection); liveErr != nil {
		return models.OpenCostDiscoveryResponse{}, liveErr
	}
	if err != nil {
		return models.OpenCostDiscoveryResponse{}, err
	}
	return models.OpenCostDiscoveryResponse{Provider: OpenCostProvider, Status: discovery.Status, Version: discovery.Version, Capabilities: discovery.Capabilities, RetrievedAt: s.adapter.now().UTC()}, nil
}

func (s *OpenCostCostService) validateLive(ctx context.Context, prior models.IntegrationConnection) error {
	live, err := s.connections.Find(ctx, prior.WorkspaceID, prior.ID)
	if err != nil {
		return err
	}
	if live.RevokedAt != nil {
		return ErrIntegrationRevoked
	}
	if live.Revision != prior.Revision || live.EncryptedCredentials != prior.EncryptedCredentials {
		return ErrIntegrationConflict
	}
	return nil
}
