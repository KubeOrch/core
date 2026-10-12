// Package managedmanifest binds generated resources to server-owned application identities.
package managedmanifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
)

const Prefix = "kubeorch.io/"

type Identity struct {
	WorkspaceID, ApplicationID, EnvironmentID, Component, Release string
}

// ComponentLabel preserves valid node IDs; other IDs get a stable digest suffix.
// Hashing the entire original value distinguishes IDs whose normalized prefixes match.
func ComponentLabel(id string) string {
	if id != "" && len(validation.IsValidLabelValue(id)) == 0 {
		return id
	}
	digest := sha256.Sum256([]byte(id))
	var prefix strings.Builder
	for _, char := range id {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' {
			prefix.WriteRune(char)
		} else {
			prefix.WriteByte('-')
		}
		if prefix.Len() >= 42 {
			break
		}
	}
	text := strings.Trim(prefix.String(), "-")
	if text == "" {
		text = "node"
	}
	return text + "-" + hex.EncodeToString(digest[:10])
}

func (i Identity) Labels() (map[string]string, error) {
	values := map[string]string{
		Prefix + "workspace-id": i.WorkspaceID, Prefix + "application-id": i.ApplicationID,
		Prefix + "environment-id": i.EnvironmentID, Prefix + "component": i.Component, Prefix + "release": i.Release,
	}
	for _, value := range values {
		if value == "" || len(validation.IsValidLabelValue(value)) > 0 {
			return nil, fmt.Errorf("invalid managed identity")
		}
	}
	return values, nil
}

// Stamp copies a manifest, rejects spoofed reserved identities and never rewrites selectors.
func Stamp(manifest map[string]any, identity Identity) (map[string]any, error) {
	reserved, err := identity.Labels()
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("invalid manifest")
	}
	var object map[string]any
	if json.Unmarshal(encoded, &object) != nil || object == nil {
		return nil, fmt.Errorf("invalid manifest")
	}
	if err = rejectConflicts(object, reserved); err != nil {
		return nil, err
	}
	if err = stampMetadata(object, reserved); err != nil {
		return nil, err
	}
	var template map[string]any
	switch object["kind"] {
	case "Deployment", "StatefulSet", "DaemonSet", "Job":
		template, err = objectAt(object, "spec", "template")
	case "CronJob":
		job, jobErr := objectAt(object, "spec", "jobTemplate")
		if jobErr != nil {
			return nil, jobErr
		}
		if err = stampMetadata(job, reserved); err != nil {
			return nil, err
		}
		template, err = objectAt(job, "spec", "template")
		if err == nil {
			jobSpec, _ := objectAt(job, "spec")
			if selector, exists := jobSpec["selector"]; exists {
				if err = stampMetadata(template, reserved); err == nil {
					err = validateSelector(selector, template)
				}
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if template != nil {
		if err = stampMetadata(template, reserved); err != nil {
			return nil, err
		}
		if object["kind"] == "Deployment" || object["kind"] == "StatefulSet" || object["kind"] == "DaemonSet" || object["kind"] == "Job" {
			spec, _ := objectAt(object, "spec")
			if selector, exists := spec["selector"]; exists {
				if err = validateSelector(selector, template); err != nil {
					return nil, err
				}
			} else if object["kind"] != "Job" {
				return nil, fmt.Errorf("workload selector is required")
			}
		}
	}
	if object["kind"] == "StatefulSet" {
		spec, _ := objectAt(object, "spec")
		if value, exists := spec["volumeClaimTemplates"]; exists {
			claims, ok := value.([]any)
			if !ok {
				return nil, fmt.Errorf("volumeClaimTemplates must be an array")
			}
			for _, value := range claims {
				claim, ok := value.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("volumeClaimTemplate must be an object")
				}
				if err := stampMetadata(claim, reserved); err != nil {
					return nil, err
				}
			}
		}
	}
	return object, nil
}

func rejectConflicts(value any, reserved map[string]string) error {
	switch candidate := value.(type) {
	case map[string]any:
		for key, item := range candidate {
			if expected, ok := reserved[key]; ok && item != expected {
				return fmt.Errorf("reserved managed identity conflicts: %s", key)
			}
			if err := rejectConflicts(item, reserved); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range candidate {
			if err := rejectConflicts(item, reserved); err != nil {
				return err
			}
		}
	}
	return nil
}

func stampMetadata(object map[string]any, reserved map[string]string) error {
	metadata, exists := object["metadata"]
	if !exists {
		metadata = map[string]any{}
		object["metadata"] = metadata
	}
	m, ok := metadata.(map[string]any)
	if !ok {
		return fmt.Errorf("manifest metadata must be an object")
	}
	values, exists := m["labels"]
	if !exists {
		values = map[string]any{}
		m["labels"] = values
	}
	l, ok := values.(map[string]any)
	if !ok {
		return fmt.Errorf("manifest labels must be an object")
	}
	for key, value := range l {
		text, valid := value.(string)
		if !valid || len(validation.IsQualifiedName(key)) > 0 || len(validation.IsValidLabelValue(text)) > 0 {
			return fmt.Errorf("invalid Kubernetes label")
		}
	}
	for key, value := range reserved {
		l[key] = value
	}
	return nil
}

func objectAt(object map[string]any, keys ...string) (map[string]any, error) {
	for _, key := range keys {
		next, ok := object[key].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("manifest %s must be an object", strings.Join(keys, "."))
		}
		object = next
	}
	return object, nil
}

func validateSelector(value any, template map[string]any) error {
	if _, ok := value.(map[string]any); !ok {
		return fmt.Errorf("workload selector must be an object")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var selector metav1.LabelSelector
	if err = json.Unmarshal(encoded, &selector); err != nil {
		return fmt.Errorf("invalid workload selector")
	}
	compiled, err := metav1.LabelSelectorAsSelector(&selector)
	if err != nil || compiled.Empty() {
		return fmt.Errorf("invalid workload selector")
	}
	metadata, _ := objectAt(template, "metadata", "labels")
	set := labels.Set{}
	for key, value := range metadata {
		if text, ok := value.(string); ok {
			set[key] = text
		}
	}
	if !compiled.Matches(set) {
		return fmt.Errorf("workload selector does not match Pod template labels")
	}
	return nil
}
