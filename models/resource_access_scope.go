package models

import (
	"fmt"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/apimachinery/pkg/util/validation"
)

// A nil scope preserves legacy unrestricted membership. A present empty scope
// grants nothing. Namespaces are literal DNS labels; there is no wildcard syntax.
type ResourceAccessScope struct {
	Environments []EnvironmentNamespaceGrant `json:"environments" bson:"environments"`
}
type EnvironmentNamespaceGrant struct {
	EnvironmentID string   `json:"environmentId" bson:"environment_id"`
	Namespaces    []string `json:"namespaces" bson:"namespaces"`
}

func ValidateNamespaceRestrictions(namespaces []string) error {
	if len(namespaces) == 0 || len(namespaces) > 100 {
		return fmt.Errorf("namespaces must contain 1 to 100 literal names")
	}
	seen := map[string]bool{}
	for _, ns := range namespaces {
		if len(validation.IsDNS1123Label(ns)) > 0 || seen[ns] {
			return fmt.Errorf("namespaces must contain unique Kubernetes DNS labels")
		}
		seen[ns] = true
	}
	return nil
}
func (s *ResourceAccessScope) Validate() error {
	if s == nil {
		return nil
	}
	if len(s.Environments) > 100 {
		return fmt.Errorf("too many environments")
	}
	seen := map[string]bool{}
	for _, grant := range s.Environments {
		id, err := primitive.ObjectIDFromHex(grant.EnvironmentID)
		if err != nil || id.IsZero() || id.Hex() != grant.EnvironmentID || seen[grant.EnvironmentID] {
			return fmt.Errorf("environment IDs must be unique canonical nonzero identifiers")
		}
		seen[grant.EnvironmentID] = true
		if err = ValidateNamespaceRestrictions(grant.Namespaces); err != nil {
			return err
		}
	}
	return nil
}
func (s *ResourceAccessScope) AllowsEnvironment(id primitive.ObjectID) bool {
	if id.IsZero() {
		return false
	}
	if s == nil {
		return true
	}
	if s.Validate() != nil {
		return false
	}
	for _, g := range s.Environments {
		if g.EnvironmentID == id.Hex() {
			return true
		}
	}
	return false
}
func (s *ResourceAccessScope) AllowsNamespace(id primitive.ObjectID, ns string) bool {
	if !s.AllowsEnvironment(id) || len(validation.IsDNS1123Label(ns)) > 0 {
		return false
	}
	if s == nil {
		return true
	}
	for _, g := range s.Environments {
		if g.EnvironmentID == id.Hex() {
			for _, n := range g.Namespaces {
				if n == ns {
					return true
				}
			}
		}
	}
	return false
}
