package template

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeMetadata(t *testing.T, root, dir, content string) string {
	t.Helper()
	path := filepath.Join(root, dir, "metadata.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("create metadata directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write metadata: %v", err)
	}
	return path
}

func templateIDs(templates []*TemplateMetadata) []string {
	ids := make([]string, 0, len(templates))
	for _, template := range templates {
		ids = append(ids, template.ID)
	}
	return ids
}

func TestGetAllTemplatesReturnsStableSensibleOrder(t *testing.T) {
	root := t.TempDir()
	writeMetadata(t, root, "deployment", "id: core/deployment\ndisplayName: Deployment\ncategory: core\nusageFrequency: very-high\n")
	writeMetadata(t, root, "service", "id: core/service\ndisplayName: Service\ncategory: core\nusageFrequency: high\n")
	writeMetadata(t, root, "cronjob", "id: core/cronjob\ndisplayName: CronJob\ncategory: core\nusageFrequency: high\n")
	writeMetadata(t, root, "configmap", "id: core/configmap\ndisplayName: ConfigMap\ncategory: configuration\nusageFrequency: high\n")
	writeMetadata(t, root, "hpa", "id: core/hpa\ndisplayName: HPA\ncategory: core\nusageFrequency: medium\n")
	writeMetadata(t, root, "daemonset", "id: core/daemonset\ndisplayName: DaemonSet\ncategory: core\nusageFrequency: medium\n")
	writeMetadata(t, root, "networkpolicy", "id: core/networkpolicy\ndisplayName: NetworkPolicy\ncategory: core\nusageFrequency: low\n")
	writeMetadata(t, root, "custom", "id: core/custom\ndisplayName: Custom\ncategory: core\nusageFrequency: rare\n")

	registry := NewRegistry(root)
	if err := registry.LoadTemplates(); err != nil {
		t.Fatalf("load templates: %v", err)
	}

	expected := []string{
		"core/deployment",
		"core/configmap",
		"core/cronjob",
		"core/service",
		"core/daemonset",
		"core/hpa",
		"core/networkpolicy",
		"core/custom",
	}
	for attempt := 0; attempt < 20; attempt++ {
		got := templateIDs(registry.GetAllTemplates())
		if strings.Join(got, ",") != strings.Join(expected, ",") {
			t.Fatalf("attempt %d: expected order %v, got %v", attempt, expected, got)
		}
	}

	coreTemplates := templateIDs(registry.GetTemplatesByCategory("core"))
	expectedCore := []string{
		"core/deployment",
		"core/cronjob",
		"core/service",
		"core/daemonset",
		"core/hpa",
		"core/networkpolicy",
		"core/custom",
	}
	if strings.Join(coreTemplates, ",") != strings.Join(expectedCore, ",") {
		t.Fatalf("expected core category order %v, got %v", expectedCore, coreTemplates)
	}
}

func TestLoadTemplatesReportsDuplicateAndMissingIDs(t *testing.T) {
	root := t.TempDir()
	firstPath := writeMetadata(t, root, "a", "id: core/dup\ndisplayName: First\nusageFrequency: high\n")
	secondPath := writeMetadata(t, root, "b", "id: core/dup\ndisplayName: Second\nusageFrequency: high\n")
	missingPath := writeMetadata(t, root, "missing", "displayName: Missing\nusageFrequency: high\n")
	writeMetadata(t, root, "blank", "id: \"   \"\ndisplayName: Blank\nusageFrequency: high\n")
	writeMetadata(t, root, "good", "id: core/good\ndisplayName: Good\nusageFrequency: medium\n")

	registry := NewRegistry(root)
	err := registry.LoadTemplates()
	if err == nil {
		t.Fatal("expected an error for duplicate and missing template IDs")
	}
	message := err.Error()
	for _, expected := range []string{
		`duplicate template id "core/dup"`,
		firstPath,
		secondPath,
		"missing an id",
		missingPath,
	} {
		if !strings.Contains(message, expected) {
			t.Fatalf("expected error to contain %q, got %q", expected, message)
		}
	}

	if len(registry.templates) != 2 {
		t.Fatalf("expected only the first duplicate and valid template to load, got %v", templateIDs(registry.GetAllTemplates()))
	}
	duplicate, err := registry.GetTemplate("core/dup")
	if err != nil {
		t.Fatalf("get duplicate template: %v", err)
	}
	if duplicate.DisplayName != "First" {
		t.Fatalf("expected first duplicate to win, got %q", duplicate.DisplayName)
	}
	if _, err := registry.GetTemplate("core/good"); err != nil {
		t.Fatalf("expected valid template to load: %v", err)
	}
}

func TestLoadTemplatesKeepsIDErrorsWhenWalkFails(t *testing.T) {
	root := t.TempDir()
	writeMetadata(t, root, "a", "id: core/dup\ndisplayName: First\n")
	writeMetadata(t, root, "b", "id: core/dup\ndisplayName: Second\n")
	writeMetadata(t, root, "c", "id: [not-valid-yaml\n")

	registry := NewRegistry(root)
	err := registry.LoadTemplates()
	if err == nil {
		t.Fatal("expected an error for the duplicate ID and invalid metadata")
	}
	for _, expected := range []string{`duplicate template id "core/dup"`, "failed to load metadata", "c/metadata.yaml"} {
		if !strings.Contains(err.Error(), expected) {
			t.Fatalf("expected error to contain %q, got %q", expected, err.Error())
		}
	}
}
