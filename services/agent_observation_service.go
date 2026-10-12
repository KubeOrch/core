package services

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var (
	ErrObservationScope   = errors.New("observation scope denied")
	ErrObservationInvalid = errors.New("invalid observation")
	ErrObservationLimit   = models.ErrObservationLimit
)

const MaxObservedObjects = models.MaxObservedObjects

type AgentObservationStore interface {
	// Apply must atomically reject replayed sequence numbers for the current
	// session and replace/update only the given registered source projection.
	Apply(context.Context, models.AgentObservedState, []models.AgentObservationEvent, bool) (models.AgentObservedState, error)
	Get(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID) (models.AgentObservedState, error)
}

type AgentObservationService struct {
	agents     AgentStore
	store      AgentObservationStore
	now        func() time.Time
	staleAfter time.Duration
}

func NewAgentObservationService(agents AgentStore, store AgentObservationStore) *AgentObservationService {
	return &AgentObservationService{agents: agents, store: store, now: time.Now, staleAfter: 2 * time.Minute}
}

// Authenticate verifies the bearer against the current registration/session;
// the transport handler additionally verifies mTLS certificate identity.
func (s *AgentObservationService) Authenticate(sessionID primitive.ObjectID, credential string) (models.AgentSession, models.AgentRegistration, error) {
	session, ok := s.agents.AuthenticateSession(sessionID, credential)
	if !ok {
		return session, models.AgentRegistration{}, ErrAgentNotFound
	}
	registration, ok := s.agents.GetRegistration(session.RegistrationID)
	if !ok {
		return session, registration, ErrAgentNotFound
	}
	if registration.Status != models.AgentActive || session.RevokedAt != nil {
		return session, registration, ErrAgentRevoked
	}
	if !session.ExpiresAt.After(s.now()) {
		return session, registration, ErrAgentExpired
	}
	if registration.WorkspaceID != session.WorkspaceID || !observationContains(registration.Capabilities, "observe") || !observationContains(session.Capabilities, "observe") {
		return session, registration, ErrAgentCapability
	}
	return session, registration, nil
}

func (s *AgentObservationService) Ingest(ctx context.Context, sessionID primitive.ObjectID, credential string, batch models.AgentObservationBatch) (models.AgentObservedState, error) {
	session, registration, err := s.Authenticate(sessionID, credential)
	if err != nil {
		return models.AgentObservedState{}, err
	}
	workspace, werr := primitive.ObjectIDFromHex(batch.WorkspaceID)
	environment, eerr := primitive.ObjectIDFromHex(batch.EnvironmentID)
	if werr != nil || eerr != nil || environment.IsZero() || registration.EnvironmentID.IsZero() || workspace != registration.WorkspaceID || environment != registration.EnvironmentID || registration.Namespace == "" || batch.Capability != "observe" {
		return models.AgentObservedState{}, ErrObservationScope
	}
	if batch.Sequence == 0 || batch.Sequence > math.MaxInt64 || len(batch.Events) > MaxObservedObjects {
		return models.AgentObservedState{}, ErrObservationInvalid
	}
	now := s.now().UTC()
	events := make([]models.AgentObservationEvent, len(batch.Events))
	for i, event := range batch.Events {
		if event.Type != "ADDED" && event.Type != "MODIFIED" && event.Type != "DELETED" {
			return models.AgentObservedState{}, ErrObservationInvalid
		}
		if event.Object.Namespace != registration.Namespace || !observationResourceAllowed(event.Object.GroupVersion, event.Object.Resource) {
			return models.AgentObservedState{}, ErrObservationScope
		}
		if event.Object.Name == "" || len(event.Object.Name) > 253 || strings.ContainsAny(event.Object.Name, " /\\\n\r") || len(event.Object.UID) > 128 || len(event.Object.ResourceVersion) > 128 {
			return models.AgentObservedState{}, ErrObservationInvalid
		}
		events[i] = models.AgentObservationEvent{Type: event.Type, Object: RedactAgentObservedObject(event.Object, now)}
	}
	state := models.AgentObservedState{ID: registration.ID, RegistrationID: registration.ID, WorkspaceID: workspace, EnvironmentID: environment, SessionID: session.ID, Sequence: batch.Sequence, ReceivedAt: now, Connected: true}
	result, err := s.store.Apply(ctx, state, events, batch.Snapshot)
	if errors.Is(err, models.ErrAgentObservationReplay) {
		return result, ErrAgentReplay
	}
	return result, err
}

// Get is for a caller that has already passed workspace/environment
// authorization. It marks revoked, expired, or old source data disconnected.
func (s *AgentObservationService) Get(ctx context.Context, workspace, environment, registration primitive.ObjectID) (models.AgentObservedState, error) {
	state, err := s.store.Get(ctx, workspace, environment, registration)
	if err != nil {
		return state, err
	}
	session, sessionOK := s.agents.GetSession(state.SessionID)
	reg, registrationOK := s.agents.GetRegistration(registration)
	state.Stale = s.now().Sub(state.ReceivedAt) > s.staleAfter
	state.Connected = sessionOK && registrationOK && reg.Status == models.AgentActive && session.RevokedAt == nil && session.ExpiresAt.After(s.now()) && !state.Stale
	if !state.Connected {
		state.Stale = true
	}
	return state, nil
}

func observationContains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}
func observationResourceAllowed(groupVersion, resource string) bool {
	switch groupVersion {
	case "v1":
		return observationContains([]string{"pods", "services", "configmaps", "secrets", "persistentvolumeclaims", "endpoints", "events"}, resource)
	case "apps/v1":
		return observationContains([]string{"deployments", "replicasets", "statefulsets", "daemonsets"}, resource)
	case "batch/v1":
		return observationContains([]string{"jobs", "cronjobs"}, resource)
	case "networking.k8s.io/v1":
		return resource == "ingresses"
	default:
		return false
	}
}

// RedactAgentObservedObject repeats Agent's positive allowlist at the trust
// boundary. A malicious or old agent cannot smuggle arbitrary data/spec/maps.
func RedactAgentObservedObject(in models.AgentObservedObject, now time.Time) models.AgentObservedObject {
	out := models.AgentObservedObject{GroupVersion: in.GroupVersion, Resource: in.Resource, Namespace: in.Namespace, Name: in.Name, UID: in.UID, ResourceVersion: in.ResourceVersion, ObservedAt: now, Fields: map[string]any{}}
	for _, key := range []string{"replicas", "readyReplicas", "availableReplicas", "updatedReplicas", "unavailableReplicas", "observedGeneration", "succeeded", "failed", "active", "generation"} {
		var value int64
		valid := false
		switch n := in.Fields[key].(type) {
		case int:
			value, valid = int64(n), n >= 0
		case int64:
			value, valid = n, n >= 0
		case float64:
			if n >= 0 && n < float64(math.MaxInt64) && n == math.Trunc(n) {
				value, valid = int64(n), true
			}
		}
		if valid {
			out.Fields[key] = value
		}
	}
	if phase, ok := in.Fields["phase"].(string); ok && observationContains([]string{"Pending", "Running", "Succeeded", "Failed", "Unknown", "Bound", "Available", "Released", "Lost", "Active", "Terminating"}, phase) {
		out.Fields["phase"] = phase
	}
	for key, value := range in.Labels {
		if observationContains([]string{"kubeorch.io/workspace-id", "kubeorch.io/component", "kubeorch.io/release", "kubeorch_io_workspace_id", "kubeorch_io_application_id", "kubeorch_io_environment_id", "kubeorch_io_component", "kubeorch_io_release", "app", "app.kubernetes.io/name", "app.kubernetes.io/instance", "app.kubernetes.io/version", "app.kubernetes.io/component", "app.kubernetes.io/part-of", "app.kubernetes.io/managed-by", "kubeorch.io/application-id", "kubeorch.io/environment-id"}, key) && len(value) <= 63 && !strings.ContainsAny(value, "\n\r") {
			if out.Labels == nil {
				out.Labels = map[string]string{}
			}
			out.Labels[key] = value
		}
	}
	for key, value := range in.Annotations {
		if observationContains([]string{"kubeorch.io/application-id", "kubeorch.io/environment-id", "kubernetes.io/ingress.class"}, key) && len(value) <= 253 && !strings.ContainsAny(value, "\n\r") {
			if out.Annotations == nil {
				out.Annotations = map[string]string{}
			}
			out.Annotations[key] = value
		}
	}
	return out
}
