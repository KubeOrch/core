package middleware

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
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
	nodes, exists := state["nodes"]
	if !exists {
		return false
	}
	encoded, err := normalizeNodes(nodes)
	if err != nil {
		return false
	}
	for _, node := range encoded {
		data, ok := node["data"].(map[string]any)
		if !ok {
			return false
		}
		manifest, raw := data["manifest"].(map[string]any)
		values, templated := data["templateValues"].(map[string]any)
		if raw == templated {
			return false
		}
		namespace := "default"
		if raw {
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
			if value, present := values["namespace"]; present {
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
			if key == "namespace" {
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
