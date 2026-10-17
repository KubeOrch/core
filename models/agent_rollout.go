package models

import (
	"k8s.io/apimachinery/pkg/util/validation"
	"time"
)

const AgentRolloutCapability = "rollouts.read"
const AgentRolloutMaxReplicaSets = 32
const AgentRolloutMaxBytes = 64 * 1024

type AgentRolloutCondition struct {
	Type       string `json:"type" bson:"type"`
	Status     string `json:"status" bson:"status"`
	ReasonCode string `json:"reasonCode" bson:"reason_code"`
}
type AgentRolloutOwner struct {
	Kind string `json:"kind" bson:"kind"`
	Name string `json:"name" bson:"name"`
	UID  string `json:"uid" bson:"uid"`
}
type AgentRolloutProjection struct {
	SchemaVersion       string                  `json:"schemaVersion" bson:"schema_version"`
	Kind                string                  `json:"kind" bson:"kind"`
	Generation          int64                   `json:"generation" bson:"generation"`
	ObservedGeneration  int64                   `json:"observedGeneration" bson:"observed_generation"`
	Revision            *int64                  `json:"revision,omitempty" bson:"revision,omitempty"`
	DesiredReplicas     int64                   `json:"desiredReplicas" bson:"desired_replicas"`
	Replicas            int64                   `json:"replicas" bson:"replicas"`
	ReadyReplicas       int64                   `json:"readyReplicas" bson:"ready_replicas"`
	AvailableReplicas   int64                   `json:"availableReplicas" bson:"available_replicas"`
	UpdatedReplicas     *int64                  `json:"updatedReplicas,omitempty" bson:"updated_replicas,omitempty"`
	UnavailableReplicas *int64                  `json:"unavailableReplicas,omitempty" bson:"unavailable_replicas,omitempty"`
	Paused              *bool                   `json:"paused,omitempty" bson:"paused,omitempty"`
	Deleting            bool                    `json:"deleting" bson:"deleting"`
	ControllerOwner     *AgentRolloutOwner      `json:"controllerOwner,omitempty" bson:"controller_owner,omitempty"`
	Conditions          []AgentRolloutCondition `json:"conditions" bson:"conditions"`
}
type AgentRolloutCoverage struct {
	SchemaVersion string          `json:"schemaVersion" bson:"schema_version"`
	Complete      bool            `json:"complete" bson:"complete"`
	Resources     []AgentResource `json:"resources" bson:"resources"`
}

func RolloutResources() []AgentResource {
	return []AgentResource{{Group: "apps", Version: "v1", Resource: "deployments"}, {Group: "apps", Version: "v1", Resource: "replicasets"}}
}
func (c *AgentRolloutCoverage) Valid() bool {
	if c == nil || c.SchemaVersion != "kubeorch.rollout-coverage.v1" || !c.Complete || len(c.Resources) != 2 {
		return false
	}
	seen := map[AgentResource]bool{}
	for _, r := range c.Resources {
		if r.Group != "apps" || r.Version != "v1" || (r.Resource != "deployments" && r.Resource != "replicasets") || seen[r] {
			return false
		}
		seen[r] = true
	}
	return true
}
func (r *AgentRolloutProjection) Valid() bool {
	if r == nil || r.SchemaVersion != "kubeorch.rollout-object.v1" || (r.Kind != "Deployment" && r.Kind != "ReplicaSet") || r.Generation < 1 || r.Generation > 9000000000000000 || r.ObservedGeneration < 0 || r.ObservedGeneration > 9000000000000000 || r.Conditions == nil || len(r.Conditions) > 3 {
		return false
	}
	if r.Revision != nil && (*r.Revision < 1 || *r.Revision > 9000000000000000) {
		return false
	}
	for _, n := range []int64{r.DesiredReplicas, r.Replicas, r.ReadyReplicas, r.AvailableReplicas} {
		if n < 0 || n > 1000000 {
			return false
		}
	}
	if r.Kind == "Deployment" {
		if r.UpdatedReplicas == nil || r.UnavailableReplicas == nil || r.Paused == nil || r.ControllerOwner != nil {
			return false
		}
		for _, n := range []*int64{r.UpdatedReplicas, r.UnavailableReplicas} {
			if *n < 0 || *n > 1000000 {
				return false
			}
		}
	} else {
		if r.UpdatedReplicas != nil || r.UnavailableReplicas != nil || r.Paused != nil {
			return false
		}
		if r.ControllerOwner != nil && (r.ControllerOwner.Kind != "Deployment" || len(validation.IsDNS1123Subdomain(r.ControllerOwner.Name)) > 0 || !validRolloutUID(r.ControllerOwner.UID)) {
			return false
		}
	}
	seen := map[string]bool{}
	for _, c := range r.Conditions {
		if seen[c.Type] || !enum(c.Status, "True", "False", "Unknown") || !enum(c.ReasonCode, "NewReplicaSetCreated", "FoundNewReplicaSet", "ReplicaSetUpdated", "NewReplicaSetAvailable", "ProgressDeadlineExceeded", "ReplicaSetCreateError", "DeploymentPaused", "DeploymentResumed", "MinimumReplicasAvailable", "MinimumReplicasUnavailable", "FailedCreate", "FailedDelete", "Unknown") {
			return false
		}
		seen[c.Type] = true
		if r.Kind == "ReplicaSet" && c.Type != "ReplicaFailure" || r.Kind == "Deployment" && !enum(c.Type, "Progressing", "Available", "ReplicaFailure") {
			return false
		}
	}
	return true
}
func validRolloutUID(uid string) bool {
	s := AgentEvidenceSource{RegistrationID: "111111111111111111111111", SessionID: "111111111111111111111111", WorkspaceID: "111111111111111111111111", EnvironmentID: "111111111111111111111111", Namespace: "default", Resource: AgentEvidenceResource{Version: "v1", Resource: "pods", Name: "valid", UID: uid}}
	s.ResourceID = EvidenceResourceID(s.Resource, s.Namespace)
	return s.Valid()
}
func (s AgentEvidenceSource) ValidDeployment() bool {
	if s.Resource.Group != "apps" || s.Resource.Version != "v1" || s.Resource.Resource != "deployments" || s.ResourceID != EvidenceResourceID(s.Resource, s.Namespace) {
		return false
	}
	s.Resource.Group = ""
	s.Resource.Resource = "pods"
	s.ResourceID = EvidenceResourceID(s.Resource, s.Namespace)
	return s.Valid()
}

type AgentRolloutResourceFacts struct {
	ResourceID string                  `json:"resourceId"`
	Name       string                  `json:"name"`
	UID        string                  `json:"uid"`
	ObservedAt time.Time               `json:"observedAt"`
	Facts      *AgentRolloutProjection `json:"facts,omitempty"`
}
type AgentRolloutAssessment struct {
	State        string   `json:"state"`
	Reasons      []string `json:"reasons"`
	ScaledToZero bool     `json:"scaledToZero"`
}
type AgentRolloutResponse struct {
	SchemaVersion        string                      `json:"schemaVersion"`
	Source               AgentEvidenceSource         `json:"source"`
	ReceivedAt           time.Time                   `json:"receivedAt"`
	SnapshotRevision     uint64                      `json:"snapshotRevision"`
	Availability         string                      `json:"availability"`
	Coverage             *AgentRolloutCoverage       `json:"coverage,omitempty"`
	Assessment           AgentRolloutAssessment      `json:"assessment"`
	Deployment           AgentRolloutResourceFacts   `json:"deployment"`
	ReplicaSets          []AgentRolloutResourceFacts `json:"replicaSets"`
	CurrentReplicaSetUID string                      `json:"currentReplicaSetUid,omitempty"`
	Boundaries           []string                    `json:"boundaries"`
}
