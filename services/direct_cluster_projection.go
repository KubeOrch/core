package services

import (
	"bytes"
	"encoding/json"
	"io"
	"time"

	"github.com/KubeOrch/core/models"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Spec, data, conditions, container state, messages and arbitrary status maps
// are absent from the decoder, not redacted after being exposed to callers.
type directClusterObject struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name            string            `json:"name"`
		Namespace       string            `json:"namespace"`
		UID             string            `json:"uid"`
		ResourceVersion string            `json:"resourceVersion"`
		Generation      *int64            `json:"generation"`
		Labels          map[string]string `json:"labels"`
		Annotations     map[string]string `json:"annotations"`
	} `json:"metadata"`
	Status struct {
		Phase               string `json:"phase"`
		Replicas            *int64 `json:"replicas"`
		ReadyReplicas       *int64 `json:"readyReplicas"`
		AvailableReplicas   *int64 `json:"availableReplicas"`
		UpdatedReplicas     *int64 `json:"updatedReplicas"`
		UnavailableReplicas *int64 `json:"unavailableReplicas"`
		ObservedGeneration  *int64 `json:"observedGeneration"`
		Succeeded           *int64 `json:"succeeded"`
		Failed              *int64 `json:"failed"`
		Active              *int64 `json:"active"`
	} `json:"status"`
}

type directClusterList struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
	Items []directClusterObject `json:"items"`
}

func directClusterProject(item directClusterObject, kind directClusterKind, namespace string, observedAt time.Time) (models.AgentObservedObject, error) {
	if (item.APIVersion != "" && item.APIVersion != kind.groupVersion) || (item.Kind != "" && item.Kind != kind.kind) || item.Metadata.Namespace != namespace || len(validation.IsDNS1123Subdomain(item.Metadata.Name)) != 0 || !directClusterOpaqueIdentity.MatchString(item.Metadata.UID) || !directClusterOpaqueIdentity.MatchString(item.Metadata.ResourceVersion) {
		return models.AgentObservedObject{}, ErrDirectClusterTransportUnavailable
	}
	fields := map[string]any{}
	counts := map[string]*int64{"generation": item.Metadata.Generation}
	switch kind.resource {
	case "pods":
		phase := item.Status.Phase
		if phase == "" {
			phase = "Unknown"
		}
		if !observationContains([]string{"Pending", "Running", "Succeeded", "Failed", "Unknown"}, phase) {
			return models.AgentObservedObject{}, ErrDirectClusterTransportUnavailable
		}
		fields["phase"] = phase
	case "deployments":
		counts["replicas"] = item.Status.Replicas
		counts["readyReplicas"] = item.Status.ReadyReplicas
		counts["availableReplicas"] = item.Status.AvailableReplicas
		counts["updatedReplicas"] = item.Status.UpdatedReplicas
		counts["unavailableReplicas"] = item.Status.UnavailableReplicas
		counts["observedGeneration"] = item.Status.ObservedGeneration
	case "jobs":
		counts["active"] = item.Status.Active
		counts["succeeded"] = item.Status.Succeeded
		counts["failed"] = item.Status.Failed
		counts["observedGeneration"] = item.Status.ObservedGeneration
	}
	for key, value := range counts {
		if value != nil {
			maxValue := int64(2147483647)
			if key == "generation" || key == "observedGeneration" {
				maxValue = 9007199254740991
			}
			if *value < 0 || *value > maxValue {
				return models.AgentObservedObject{}, ErrDirectClusterTransportUnavailable
			}
			fields[key] = *value
		}
	}
	// Preserve raw ownership metadata only until the caller applies the scope
	// exclusion. Redaction may drop an oversized conflicting label, so that
	// exclusion must inspect the original finite metadata first.
	object := models.AgentObservedObject{GroupVersion: kind.groupVersion, Resource: kind.resource, Namespace: namespace, Name: item.Metadata.Name, UID: item.Metadata.UID, ResourceVersion: item.Metadata.ResourceVersion, Fields: fields}
	object = RedactAgentObservedObject(object, observedAt)
	object.Labels, object.Annotations = item.Metadata.Labels, item.Metadata.Annotations
	return object, nil
}

// Reject duplicate keys (including ignored raw spec/status keys), excessive
// nesting and trailing JSON instead of depending on last-key-wins decoding.
func directClusterUniqueJSON(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value func(int) bool
	value = func(depth int) bool {
		if depth > 64 {
			return false
		}
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		delimiter, compound := token.(json.Delim)
		if !compound {
			return true
		}
		switch delimiter {
		case '{':
			keys := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				name, ok := key.(string)
				if err != nil || !ok || keys[name] {
					return false
				}
				keys[name] = true
				if !value(depth + 1) {
					return false
				}
			}
			end, err := decoder.Token()
			return err == nil && end == json.Delim('}')
		case '[':
			for decoder.More() {
				if !value(depth + 1) {
					return false
				}
			}
			end, err := decoder.Token()
			return err == nil && end == json.Delim(']')
		default:
			return false
		}
	}
	if !value(0) {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}
