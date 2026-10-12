package managedmanifest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/validation"
)

var testIdentity = Identity{WorkspaceID: "workspace", ApplicationID: "application", EnvironmentID: "environment", Component: "component", Release: "r-123"}

func workload(kind string) map[string]any {
	template := map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": "api"}}, "spec": map[string]any{"containers": []any{map[string]any{"name": "api", "image": "nginx:stable"}}}}
	spec := map[string]any{"template": template}
	if kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" {
		spec["selector"] = map[string]any{"matchLabels": map[string]any{"app": "api"}}
	}
	if kind == "CronJob" {
		spec = map[string]any{"schedule": "0 * * * *", "jobTemplate": map[string]any{"spec": spec}}
	}
	return map[string]any{"apiVersion": "apps/v1", "kind": kind, "metadata": map[string]any{"name": "api", "labels": map[string]any{"app": "api"}}, "spec": spec}
}
func assertIdentity(t *testing.T, object map[string]any) {
	t.Helper()
	expected, err := testIdentity.Labels()
	require.NoError(t, err)
	metadata, err := objectAt(object, "metadata", "labels")
	require.NoError(t, err)
	for key, value := range expected {
		assert.Equal(t, value, metadata[key])
	}
}
func TestStampEveryPodTemplatePreservesSelectorsAndSource(t *testing.T) {
	for _, kind := range []string{"Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob"} {
		t.Run(kind, func(t *testing.T) {
			original := workload(kind)
			if kind == "StatefulSet" {
				original["spec"].(map[string]any)["volumeClaimTemplates"] = []any{map[string]any{"metadata": map[string]any{"name": "data"}, "spec": map[string]any{}}}
			}
			result, err := Stamp(original, testIdentity)
			require.NoError(t, err)
			assertIdentity(t, result)
			var template map[string]any
			if kind == "CronJob" {
				job, _ := objectAt(result, "spec", "jobTemplate")
				assertIdentity(t, job)
				template, _ = objectAt(job, "spec", "template")
			} else {
				template, _ = objectAt(result, "spec", "template")
			}
			assertIdentity(t, template)
			assert.Equal(t, "api", template["metadata"].(map[string]any)["labels"].(map[string]any)["app"])
			assert.Equal(t, original["spec"].(map[string]any)["selector"], result["spec"].(map[string]any)["selector"])
			assert.NotContains(t, original["metadata"].(map[string]any)["labels"], Prefix+"workspace-id")
			if kind == "StatefulSet" {
				assertIdentity(t, result["spec"].(map[string]any)["volumeClaimTemplates"].([]any)[0].(map[string]any))
			}
			again, err := Stamp(result, testIdentity)
			require.NoError(t, err)
			assert.Equal(t, result, again)
		})
	}
}
func TestStampRejectsSpoofsAndInvalidSelector(t *testing.T) {
	for _, location := range []string{"metadata", "template", "selector"} {
		original := workload("Deployment")
		var target map[string]any
		switch location {
		case "metadata":
			target, _ = objectAt(original, "metadata", "labels")
		case "template":
			target, _ = objectAt(original, "spec", "template", "metadata", "labels")
		case "selector":
			target, _ = objectAt(original, "spec", "selector", "matchLabels")
		}
		target[Prefix+"workspace-id"] = "other-workspace"
		_, err := Stamp(original, testIdentity)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "conflicts")
	}
	original := workload("Deployment")
	selector, _ := objectAt(original, "spec", "selector", "matchLabels")
	selector["app"] = "different"
	_, err := Stamp(original, testIdentity)
	require.ErrorContains(t, err, "selector")
	original = workload("Deployment")
	original["spec"].(map[string]any)["selector"] = map[string]any{"matchExpressions": []any{map[string]any{"key": Prefix + "workspace-id", "operator": "NotIn", "values": []any{"workspace"}}}}
	_, err = Stamp(original, testIdentity)
	require.ErrorContains(t, err, "selector")
}
func TestComponentLabelStableLegalAndDistinct(t *testing.T) {
	for _, id := range []string{"api-node", "node with spaces", strings.Repeat("verylong", 30), "!!!", "你好"} {
		label := ComponentLabel(id)
		assert.LessOrEqual(t, len(label), 63)
		assert.Empty(t, validation.IsValidLabelValue(label))
		assert.Equal(t, label, ComponentLabel(id))
	}
	assert.Equal(t, "api-node", ComponentLabel("api-node"))
	assert.NotEqual(t, ComponentLabel("a/b"), ComponentLabel("a?b"))
}
