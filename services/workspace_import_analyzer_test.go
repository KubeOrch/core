package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/KubeOrch/core/models"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

func importTestInput(source string) models.WorkspaceImportInput {
	return models.WorkspaceImportInput{FileName: "compose.yml", FileContent: source, Namespace: "preview"}
}

func TestWorkspaceImportAnalyzerPositiveDrafts(t *testing.T) {
	digest := strings.Repeat("a", 64)
	input := importTestInput("name: preview-app\nversion: '3.8'\nservices:\n  web:\n    image: nginx:1.27\n    ports: [8080, '53/udp', {target: 8443, protocol: tcp}]\n    depends_on: [cache]\n    deploy: {replicas: 2}\n  cache:\n    image: redis@sha256:" + digest + "\n")
	analysis, err := NewWorkspaceImportAnalyzer().Analyze(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if len(analysis.Services) != 2 || analysis.Services[0].Name != "cache" || analysis.Services[1].Name != "web" {
		t.Fatalf("services not deterministic: %#v", analysis.Services)
	}
	if analysis.Services[0].Image != "docker.io/library/redis@sha256:"+digest || !analysis.Services[0].ImmutableImage ||
		analysis.Services[1].Image != "docker.io/library/nginx:1.27" || analysis.Services[1].ImmutableImage {
		t.Fatalf("image identity was misrepresented: %#v", analysis.Services)
	}
	expectedWarnings := []string{"COMPOSE_PROJECT_NAME_NOT_APPLIED", "DEPENDENCY_ORDER_NOT_ENFORCED", "DRAFT_ONLY_REVIEW_REQUIRED", "IMAGE_CONTENT_NOT_VERIFIED", "IMAGE_TAG_MUTABLE"}
	if !reflect.DeepEqual(analysis.Warnings, expectedWarnings) {
		t.Fatalf("warnings: %#v", analysis.Warnings)
	}
	if !VerifyWorkspaceImportAnalysisDigest(analysis) {
		t.Fatal("canonical digest invalid")
	}
	if err := ValidateWorkspaceImportAnalysis(analysis); err != nil {
		t.Fatalf("positive stored analysis rejected: %v", err)
	}
	sourceDigest := sha256.Sum256([]byte(input.FileContent))
	if analysis.SourceSHA256 != hex.EncodeToString(sourceDigest[:]) {
		t.Fatal("source binding missing")
	}
	if len(analysis.DraftManifests) != 3 {
		t.Fatalf("drafts: %#v", analysis.DraftManifests)
	}
	for _, draft := range analysis.DraftManifests {
		if _, err := cloneDesiredValue(draft.Manifest, 0, "/manifest"); err != nil {
			t.Fatalf("draft is incompatible with canonical application normalization: %v", err)
		}
		encoded, err := json.Marshal(draft.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		switch draft.Kind {
		case "Deployment":
			var deployment appsv1.Deployment
			if err := json.Unmarshal(encoded, &deployment); err != nil {
				t.Fatal(err)
			}
			if deployment.APIVersion != "apps/v1" || deployment.Namespace != "preview" || deployment.Name != draft.ServiceName ||
				len(deployment.Spec.Template.Spec.Containers) != 1 ||
				!reflect.DeepEqual(deployment.Spec.Selector.MatchLabels, deployment.Spec.Template.Labels) {
				t.Fatalf("invalid deployment: %#v", deployment)
			}
			container := deployment.Spec.Template.Spec.Containers[0]
			if len(container.Env) != 0 || len(container.EnvFrom) != 0 || len(container.Command) != 0 || len(container.Args) != 0 ||
				len(container.VolumeMounts) != 0 || len(deployment.Spec.Template.Spec.Volumes) != 0 {
				t.Fatal("unsupported executable configuration appeared in draft")
			}
			if deployment.Name == "web" && (*deployment.Spec.Replicas != 2 || len(container.Ports) != 3 || container.Ports[0].Protocol != corev1.ProtocolUDP) {
				t.Fatalf("ports/replicas lost: %#v", deployment.Spec)
			}
		case "Service":
			var service corev1.Service
			if err := json.Unmarshal(encoded, &service); err != nil {
				t.Fatal(err)
			}
			if service.Spec.Type != corev1.ServiceTypeClusterIP || len(service.Spec.Ports) != 3 || service.Spec.Ports[0].Port != 53 ||
				service.Spec.Ports[0].TargetPort.IntVal != 53 || service.Spec.Ports[0].Protocol != corev1.ProtocolUDP ||
				service.Spec.Selector["kubeorch-import-service"] != "web" {
				t.Fatalf("invalid service: %#v", service)
			}
		default:
			t.Fatalf("unsupported draft kind %q", draft.Kind)
		}
	}
	second, err := NewWorkspaceImportAnalyzer().Analyze(context.Background(), input)
	if err != nil || !reflect.DeepEqual(analysis, second) {
		t.Fatalf("analysis is not deterministic: %v", err)
	}
	encoded, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip models.WorkspaceImportAnalysis
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkspaceImportAnalysis(&roundTrip); err != nil {
		t.Fatalf("JSON number normalization rejected canonical payload: %v", err)
	}
	analysis.DraftManifests[0].Manifest["metadata"].(map[string]any)["name"] = "tampered"
	if VerifyWorkspaceImportAnalysisDigest(analysis) || !VerifyWorkspaceImportAnalysisDigest(second) {
		t.Fatal("digest accepted mutation or state leaked between analyses")
	}
}

func TestWorkspaceImportAnalyzerClosedCompose(t *testing.T) {
	for _, field := range []string{
		"environment: {PASSWORD: secret-sentinel}", "env_file: secret-sentinel", "secrets: [secret-sentinel]",
		"volumes: ['secret-sentinel:/etc/passwd']", "command: secret-sentinel", "entrypoint: secret-sentinel",
		"build: {context: ., args: {PASSWORD: secret-sentinel}}", "privileged: true", "cap_add: [SYS_ADMIN]",
		"network_mode: host", "healthcheck: {test: secret-sentinel}", "container_name: secret-sentinel",
		"restart: always", "labels: {secret-sentinel: secret-sentinel}", "extends: secret-sentinel", "x-extra: secret-sentinel",
		"deploy: {replicas: 1, resources: {limits: {cpus: '1'}}}",
	} {
		t.Run(strings.SplitN(field, ":", 2)[0], func(t *testing.T) {
			assertImportFailure(t, "services:\n  app:\n    image: nginx:1\n    "+field+"\n", "IMPORT_COMPOSE_UNSUPPORTED")
		})
	}
	for _, rootField := range []string{"include: secret-sentinel", "secrets: {secret-sentinel: {file: /etc/passwd}}", "volumes: {}", "networks: {}", "x-extra: secret-sentinel"} {
		assertImportFailure(t, "services: {app: {image: 'nginx:1'}}\n"+rootField+"\n", "IMPORT_COMPOSE_UNSUPPORTED")
	}
}

func TestWorkspaceImportAnalyzerStrictYAML(t *testing.T) {
	tests := []struct{ source, code string }{
		{"services:\n  app: &secret-sentinel {image: nginx:1}\n", "IMPORT_YAML_UNSUPPORTED"},
		{"services:\n  app: {image: nginx:1}\n  other: *secret-sentinel\n", "IMPORT_YAML_INVALID"},
		{"services:\n  app: {<<: {image: nginx:1}, image: nginx:1}\n", "IMPORT_YAML_UNSUPPORTED"},
		{"services:\n  app: !secret-sentinel {image: nginx:1}\n", "IMPORT_YAML_UNSUPPORTED"},
		{"services: {app: {image: nginx:1, image: secret-sentinel}}\n", "IMPORT_YAML_INVALID"},
		{"services: {app: {image: nginx:1}, app: {image: secret-sentinel}}\n", "IMPORT_YAML_INVALID"},
		{"services: {app: {image: nginx:1}}\n---\nservices: {other: {image: secret-sentinel}}\n", "IMPORT_YAML_INVALID"},
		{"services: {app: {image: nginx:1}}\n---\n", "IMPORT_YAML_INVALID"},
		{"services: {app: {image: 'nginx:${secret-sentinel}'}}\n", "IMPORT_INTERPOLATION_UNSUPPORTED"},
		{"services: {app: {image: nginx:1}}\n# $$secret-sentinel\n", "IMPORT_INTERPOLATION_UNSUPPORTED"},
		{"services: {app: {image: nginx:1}}\nextra: [" + strings.Repeat("[", 25) + "secret-sentinel" + strings.Repeat("]", 25) + "]\n", "IMPORT_YAML_LIMIT"},
		{"services: {app: {image: nginx:1}}\nextra: [" + strings.Repeat("a,", 8200) + "a]\n", "IMPORT_YAML_LIMIT"},
		{"services: {app: {image: nginx:1}}\nextra: '" + strings.Repeat("a", 4097) + "'\n", "IMPORT_YAML_LIMIT"},
		{"services: [secret-sentinel\n", "IMPORT_YAML_INVALID"},
		{"? [secret-sentinel]: value\nservices: {app: {image: nginx:1}}\n", "IMPORT_YAML_UNSUPPORTED"},
		{"services: {123: {image: nginx:1}}\n", "IMPORT_YAML_UNSUPPORTED"},
	}
	for i, test := range tests {
		t.Run(fmt.Sprint(i), func(t *testing.T) { assertImportFailure(t, test.source, test.code) })
	}
}

func TestWorkspaceImportAnalyzerPortAndDependencyValidation(t *testing.T) {
	for _, port := range []string{"'8080:80'", "'127.0.0.1:8080:80'", "'8000-8002'", "0", "65536", "'01'", "'80/sctp'", "{target: 80, published: 8080}", "{target: 80, host_ip: 127.0.0.1}", "{target: '80/udp'}", "{target: 80, protocol: TCP}", "true", "[80]"} {
		assertImportFailure(t, "services: {app: {image: nginx:1, ports: ["+port+"]}}\n", "IMPORT_PORT_UNSUPPORTED")
	}
	assertImportFailure(t, "services: {app: {image: nginx:1, ports: [80, '80/tcp']}}\n", "IMPORT_PORT_UNSUPPORTED")
	assertImportFailure(t, "services: {app: {image: nginx:1, depends_on: [missing]}}\n", "IMPORT_DEPENDENCY_INVALID")
	assertImportFailure(t, "services: {app: {image: nginx:1, depends_on: [app]}}\n", "IMPORT_DEPENDENCY_INVALID")
	assertImportFailure(t, "services: {app: {image: nginx:1, depends_on: {other: {condition: service_healthy}}}, other: {image: nginx:1}}\n", "IMPORT_DEPENDENCY_INVALID")
	assertImportFailure(t, "services: {app: {image: nginx:1, depends_on: [other, other]}, other: {image: nginx:1}}\n", "IMPORT_DEPENDENCY_INVALID")
	assertImportFailure(t, "services: {app: {image: nginx:1, depends_on: [other]}, other: {image: nginx:1, depends_on: [app]}}\n", "IMPORT_DEPENDENCY_INVALID")
	analysis, err := NewWorkspaceImportAnalyzer().Analyze(context.Background(), importTestInput("services: {app: {image: nginx:1, ports: [53, '53/udp']}}\n"))
	if err != nil || len(analysis.Services[0].Ports) != 2 {
		t.Fatalf("distinct protocols rejected: %v", err)
	}
}

func TestWorkspaceImportAnalyzerInputAndCollectionLimits(t *testing.T) {
	analyzer := NewWorkspaceImportAnalyzer()
	valid := "services: {app: {image: nginx:1}}\n"
	for _, input := range []models.WorkspaceImportInput{
		{FileName: "../compose.yml", FileContent: valid, Namespace: "preview"},
		{FileName: "compose.yml", FileContent: valid, Namespace: "../secret-sentinel"},
		{FileName: "compose.yml", FileContent: valid, Namespace: ""},
		{FileName: "compose.yml", FileContent: string([]byte{0xff}), Namespace: "preview"},
		{FileName: "compose.yml", FileContent: valid + "\x00secret-sentinel", Namespace: "preview"},
		{FileName: "compose.yml", FileContent: "\ufeff" + valid, Namespace: "preview"},
	} {
		if err := analyzer.ValidateInput(input); ImportAnalysisFailureCode(err) != "IMPORT_INPUT_INVALID" {
			t.Fatalf("input accepted: %#v, %v", input, err)
		}
	}
	assertImportFailure(t, strings.Repeat("a", MaxWorkspaceImportSourceBytes+1), "IMPORT_INPUT_TOO_LARGE")
	boundary := valid + "#" + strings.Repeat("a", MaxWorkspaceImportSourceBytes-len(valid)-1)
	if _, err := analyzer.Analyze(context.Background(), importTestInput(boundary)); err != nil {
		t.Fatalf("exact source bound rejected: %v", err)
	}
	var source strings.Builder
	source.WriteString("services:\n")
	for i := 0; i < maxImportServices; i++ {
		fmt.Fprintf(&source, "  app-%d: {image: nginx:1}\n", i)
	}
	if _, err := analyzer.Analyze(context.Background(), importTestInput(source.String())); err != nil {
		t.Fatalf("service bound rejected: %v", err)
	}
	source.WriteString("  app-over: {image: nginx:1}\n")
	assertImportFailure(t, source.String(), "IMPORT_COMPOSE_UNSUPPORTED")
	for _, replicas := range []string{"0", "11", "'2'", "true", "2.5", "-1"} {
		assertImportFailure(t, "services: {app: {image: nginx:1, deploy: {replicas: "+replicas+"}}}\n", "IMPORT_COMPOSE_UNSUPPORTED")
	}
	assertImportFailure(t, "services: {Upper_Case: {image: nginx:1}}\n", "IMPORT_COMPOSE_UNSUPPORTED")
	assertImportFailure(t, "services: {9app: {image: nginx:1, ports: [80]}}\n", "IMPORT_COMPOSE_UNSUPPORTED")
	assertImportFailure(t, "version: '99'\nservices: {app: {image: nginx:1}}\n", "IMPORT_COMPOSE_UNSUPPORTED")
	ports := make([]string, maxImportPorts+1)
	for i := range ports {
		ports[i] = fmt.Sprint(1000 + i)
	}
	assertImportFailure(t, "services: {app: {image: nginx:1, ports: ["+strings.Join(ports, ",")+"]}}\n", "IMPORT_PORT_UNSUPPORTED")
	if _, err := analyzer.Analyze(context.Background(), importTestInput("services: {app: {image: nginx:1, ports: [], depends_on: []}}\n")); err != nil {
		t.Fatalf("empty positive arrays rejected: %v", err)
	}
}

func TestWorkspaceImportAnalyzerImagesAndCancellation(t *testing.T) {
	for _, image := range []string{"https://user:secret-sentinel@example.com/image", "nginx:secret-sentinel bad", "nginx@sha512:" + strings.Repeat("a", 128), "nginx@sha256:bad", "secret-sentinel?token=value", "repo/UPPERCASE:1", ""} {
		assertImportFailure(t, "services: {app: {image: '"+image+"'}}\n", "IMPORT_IMAGE_INVALID")
	}
	analysis, err := NewWorkspaceImportAnalyzer().Analyze(context.Background(), importTestInput("services: {app: {image: nginx}}\n"))
	if err != nil || analysis.Services[0].Image != "docker.io/library/nginx:latest" || analysis.Services[0].ImmutableImage {
		t.Fatalf("implicit tag not represented: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewWorkspaceImportAnalyzer().Analyze(ctx, importTestInput("services: {app: {image: nginx:1}}\n")); ImportAnalysisFailureCode(err) != "IMPORT_ANALYSIS_CANCELLED" {
		t.Fatalf("cancellation ignored: %v", err)
	}
	if _, err := NewWorkspaceImportAnalyzer().Analyze(nil, importTestInput("services: {app: {image: nginx:1}}\n")); ImportAnalysisFailureCode(err) != "IMPORT_ANALYSIS_CANCELLED" {
		t.Fatalf("nil context accepted: %v", err)
	}
	if ImportAnalysisFailureCode(errors.New("secret-sentinel")) != "IMPORT_ANALYSIS_FAILED" {
		t.Fatal("arbitrary error exposed")
	}
	if ImportAnalysisFailureCode(&WorkspaceImportAnalysisError{Code: "secret-sentinel"}) != "IMPORT_ANALYSIS_FAILED" {
		t.Fatal("unknown analysis error code exposed")
	}
}

func TestWorkspaceImportAnalyzerRejectsCorruptStoredResults(t *testing.T) {
	for name, mutate := range map[string]func(*models.WorkspaceImportAnalysis){
		"raw-command": func(a *models.WorkspaceImportAnalysis) {
			a.DraftManifests[0].Manifest["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["command"] = []string{"secret-sentinel"}
		},
		"secret-resource": func(a *models.WorkspaceImportAnalysis) {
			a.DraftManifests[0].Kind = "Secret"
			a.DraftManifests[0].Manifest = map[string]any{"apiVersion": "v1", "kind": "Secret", "stringData": map[string]any{"PASSWORD": "secret-sentinel"}}
		},
		"namespace": func(a *models.WorkspaceImportAnalysis) { a.Namespace = "../../secret-sentinel" },
		"image-url": func(a *models.WorkspaceImportAnalysis) {
			a.Services[0].Image = "https://user:secret-sentinel@example.com/image"
		},
		"image-status": func(a *models.WorkspaceImportAnalysis) { a.Services[0].ImmutableImage = true },
		"warnings":     func(a *models.WorkspaceImportAnalysis) { a.Warnings = append(a.Warnings, "secret-sentinel") },
		"dependency":   func(a *models.WorkspaceImportAnalysis) { a.Services[0].DependsOn = []string{"missing"} },
		"replicas":     func(a *models.WorkspaceImportAnalysis) { a.Services[0].Replicas = 9999 },
		"source-hash":  func(a *models.WorkspaceImportAnalysis) { a.SourceSHA256 = "secret-sentinel" },
		"extra-resource": func(a *models.WorkspaceImportAnalysis) {
			a.DraftManifests = append(a.DraftManifests, a.DraftManifests[0])
		},
	} {
		t.Run(name, func(t *testing.T) {
			analysis, err := NewWorkspaceImportAnalyzer().Analyze(context.Background(), importTestInput("services: {app: {image: nginx:1, ports: [80]}}\n"))
			if err != nil {
				t.Fatal(err)
			}
			mutate(analysis)
			// Recomputing the digest must not turn hostile structural fields into
			// a permitted persisted result.
			analysis.Digest = ""
			canonical, err := json.Marshal(analysis)
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(canonical)
			analysis.Digest = hex.EncodeToString(digest[:])
			if !VerifyWorkspaceImportAnalysisDigest(analysis) {
				t.Fatal("test did not forge a valid digest")
			}
			err = ValidateWorkspaceImportAnalysis(analysis)
			if err == nil || strings.Contains(err.Error(), "secret-sentinel") {
				t.Fatalf("corrupt positive result accepted or exposed: %v", err)
			}
		})
	}
	analysis, err := NewWorkspaceImportAnalyzer().Analyze(context.Background(), importTestInput("services: {app: {image: nginx:1}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	// Malformed persisted maps must not be recursively serialized first. Walk
	// only the expected shape so a cycle fails at the first scalar mismatch.
	metadata := analysis.DraftManifests[0].Manifest["metadata"].(map[string]any)
	metadata["name"] = metadata
	if err := ValidateWorkspaceImportAnalysis(analysis); err == nil {
		t.Fatal("cyclic malformed manifest accepted")
	}
}

func TestWorkspaceImportAnalyzerNeverReturnsSourceComments(t *testing.T) {
	analysis, err := NewWorkspaceImportAnalyzer().Analyze(context.Background(), importTestInput("# PASSWORD=secret-sentinel\nservices: {app: {image: nginx:1}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(analysis)
	if err != nil || strings.Contains(string(encoded), "secret-sentinel") || strings.Contains(string(encoded), "PASSWORD") {
		t.Fatalf("source comment leaked: %v", err)
	}
}

func assertImportFailure(t *testing.T, source, expectedCode string) {
	t.Helper()
	analysis, err := NewWorkspaceImportAnalyzer().Analyze(context.Background(), importTestInput(source))
	if analysis != nil || err == nil || ImportAnalysisFailureCode(err) != expectedCode {
		t.Fatalf("expected %s, got analysis=%#v err=%v code=%s", expectedCode, analysis, err, ImportAnalysisFailureCode(err))
	}
	if strings.Contains(err.Error(), "secret-sentinel") || strings.Contains(err.Error(), source) {
		t.Fatal("untrusted source leaked in failure")
	}
}
