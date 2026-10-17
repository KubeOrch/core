package models

import (
	"errors"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// AgentObservedObject is a read-only summary of Kubernetes state. It is never
// used as desired state or passed to an applier. Spec, data and free-form
// messages are deliberately absent from the contract.
type AgentObservedObject struct {
	Rollout         *AgentRolloutProjection `json:"rollout,omitempty" bson:"rollout,omitempty"`
	GroupVersion    string                  `json:"groupVersion" bson:"group_version"`
	Resource        string                  `json:"resource" bson:"resource"`
	Namespace       string                  `json:"namespace" bson:"namespace"`
	Name            string                  `json:"name" bson:"name"`
	UID             string                  `json:"uid,omitempty" bson:"uid,omitempty"`
	ResourceVersion string                  `json:"resourceVersion,omitempty" bson:"resource_version,omitempty"`
	Labels          map[string]string       `json:"labels,omitempty" bson:"labels,omitempty"`
	Annotations     map[string]string       `json:"annotations,omitempty" bson:"annotations,omitempty"`
	Fields          map[string]any          `json:"fields,omitempty" bson:"fields,omitempty"`
	ObservedAt      time.Time               `json:"observedAt" bson:"observed_at"`
}

type AgentObservationEvent struct {
	Type   string              `json:"type" bson:"type"`
	Object AgentObservedObject `json:"object" bson:"object"`
}

type AgentObservationBatch struct {
	RolloutCoverage *AgentRolloutCoverage `json:"rolloutCoverage,omitempty"`
	WorkspaceID     string                `json:"workspaceId"`
	EnvironmentID   string                `json:"environmentId"`
	Capability      string                `json:"capability"`
	Sequence        uint64                `json:"sequence"`
	// Snapshot replaces the source projection. An empty snapshot is valid and
	// clears resources no longer present after a watch reconnect.
	Snapshot bool                    `json:"snapshot"`
	Events   []AgentObservationEvent `json:"events"`
}

type AgentObservedState struct {
	RolloutCoverage *AgentRolloutCoverage `json:"-" bson:"rollout_coverage,omitempty"`
	ID              primitive.ObjectID    `json:"id" bson:"_id"`
	WorkspaceID     primitive.ObjectID    `json:"workspaceId" bson:"workspace_id"`
	EnvironmentID   primitive.ObjectID    `json:"environmentId" bson:"environment_id"`
	RegistrationID  primitive.ObjectID    `json:"registrationId" bson:"registration_id"`
	SessionID       primitive.ObjectID    `json:"-" bson:"session_id"`
	Sequence        uint64                `json:"-" bson:"sequence"`
	Revision        uint64                `json:"-" bson:"revision"`
	Objects         []AgentObservedObject `json:"objects" bson:"objects"`
	ReceivedAt      time.Time             `json:"receivedAt" bson:"received_at"`
	Stale           bool                  `json:"stale" bson:"-"`
	Connected       bool                  `json:"connected" bson:"-"`
}

const MaxObservedObjects = 1024

var ErrAgentObservationReplay = errors.New("observation sequence replay")
var ErrObservationLimit = errors.New("observation projection limit exceeded")

// ApplyObservationEvents computes a bounded replacement projection. Stores
// call it while holding a lock or optimistic revision guard.
func ApplyObservationEvents(previous AgentObservedState, incoming AgentObservedState, events []AgentObservationEvent, snapshot bool) (AgentObservedState, error) {
	if previous.SessionID == incoming.SessionID && previous.Sequence >= incoming.Sequence {
		return incoming, ErrAgentObservationReplay
	}
	objects := map[string]AgentObservedObject{}
	key := func(object AgentObservedObject) string {
		return object.GroupVersion + "/" + object.Resource + "/" + object.Namespace + "/" + object.Name
	}
	if !snapshot {
		for _, object := range previous.Objects {
			objects[key(object)] = object
		}
	}
	for _, event := range events {
		if event.Type == "DELETED" {
			delete(objects, key(event.Object))
		} else {
			objects[key(event.Object)] = event.Object
		}
	}
	if len(objects) > MaxObservedObjects {
		return incoming, ErrObservationLimit
	}
	incoming.Objects = make([]AgentObservedObject, 0, len(objects))
	for _, object := range objects {
		incoming.Objects = append(incoming.Objects, object)
	}
	sort.Slice(incoming.Objects, func(i, j int) bool { return key(incoming.Objects[i]) < key(incoming.Objects[j]) })
	incoming.Revision = previous.Revision + 1
	return incoming, nil
}
