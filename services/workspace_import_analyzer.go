package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/KubeOrch/core/models"
	"github.com/distribution/reference"
	"gopkg.in/yaml.v3"
)

const (
	MaxWorkspaceImportSourceBytes = 256 << 10
	maxImportServices             = 32
	maxImportDepth                = 24
	maxImportNodes                = 8192
	maxImportScalarBytes          = 4096
	maxImportPorts                = 16
	maxImportDependencies         = 16
)

var (
	importDNSLabel    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	importServiceName = regexp.MustCompile(`^[a-z](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	importFileName    = regexp.MustCompile(`(?i)^[a-z0-9][a-z0-9._-]*\.ya?ml$`)
	importVersion     = regexp.MustCompile(`^[23](?:\.[0-9])?$`)
	importTargetPort  = regexp.MustCompile(`^[1-9][0-9]{0,4}$`)
	importPort        = regexp.MustCompile(`^([1-9][0-9]{0,4})(?:/(tcp|udp))?$`)
	importSHA256      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// WorkspaceImportAnalysisError exposes only an enumerated failure code. The
// parser's own errors, untrusted values and source content never escape.
type WorkspaceImportAnalysisError struct {
	Code string
}

func (e *WorkspaceImportAnalysisError) Error() string {
	switch e.Code {
	case "IMPORT_INPUT_INVALID":
		return "Import input must be a bounded UTF-8 Compose YAML file with a valid namespace."
	case "IMPORT_INPUT_TOO_LARGE":
		return "Import source exceeds the 256 KiB limit."
	case "IMPORT_YAML_INVALID":
		return "Import source must contain one valid YAML document."
	case "IMPORT_YAML_LIMIT":
		return "Import source exceeds the supported YAML complexity limits."
	case "IMPORT_YAML_UNSUPPORTED":
		return "YAML aliases, anchors, merge keys and custom tags are unsupported."
	case "IMPORT_INTERPOLATION_UNSUPPORTED":
		return "Compose interpolation is unsupported."
	case "IMPORT_COMPOSE_UNSUPPORTED":
		return "Compose source contains unsupported fields or values."
	case "IMPORT_IMAGE_INVALID":
		return "Each service requires a valid image reference."
	case "IMPORT_PORT_UNSUPPORTED":
		return "Only container target ports with TCP or UDP are supported."
	case "IMPORT_DEPENDENCY_INVALID":
		return "Compose dependencies must reference distinct existing services without cycles."
	case "IMPORT_ANALYSIS_CANCELLED":
		return "Import analysis was cancelled."
	default:
		return "Import analysis failed."
	}
}

func importAnalysisError(code string) error { return &WorkspaceImportAnalysisError{Code: code} }

// ImportAnalysisFailureCode deliberately never serializes arbitrary error text.
func ImportAnalysisFailureCode(err error) string {
	var failure *WorkspaceImportAnalysisError
	if errors.As(err, &failure) {
		switch failure.Code {
		case "IMPORT_INPUT_INVALID", "IMPORT_INPUT_TOO_LARGE", "IMPORT_YAML_INVALID", "IMPORT_YAML_LIMIT",
			"IMPORT_YAML_UNSUPPORTED", "IMPORT_INTERPOLATION_UNSUPPORTED", "IMPORT_COMPOSE_UNSUPPORTED",
			"IMPORT_IMAGE_INVALID", "IMPORT_PORT_UNSUPPORTED", "IMPORT_DEPENDENCY_INVALID",
			"IMPORT_ANALYSIS_CANCELLED", "IMPORT_ANALYSIS_FAILED":
			return failure.Code
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "IMPORT_ANALYSIS_CANCELLED"
	}
	return "IMPORT_ANALYSIS_FAILED"
}

// WorkspaceImportAnalyzer is pure analysis: no source acquisition, filesystem,
// process, registry, build, workflow mutation or cluster operations are possible.
type WorkspaceImportAnalyzer struct{}

func NewWorkspaceImportAnalyzer() *WorkspaceImportAnalyzer { return &WorkspaceImportAnalyzer{} }

func (*WorkspaceImportAnalyzer) ValidateAnalysis(analysis *models.WorkspaceImportAnalysis) error {
	return ValidateWorkspaceImportAnalysis(analysis)
}

func (*WorkspaceImportAnalyzer) ValidateInput(input models.WorkspaceImportInput) error {
	if len(input.FileContent) > MaxWorkspaceImportSourceBytes {
		return importAnalysisError("IMPORT_INPUT_TOO_LARGE")
	}
	if input.FileContent == "" || !utf8.ValidString(input.FileContent) ||
		len(input.FileName) > 128 || !importFileName.MatchString(input.FileName) ||
		strings.Contains(input.FileName, "..") || !importDNSLabel.MatchString(input.Namespace) {
		return importAnalysisError("IMPORT_INPUT_INVALID")
	}
	for _, r := range input.FileContent {
		if (r < 0x20 && r != '\n' && r != '\r' && r != '\t') || r == 0x7f || r == '\ufeff' {
			return importAnalysisError("IMPORT_INPUT_INVALID")
		}
	}
	return nil
}

func (a *WorkspaceImportAnalyzer) Analyze(ctx context.Context, input models.WorkspaceImportInput) (*models.WorkspaceImportAnalysis, error) {
	if err := importAnalysisContext(ctx); err != nil {
		return nil, err
	}
	if err := a.ValidateInput(input); err != nil {
		return nil, err
	}
	// Dollars are not part of any supported positive field. Reject them before
	// parsing, including quoted/literal scalar interpolation and escape variants.
	if strings.Contains(input.FileContent, "$") {
		return nil, importAnalysisError("IMPORT_INTERPOLATION_UNSUPPORTED")
	}
	decoder := yaml.NewDecoder(strings.NewReader(input.FileContent))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil || len(document.Content) != 1 {
		return nil, importAnalysisError("IMPORT_YAML_INVALID")
	}
	if err := validateImportYAML(ctx, &document); err != nil {
		return nil, err
	}
	var trailing yaml.Node
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, importAnalysisError("IMPORT_YAML_INVALID")
	}
	root, err := importMapping(document.Content[0], "services", "version", "name")
	if err != nil {
		return nil, err
	}
	if version := root["version"]; version != nil {
		if version.Kind != yaml.ScalarNode || !importVersion.MatchString(version.Value) {
			return nil, importAnalysisError("IMPORT_COMPOSE_UNSUPPORTED")
		}
	}
	if name := root["name"]; name != nil && !importStringLabel(name) {
		return nil, importAnalysisError("IMPORT_COMPOSE_UNSUPPORTED")
	}
	servicesNode := root["services"]
	if servicesNode == nil || servicesNode.Kind != yaml.MappingNode ||
		len(servicesNode.Content) == 0 || len(servicesNode.Content)/2 > maxImportServices {
		return nil, importAnalysisError("IMPORT_COMPOSE_UNSUPPORTED")
	}
	analysis := &models.WorkspaceImportAnalysis{
		DetectedType:   "bounded-compose-v1",
		Namespace:      input.Namespace,
		Services:       make([]models.ImportServiceSummary, 0, len(servicesNode.Content)/2),
		Warnings:       []string{"DRAFT_ONLY_REVIEW_REQUIRED", "IMAGE_CONTENT_NOT_VERIFIED"},
		DraftManifests: make([]models.ImportDraftManifest, 0, len(servicesNode.Content)),
	}
	if root["name"] != nil {
		analysis.Warnings = append(analysis.Warnings, "COMPOSE_PROJECT_NAME_NOT_APPLIED")
	}
	for i := 0; i < len(servicesNode.Content); i += 2 {
		if err := importAnalysisContext(ctx); err != nil {
			return nil, err
		}
		if !importStringServiceName(servicesNode.Content[i]) {
			return nil, importAnalysisError("IMPORT_COMPOSE_UNSUPPORTED")
		}
		service, err := parseImportService(servicesNode.Content[i].Value, servicesNode.Content[i+1])
		if err != nil {
			return nil, err
		}
		analysis.Services = append(analysis.Services, service)
	}
	sort.Slice(analysis.Services, func(i, j int) bool { return analysis.Services[i].Name < analysis.Services[j].Name })
	if err := validateImportDependencies(analysis.Services); err != nil {
		return nil, err
	}
	mutable, dependencies := false, false
	for _, service := range analysis.Services {
		mutable = mutable || !service.ImmutableImage
		dependencies = dependencies || len(service.DependsOn) > 0
		analysis.DraftManifests = append(analysis.DraftManifests, importDeploymentDraft(service, input.Namespace))
		if len(service.Ports) > 0 {
			analysis.DraftManifests = append(analysis.DraftManifests, importServiceDraft(service, input.Namespace))
		}
	}
	if mutable {
		analysis.Warnings = append(analysis.Warnings, "IMAGE_TAG_MUTABLE")
	}
	if dependencies {
		analysis.Warnings = append(analysis.Warnings, "DEPENDENCY_ORDER_NOT_ENFORCED")
	}
	sort.Strings(analysis.Warnings)
	sourceDigest := sha256.Sum256([]byte(input.FileContent))
	analysis.SourceSHA256 = hex.EncodeToString(sourceDigest[:])
	canonical, err := json.Marshal(analysis)
	if err != nil {
		return nil, importAnalysisError("IMPORT_ANALYSIS_FAILED")
	}
	digest := sha256.Sum256(canonical)
	analysis.Digest = hex.EncodeToString(digest[:])
	if err := importAnalysisContext(ctx); err != nil {
		return nil, err
	}
	return analysis, nil
}

func importAnalysisContext(ctx context.Context) error {
	if ctx == nil || ctx.Err() != nil {
		return importAnalysisError("IMPORT_ANALYSIS_CANCELLED")
	}
	return nil
}

func validateImportYAML(ctx context.Context, root *yaml.Node) error {
	type entry struct {
		node  *yaml.Node
		depth int
	}
	stack := []entry{{root, 0}}
	count := 0
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		count++
		if count > maxImportNodes || current.depth > maxImportDepth {
			return importAnalysisError("IMPORT_YAML_LIMIT")
		}
		if count%64 == 0 {
			if err := importAnalysisContext(ctx); err != nil {
				return err
			}
		}
		node := current.node
		if node.Kind == yaml.AliasNode || node.Alias != nil || node.Anchor != "" ||
			(node.Tag != "" && node.Tag != "!!map" && node.Tag != "!!seq" && node.Tag != "!!str" &&
				node.Tag != "!!int" && node.Tag != "!!float" && node.Tag != "!!bool" && node.Tag != "!!null") {
			return importAnalysisError("IMPORT_YAML_UNSUPPORTED")
		}
		if len(node.Value) > maxImportScalarBytes {
			return importAnalysisError("IMPORT_YAML_LIMIT")
		}
		if node.Kind == yaml.MappingNode {
			seen := make(map[string]bool, len(node.Content)/2)
			for i := 0; i < len(node.Content); i += 2 {
				key := node.Content[i]
				if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Value == "<<" {
					return importAnalysisError("IMPORT_YAML_UNSUPPORTED")
				}
				if seen[key.Value] {
					return importAnalysisError("IMPORT_YAML_INVALID")
				}
				seen[key.Value] = true
			}
		}
		for _, child := range node.Content {
			stack = append(stack, entry{child, current.depth + 1})
		}
	}
	return importAnalysisContext(ctx)
}

func importMapping(node *yaml.Node, allowed ...string) (map[string]*yaml.Node, error) {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, importAnalysisError("IMPORT_COMPOSE_UNSUPPORTED")
	}
	result := make(map[string]*yaml.Node, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i].Value
		known := false
		for _, candidate := range allowed {
			known = known || candidate == key
		}
		if !known {
			return nil, importAnalysisError("IMPORT_COMPOSE_UNSUPPORTED")
		}
		result[key] = node.Content[i+1]
	}
	return result, nil
}

func importStringLabel(node *yaml.Node) bool {
	return node != nil && node.Kind == yaml.ScalarNode && node.Tag == "!!str" && importDNSLabel.MatchString(node.Value)
}

func importStringServiceName(node *yaml.Node) bool {
	return node != nil && node.Kind == yaml.ScalarNode && node.Tag == "!!str" && importServiceName.MatchString(node.Value)
}

func parseImportService(name string, node *yaml.Node) (models.ImportServiceSummary, error) {
	service := models.ImportServiceSummary{Name: name, Replicas: 1, Ports: []models.ImportPortSummary{}, DependsOn: []string{}}
	fields, err := importMapping(node, "image", "ports", "depends_on", "deploy")
	if err != nil {
		return service, err
	}
	image := fields["image"]
	if image == nil || image.Kind != yaml.ScalarNode || image.Tag != "!!str" || len(image.Value) > 512 ||
		strings.ContainsAny(image.Value, " \t\r\n\\%?#") {
		return service, importAnalysisError("IMPORT_IMAGE_INVALID")
	}
	service.Image, service.ImmutableImage, err = normalizeImportImage(image.Value)
	if err != nil {
		return service, err
	}
	if ports := fields["ports"]; ports != nil {
		if ports.Kind != yaml.SequenceNode || len(ports.Content) > maxImportPorts {
			return service, importAnalysisError("IMPORT_PORT_UNSUPPORTED")
		}
		seen := make(map[models.ImportPortSummary]bool)
		for _, port := range ports.Content {
			parsed, err := parseImportPort(port)
			if err != nil {
				return service, err
			}
			if seen[parsed] {
				return service, importAnalysisError("IMPORT_PORT_UNSUPPORTED")
			}
			seen[parsed] = true
			service.Ports = append(service.Ports, parsed)
		}
		sort.Slice(service.Ports, func(i, j int) bool {
			if service.Ports[i].ContainerPort != service.Ports[j].ContainerPort {
				return service.Ports[i].ContainerPort < service.Ports[j].ContainerPort
			}
			return service.Ports[i].Protocol < service.Ports[j].Protocol
		})
	}
	if depends := fields["depends_on"]; depends != nil {
		if depends.Kind != yaml.SequenceNode || len(depends.Content) > maxImportDependencies {
			return service, importAnalysisError("IMPORT_DEPENDENCY_INVALID")
		}
		seen := make(map[string]bool)
		for _, dependency := range depends.Content {
			if !importStringServiceName(dependency) || dependency.Value == name || seen[dependency.Value] {
				return service, importAnalysisError("IMPORT_DEPENDENCY_INVALID")
			}
			seen[dependency.Value] = true
			service.DependsOn = append(service.DependsOn, dependency.Value)
		}
		sort.Strings(service.DependsOn)
	}
	if deploy := fields["deploy"]; deploy != nil {
		deployment, err := importMapping(deploy, "replicas")
		if err != nil {
			return service, err
		}
		replicas := deployment["replicas"]
		if replicas == nil || replicas.Kind != yaml.ScalarNode || replicas.Tag != "!!int" {
			return service, importAnalysisError("IMPORT_COMPOSE_UNSUPPORTED")
		}
		count, err := strconv.ParseInt(replicas.Value, 10, 32)
		if err != nil || count < 1 || count > 10 {
			return service, importAnalysisError("IMPORT_COMPOSE_UNSUPPORTED")
		}
		service.Replicas = int32(count)
	}
	return service, nil
}

func parseImportPort(node *yaml.Node) (models.ImportPortSummary, error) {
	port := models.ImportPortSummary{Protocol: "TCP"}
	value := ""
	if node.Kind == yaml.MappingNode {
		fields, err := importMapping(node, "target", "protocol")
		if err != nil {
			return port, importAnalysisError("IMPORT_PORT_UNSUPPORTED")
		}
		target := fields["target"]
		if target == nil || target.Kind != yaml.ScalarNode || (target.Tag != "!!int" && target.Tag != "!!str") {
			return port, importAnalysisError("IMPORT_PORT_UNSUPPORTED")
		}
		if !importTargetPort.MatchString(target.Value) {
			return port, importAnalysisError("IMPORT_PORT_UNSUPPORTED")
		}
		value = target.Value
		if protocol := fields["protocol"]; protocol != nil {
			if protocol.Kind != yaml.ScalarNode || protocol.Tag != "!!str" || (protocol.Value != "tcp" && protocol.Value != "udp") {
				return port, importAnalysisError("IMPORT_PORT_UNSUPPORTED")
			}
			value += "/" + protocol.Value
		}
	} else if node.Kind == yaml.ScalarNode && (node.Tag == "!!int" || node.Tag == "!!str") {
		value = node.Value
	} else {
		return port, importAnalysisError("IMPORT_PORT_UNSUPPORTED")
	}
	match := importPort.FindStringSubmatch(value)
	if match == nil {
		return port, importAnalysisError("IMPORT_PORT_UNSUPPORTED")
	}
	number, err := strconv.ParseInt(match[1], 10, 32)
	if err != nil || number > 65535 {
		return port, importAnalysisError("IMPORT_PORT_UNSUPPORTED")
	}
	port.ContainerPort = int32(number)
	if match[2] == "udp" {
		port.Protocol = "UDP"
	}
	return port, nil
}

func validateImportDependencies(services []models.ImportServiceSummary) error {
	dependencies := make(map[string][]string, len(services))
	for _, service := range services {
		dependencies[service.Name] = service.DependsOn
	}
	states := make(map[string]int, len(services))
	var visit func(string) bool
	visit = func(name string) bool {
		if states[name] == 1 {
			return false
		}
		if states[name] == 2 {
			return true
		}
		states[name] = 1
		for _, dependency := range dependencies[name] {
			if _, exists := dependencies[dependency]; !exists || !visit(dependency) {
				return false
			}
		}
		states[name] = 2
		return true
	}
	for _, service := range services {
		if !visit(service.Name) {
			return importAnalysisError("IMPORT_DEPENDENCY_INVALID")
		}
	}
	return nil
}

func importDeploymentDraft(service models.ImportServiceSummary, namespace string) models.ImportDraftManifest {
	labels := func() map[string]any { return map[string]any{"kubeorch-import-service": service.Name} }
	container := map[string]any{"name": service.Name, "image": service.Image}
	if len(service.Ports) > 0 {
		ports := make([]any, 0, len(service.Ports))
		for _, port := range service.Ports {
			ports = append(ports, map[string]any{"name": importPortName(port), "containerPort": port.ContainerPort, "protocol": port.Protocol})
		}
		container["ports"] = ports
	}
	return models.ImportDraftManifest{ServiceName: service.Name, Kind: "Deployment", Manifest: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": service.Name, "namespace": namespace, "labels": labels()},
		"spec": map[string]any{"replicas": service.Replicas, "selector": map[string]any{"matchLabels": labels()},
			"template": map[string]any{"metadata": map[string]any{"labels": labels()},
				"spec": map[string]any{"containers": []any{container}}}},
	}}
}

func importServiceDraft(service models.ImportServiceSummary, namespace string) models.ImportDraftManifest {
	ports := make([]any, 0, len(service.Ports))
	for _, port := range service.Ports {
		ports = append(ports, map[string]any{"name": importPortName(port), "port": port.ContainerPort, "targetPort": port.ContainerPort, "protocol": port.Protocol})
	}
	return models.ImportDraftManifest{ServiceName: service.Name, Kind: "Service", Manifest: map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": service.Name, "namespace": namespace},
		"spec":     map[string]any{"type": "ClusterIP", "selector": map[string]any{"kubeorch-import-service": service.Name}, "ports": ports},
	}}
}

func importPortName(port models.ImportPortSummary) string {
	return "p-" + strconv.FormatInt(int64(port.ContainerPort), 10) + "-" + strings.ToLower(port.Protocol)
}

func normalizeImportImage(value string) (string, bool, error) {
	if value == "" || len(value) > 512 || strings.ContainsAny(value, " \t\r\n\\%?#$") {
		return "", false, importAnalysisError("IMPORT_IMAGE_INVALID")
	}
	named, err := reference.ParseNormalizedNamed(value)
	if err != nil {
		return "", false, importAnalysisError("IMPORT_IMAGE_INVALID")
	}
	immutable := false
	if digested, ok := named.(reference.Digested); ok {
		if !importSHA256.MatchString(digested.Digest().String()) {
			return "", false, importAnalysisError("IMPORT_IMAGE_INVALID")
		}
		immutable = true
	}
	return reference.TagNameOnly(named).String(), immutable, nil
}

// ValidateWorkspaceImportAnalysis accepts only the analyzer's finite positive
// result, including exact regenerated manifests. A valid hash alone must never
// authorize arbitrary persisted fields or caller-supplied Kubernetes resources.
// Callers first normalize BSON documents into JSON-compatible string maps.
func ValidateWorkspaceImportAnalysis(analysis *models.WorkspaceImportAnalysis) error {
	invalid := func() error { return importAnalysisError("IMPORT_ANALYSIS_FAILED") }
	if analysis == nil || analysis.DetectedType != "bounded-compose-v1" || !importDNSLabel.MatchString(analysis.Namespace) ||
		len(analysis.SourceSHA256) != 64 || len(analysis.Digest) != 64 ||
		!importSHA256.MatchString("sha256:"+analysis.SourceSHA256) || !importSHA256.MatchString("sha256:"+analysis.Digest) ||
		len(analysis.Services) == 0 || len(analysis.Services) > maxImportServices ||
		analysis.DraftManifests == nil || len(analysis.DraftManifests) > maxImportServices*2 || len(analysis.Warnings) < 2 || len(analysis.Warnings) > 5 {
		return invalid()
	}
	mutable, dependencies := false, false
	previous := ""
	expectedDrafts := make([]models.ImportDraftManifest, 0, len(analysis.Services)*2)
	for _, service := range analysis.Services {
		if !importServiceName.MatchString(service.Name) || service.Name <= previous || service.Replicas < 1 || service.Replicas > 10 ||
			len(service.Ports) > maxImportPorts || len(service.DependsOn) > maxImportDependencies || service.Ports == nil || service.DependsOn == nil {
			return invalid()
		}
		previous = service.Name
		image, immutable, err := normalizeImportImage(service.Image)
		if err != nil || image != service.Image || immutable != service.ImmutableImage {
			return invalid()
		}
		mutable = mutable || !immutable
		dependencies = dependencies || len(service.DependsOn) > 0
		for i, port := range service.Ports {
			if port.ContainerPort < 1 || port.ContainerPort > 65535 || (port.Protocol != "TCP" && port.Protocol != "UDP") {
				return invalid()
			}
			if i > 0 {
				previousPort := service.Ports[i-1]
				if previousPort.ContainerPort > port.ContainerPort || (previousPort.ContainerPort == port.ContainerPort && previousPort.Protocol >= port.Protocol) {
					return invalid()
				}
			}
		}
		for i, dependency := range service.DependsOn {
			if !importServiceName.MatchString(dependency) || dependency == service.Name || (i > 0 && dependency <= service.DependsOn[i-1]) {
				return invalid()
			}
		}
		expectedDrafts = append(expectedDrafts, importDeploymentDraft(service, analysis.Namespace))
		if len(service.Ports) > 0 {
			expectedDrafts = append(expectedDrafts, importServiceDraft(service, analysis.Namespace))
		}
	}
	if validateImportDependencies(analysis.Services) != nil {
		return invalid()
	}
	expectedWarnings := []string{"DRAFT_ONLY_REVIEW_REQUIRED", "IMAGE_CONTENT_NOT_VERIFIED"}
	projectName := false
	for _, warning := range analysis.Warnings {
		projectName = projectName || warning == "COMPOSE_PROJECT_NAME_NOT_APPLIED"
	}
	if projectName {
		expectedWarnings = append(expectedWarnings, "COMPOSE_PROJECT_NAME_NOT_APPLIED")
	}
	if mutable {
		expectedWarnings = append(expectedWarnings, "IMAGE_TAG_MUTABLE")
	}
	if dependencies {
		expectedWarnings = append(expectedWarnings, "DEPENDENCY_ORDER_NOT_ENFORCED")
	}
	sort.Strings(expectedWarnings)
	if len(expectedWarnings) != len(analysis.Warnings) {
		return invalid()
	}
	for i, warning := range expectedWarnings {
		if warning != analysis.Warnings[i] {
			return invalid()
		}
	}
	if len(expectedDrafts) != len(analysis.DraftManifests) {
		return invalid()
	}
	for i, expected := range expectedDrafts {
		actual := analysis.DraftManifests[i]
		if expected.Kind != actual.Kind || expected.ServiceName != actual.ServiceName || !equalImportManifestValue(expected.Manifest, actual.Manifest) {
			return invalid()
		}
	}
	if !VerifyWorkspaceImportAnalysisDigest(analysis) {
		return invalid()
	}
	return nil
}

// Walk the small expected shape rather than traversing an untrusted document.
// Extra keys, cycles and excessive depth fail before JSON serialization.
func equalImportManifestValue(expected, actual any) bool {
	switch value := expected.(type) {
	case map[string]any:
		other, ok := actual.(map[string]any)
		if !ok || len(value) != len(other) {
			return false
		}
		for key, child := range value {
			candidate, exists := other[key]
			if !exists || !equalImportManifestValue(child, candidate) {
				return false
			}
		}
		return true
	case []any:
		other, ok := actual.([]any)
		if !ok || len(value) != len(other) {
			return false
		}
		for i, child := range value {
			if !equalImportManifestValue(child, other[i]) {
				return false
			}
		}
		return true
	case string:
		other, ok := actual.(string)
		return ok && value == other
	case int32:
		switch other := actual.(type) {
		case int32:
			return value == other
		case int:
			return int64(value) == int64(other)
		case int64:
			return int64(value) == other
		case float64:
			return float64(value) == other
		case float32:
			return float32(value) == other
		case json.Number:
			return strconv.FormatInt(int64(value), 10) == other.String()
		default:
			return false
		}
	default:
		return false
	}
}

// VerifyWorkspaceImportAnalysisDigest validates the immutable canonical payload
// binding without trusting a caller-supplied digest or reusing legacy analyses.
func VerifyWorkspaceImportAnalysisDigest(analysis *models.WorkspaceImportAnalysis) bool {
	if analysis == nil || len(analysis.Digest) != 64 {
		return false
	}
	copy := *analysis
	copy.Digest = ""
	canonical, err := json.Marshal(&copy)
	if err != nil {
		return false
	}
	digest := sha256.Sum256(canonical)
	decoded, err := hex.DecodeString(analysis.Digest)
	return err == nil && bytes.Equal(decoded, digest[:])
}
