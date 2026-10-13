package middleware

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"strings"
)

func (a WorkspaceAuthorization) NamespaceRestricted() bool {
	return a.accessScope != nil || a.token != nil && a.token.Namespaces != nil
}
func (a WorkspaceAuthorization) Restricted() bool {
	return a.accessScope != nil || a.token != nil && (len(a.token.EnvironmentIDs) > 0 || a.token.Namespaces != nil)
}
func (a WorkspaceAuthorization) AllowsEnvironment(id primitive.ObjectID) bool {
	if !a.accessScope.AllowsEnvironment(id) {
		return false
	}
	if a.token != nil && len(a.token.EnvironmentIDs) > 0 {
		return tokenEnvironmentAllowed(*a.token, id)
	}
	return true
}
func (a WorkspaceAuthorization) AllowsNamespace(id primitive.ObjectID, namespace string) bool {
	if !a.AllowsEnvironment(id) || !a.accessScope.AllowsNamespace(id, namespace) {
		return false
	}
	if a.token != nil && a.token.Namespaces != nil {
		if models.ValidateNamespaceRestrictions(a.token.Namespaces) != nil {
			return false
		}
		for _, ns := range a.token.Namespaces {
			if ns == namespace {
				return true
			}
		}
		return false
	}
	return true
}

// RefreshWorkspaceAuthorization reloads membership before every streamed result.
// A missing/disabled/narrowed membership or lookup failure must stop delivery.
// Token streams additionally require current token reauthentication by their owner;
// current scoped inventory reads are nonstreaming and never cache authorization.
func RefreshWorkspaceAuthorization(ctx context.Context, resolver WorkspaceMembershipResolver) (WorkspaceAuthorization, error) {
	a, ok := WorkspaceAuthorizationFromContext(ctx)
	if !ok || resolver == nil {
		return WorkspaceAuthorization{}, errors.New("workspace authorization unavailable")
	}
	m, found, err := resolver.FindMembership(ctx, a.workspaceID, a.userID)
	if err != nil {
		return WorkspaceAuthorization{}, err
	}
	if !found || m.ID != a.membershipID || m.WorkspaceID != a.workspaceID || m.UserID != a.userID || m.Status != models.MembershipStatusActive || !m.Role.IsValid() {
		return WorkspaceAuthorization{}, errors.New("workspace membership no longer active")
	}
	a.role = m.Role
	a.accessScope = m.AccessScope
	a.scopeRevision = m.AccessScopeRevision
	return a, nil
}

// AllowsDesiredState checks every supported managed node, including raw manifest
// metadata and template values. Unknown attribution fails closed. Empty drafts
// contain no namespace data and are safe to create/read.
func (a WorkspaceAuthorization) AllowsDesiredState(environment primitive.ObjectID, state map[string]any) bool {
	if !a.AllowsEnvironment(environment) {
		return false
	}
	if !a.Restricted() {
		return true
	}
	if len(state) == 0 {
		return true
	}
	for key := range state {
		switch key {
		case "nodes", "edges", "workspaceId", "applicationId", "environmentId":
		default:
			return false
		}
	}
	for key, expected := range map[string]string{"workspaceId": a.workspaceID.Hex(), "environmentId": environment.Hex()} {
		if value, present := state[key]; present && value != expected {
			return false
		}
	}
	nodes, exists := state["nodes"]
	if !exists {
		return false
	}
	encoded, err := normalizeNodes(nodes)
	if err != nil {
		return false
	}
	if edges, present := state["edges"]; present {
		items, err := normalizeNodes(edges)
		if err != nil {
			return false
		}
		for _, edge := range items {
			for key, value := range edge {
				switch key {
				case "id", "source", "target", "sourceHandle", "targetHandle", "type":
					if _, ok := value.(string); !ok {
						return false
					}
				default:
					return false
				}
			}
		}
	}
	supported := map[string]string{"deployment": "Deployment", "statefulset": "StatefulSet", "daemonset": "DaemonSet", "job": "Job", "cronjob": "CronJob", "service": "Service", "ingress": "Ingress", "configmap": "ConfigMap", "secret": "Secret", "persistentvolumeclaim": "PersistentVolumeClaim", "hpa": "HorizontalPodAutoscaler", "networkpolicy": "NetworkPolicy"}
	for _, node := range encoded {
		for key := range node {
			switch key {
			case "id", "type", "position", "data":
			default:
				return false
			}
		}
		if id, present := node["id"]; present {
			text, ok := id.(string)
			if !ok || text == "" || len(text) > 1024 {
				return false
			}
		}
		if position, present := node["position"]; present {
			values, ok := position.(map[string]any)
			if !ok || len(values) != 2 {
				return false
			}
			if _, ok := values["x"].(float64); !ok {
				return false
			}
			if _, ok := values["y"].(float64); !ok {
				return false
			}
		}
		nodeType, validType := node["type"].(string)
		expectedKind, supportedType := supported[nodeType]
		if !validType || !supportedType {
			return false
		}
		data, ok := node["data"].(map[string]any)
		if !ok {
			return false
		}
		for key := range data {
			switch key {
			case "manifest", "templateValues", "label":
			default:
				return false
			}
		}
		if label, present := data["label"]; present {
			if _, ok := label.(string); !ok {
				return false
			}
		}
		manifest, raw := data["manifest"].(map[string]any)
		values, templated := data["templateValues"].(map[string]any)
		if raw == templated {
			return false
		}
		namespace := "default"
		if raw {
			version, _ := manifest["apiVersion"].(string)
			versions := map[string]string{"deployment": "apps/v1", "statefulset": "apps/v1", "daemonset": "apps/v1", "job": "batch/v1", "cronjob": "batch/v1", "service": "v1", "ingress": "networking.k8s.io/v1", "configmap": "v1", "secret": "v1", "persistentvolumeclaim": "v1", "hpa": "autoscaling/v2", "networkpolicy": "networking.k8s.io/v1"}
			if version != versions[nodeType] && !(nodeType == "hpa" && version == "autoscaling/v1") {
				return false
			}
			if manifest["kind"] != expectedKind {
				return false
			}
			metadata, ok := manifest["metadata"].(map[string]any)
			if !ok {
				return false
			}
			if value, present := metadata["namespace"]; present {
				ns, valid := value.(string)
				if !valid {
					return false
				}
				namespace = ns
			}
		}
		if templated {
			if _, alias := values["namespace"]; alias {
				return false
			}
			if value, present := values["Namespace"]; present {
				ns, valid := value.(string)
				if !valid {
					return false
				}
				namespace = ns
			}
		}
		if !a.AllowsNamespace(environment, namespace) || !namespaceFieldsAllowed(a, environment, node) {
			return false
		}
	}
	return namespaceFieldsAllowed(a, environment, state)
}
func namespaceFieldsAllowed(a WorkspaceAuthorization, environment primitive.ObjectID, value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if strings.EqualFold(key, "namespace") {
				ns, ok := item.(string)
				if !ok || !a.AllowsNamespace(environment, ns) {
					return false
				}
			}
			if !namespaceFieldsAllowed(a, environment, item) {
				return false
			}
		}
	case []any:
		for _, item := range v {
			if !namespaceFieldsAllowed(a, environment, item) {
				return false
			}
		}
	}
	return true
}

func (a WorkspaceAuthorization) AllowsApplicationState(environment, application primitive.ObjectID, state map[string]any) bool {
	if value, present := state["applicationId"]; a.Restricted() && present && value != application.Hex() {
		return false
	}
	return a.AllowsDesiredState(environment, state)
}
