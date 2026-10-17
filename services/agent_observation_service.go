package services

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/google/uuid"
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

// Authenticate is for internal callers already operating on the agent's
// authenticated session. HTTP handlers must use AuthenticateContext with the
// verified certificate registration identity.
func (s *AgentObservationService) Authenticate(sessionID primitive.ObjectID, credential string) (models.AgentSession, models.AgentRegistration, error) {
	return s.AuthenticateContext(context.Background(), sessionID, primitive.NilObjectID, credential)
}
func (s *AgentObservationService) AuthenticateContext(ctx context.Context, sessionID, identity primitive.ObjectID, credential string) (models.AgentSession, models.AgentRegistration, error) {
	persistence, ok := s.agents.(AgentPersistence)
	if !ok {
		return models.AgentSession{}, models.AgentRegistration{}, ErrAgentPersistence
	}
	if identity.IsZero() {
		session, found, err := persistence.AuthenticateSessionContext(ctx, sessionID, credential)
		if err != nil {
			return session, models.AgentRegistration{}, ErrAgentPersistence
		}
		if !found {
			return session, models.AgentRegistration{}, ErrAgentNotFound
		}
		identity = session.RegistrationID
	}
	session, registration, err := NewAgentRegistrationService(s.agents).AuthorizeSessionContext(ctx, sessionID, identity, credential)
	if err != nil {
		return session, registration, err
	}
	if registration.WorkspaceID != session.WorkspaceID || registration.EnvironmentID != session.EnvironmentID || registration.Namespace != session.Namespace || !observationContains(registration.Capabilities, "observe") || !observationContains(session.Capabilities, "observe") {
		return session, registration, ErrAgentCapability
	}
	return session, registration, nil
}

func (s *AgentObservationService) IngestMTLS(ctx context.Context, sessionID, identity primitive.ObjectID, credential string, batch models.AgentObservationBatch) (models.AgentObservedState, error) {
	if identity.IsZero() {
		return models.AgentObservedState{}, ErrAgentNotFound
	}
	session, registration, err := s.AuthenticateContext(ctx, sessionID, identity, credential)
	if err != nil {
		return models.AgentObservedState{}, err
	}
	return s.ingestAuthorized(ctx, session, registration, batch)
}
func (s *AgentObservationService) Ingest(ctx context.Context, sessionID primitive.ObjectID, credential string, batch models.AgentObservationBatch) (models.AgentObservedState, error) {
	session, registration, err := s.AuthenticateContext(ctx, sessionID, primitive.NilObjectID, credential)
	if err != nil {
		return models.AgentObservedState{}, err
	}
	return s.ingestAuthorized(ctx, session, registration, batch)
}
func (s *AgentObservationService) ingestAuthorized(ctx context.Context, session models.AgentSession, registration models.AgentRegistration, batch models.AgentObservationBatch) (models.AgentObservedState, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	workspace, werr := primitive.ObjectIDFromHex(batch.WorkspaceID)
	environment, eerr := primitive.ObjectIDFromHex(batch.EnvironmentID)
	if werr != nil || eerr != nil || environment.IsZero() || registration.EnvironmentID.IsZero() || workspace != registration.WorkspaceID || environment != registration.EnvironmentID || registration.Namespace == "" || batch.Capability != "observe" {
		return models.AgentObservedState{}, ErrObservationScope
	}
	if batch.Sequence == 0 || batch.Sequence > math.MaxInt64 || len(batch.Events) > MaxObservedObjects {
		return models.AgentObservedState{}, ErrObservationInvalid
	}
	now := s.now().UTC()
	effectiveResources := effectiveAgentResources(session.Resources, registration.Resources)
	rollouts := observationContains(effectiveAgentCapabilities(session.Capabilities, registration.Capabilities), models.AgentRolloutCapability) && explicitRolloutGrants(session.Resources, registration.Resources) && sessionObservationResourceAllowed(effectiveResources, "apps/v1", "deployments") && sessionObservationResourceAllowed(effectiveResources, "apps/v1", "replicasets")
	if batch.RolloutCoverage != nil && (!rollouts || !batch.Snapshot || !batch.RolloutCoverage.Valid()) {
		return models.AgentObservedState{}, ErrObservationInvalid
	}
	events := make([]models.AgentObservationEvent, len(batch.Events))
	for i, event := range batch.Events {
		if batch.RolloutCoverage != nil && event.Type != "DELETED" && event.Object.GroupVersion == "apps/v1" && (event.Object.Resource == "deployments" || event.Object.Resource == "replicasets") && event.Object.Rollout == nil {
			return models.AgentObservedState{}, ErrObservationInvalid
		}
		if event.Type != "ADDED" && event.Type != "MODIFIED" && event.Type != "DELETED" {
			return models.AgentObservedState{}, ErrObservationInvalid
		}
		if event.Object.Namespace != registration.Namespace || !observationResourceAllowed(event.Object.GroupVersion, event.Object.Resource) || !sessionObservationResourceAllowed(effectiveResources, event.Object.GroupVersion, event.Object.Resource) {
			return models.AgentObservedState{}, ErrObservationScope
		}
		if event.Object.Name == "" || len(event.Object.Name) > 253 || strings.ContainsAny(event.Object.Name, " /\\\n\r") || len(event.Object.UID) > 128 || len(event.Object.ResourceVersion) > 128 {
			return models.AgentObservedState{}, ErrObservationInvalid
		}
		events[i] = models.AgentObservationEvent{Type: event.Type, Object: RedactAgentObservedObject(event.Object, now)}
		if event.Object.Rollout != nil {
			kind := "Deployment"
			if event.Object.Resource == "replicasets" {
				kind = "ReplicaSet"
			}
			if !rollouts || batch.RolloutCoverage == nil || event.Object.GroupVersion != "apps/v1" || event.Object.Resource != "deployments" && event.Object.Resource != "replicasets" || !event.Object.Rollout.Valid() || event.Object.Rollout.Kind != kind || event.Object.UID == "" {
				return models.AgentObservedState{}, ErrObservationInvalid
			}
			encoded, _ := json.Marshal(event.Object.Rollout)
			var safe models.AgentRolloutProjection
			if json.Unmarshal(encoded, &safe) != nil {
				return models.AgentObservedState{}, ErrObservationInvalid
			}
			events[i].Object.Rollout = &safe
		}
	}
	state := models.AgentObservedState{ID: registration.ID, RegistrationID: registration.ID, WorkspaceID: workspace, EnvironmentID: environment, SessionID: session.ID, Sequence: batch.Sequence, ReceivedAt: now, Connected: true}
	if batch.RolloutCoverage != nil {
		state.RolloutCoverage = &models.AgentRolloutCoverage{SchemaVersion: batch.RolloutCoverage.SchemaVersion, Complete: true, Resources: append([]models.AgentResource(nil), batch.RolloutCoverage.Resources...)}
	}
	definite := false
	// Observation writes share the finite source fence used by event/log
	// evidence reads. A UID replacement cannot race a current-resource page.
	if fence, ok := s.agents.(interface {
		AcquireEvidenceSource(context.Context, models.AgentRegistration, models.AgentSession, string, string, models.AgentEvidenceResource) error
		ReleaseAlertSource(context.Context, primitive.ObjectID, string) error
		CheckEvidenceSource(context.Context, primitive.ObjectID, primitive.ObjectID, string) error
	}); ok {
		grant := models.AgentEvidenceResource{}
		for _, resource := range effectiveResources {
			if resource.Resource != "secrets" {
				grant.Group, grant.Version, grant.Resource = resource.Group, resource.Version, resource.Resource
				break
			}
		}
		if grant.Resource == "" && len(effectiveResources) > 0 {
			resource := effectiveResources[0]
			grant.Group, grant.Version, grant.Resource = resource.Group, resource.Version, resource.Resource
		}
		claim := uuid.NewString()
		if err := fence.AcquireEvidenceSource(ctx, registration, session, claim, "observe", grant); err != nil {
			return state, err
		}
		defer func() {
			if ctx.Err() == nil && definite {
				cleanup, done := context.WithTimeout(context.Background(), 3*time.Second)
				defer done()
				_ = fence.ReleaseAlertSource(cleanup, registration.ID, claim)
			}
		}()
		if err := fence.CheckEvidenceSource(ctx, registration.ID, session.ID, claim); err != nil {
			return state, err
		}
	}
	result, err := s.store.Apply(ctx, state, events, batch.Snapshot)
	definite = err == nil || errors.Is(err, models.ErrAgentObservationReplay) || errors.Is(err, models.ErrObservationLimit)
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
	persistence, ok := s.agents.(AgentPersistence)
	if !ok {
		return state, ErrAgentPersistence
	}
	session, sessionOK, sessionErr := persistence.LookupSessionContext(ctx, state.SessionID)
	reg, registrationOK, registrationErr := persistence.LookupRegistrationContext(ctx, registration)
	if sessionErr != nil || registrationErr != nil {
		return state, ErrAgentPersistence
	}
	// Stored observations are historical evidence, not a grant. Recheck the
	// durable source/session on every read, including after another Core
	// instance revokes or narrows the source. Never return removed objects.
	validScope := sessionOK && registrationOK && reg.WorkspaceID == workspace && reg.EnvironmentID == environment && session.WorkspaceID == workspace && session.EnvironmentID == environment && session.RegistrationID == registration && reg.Namespace != "" && session.Namespace == reg.Namespace
	if !validScope || reg.Status != models.AgentActive || session.RevokedAt != nil || (reg.CurrentSessionID != primitive.NilObjectID && reg.CurrentSessionID != state.SessionID) || !observationContains(reg.Capabilities, "observe") || !observationContains(session.Capabilities, "observe") {
		state.Objects = []models.AgentObservedObject{}
		state.Connected = false
		state.Stale = true
		return state, nil
	}
	allowed := effectiveAgentResources(session.Resources, reg.Resources)
	filtered := make([]models.AgentObservedObject, 0, len(state.Objects))
	for _, object := range state.Objects {
		if object.Namespace == reg.Namespace && observationManagedScopeAllowed(object, workspace, environment) && observationResourceAllowed(object.GroupVersion, object.Resource) && sessionObservationResourceAllowed(allowed, object.GroupVersion, object.Resource) {
			filtered = append(filtered, RedactAgentObservedObject(object, object.ObservedAt))
		}
	}
	state.Objects = filtered
	state.Stale = s.now().Sub(state.ReceivedAt) > s.staleAfter
	state.Connected = sessionOK && registrationOK && reg.Status == models.AgentActive && (reg.CurrentSessionID == primitive.NilObjectID || reg.CurrentSessionID == state.SessionID) && session.RevokedAt == nil && session.ExpiresAt.After(s.now()) && observationContains(reg.Capabilities, "observe") && observationContains(session.Capabilities, "observe") && reg.WorkspaceID == workspace && reg.EnvironmentID == environment && !state.Stale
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

func sessionObservationResourceAllowed(resources []models.AgentResource, groupVersion, resource string) bool {
	for _, grant := range resources {
		gv := grant.Version
		if grant.Group != "" {
			gv = grant.Group + "/" + grant.Version
		}
		if gv == groupVersion && grant.Resource == resource {
			return true
		}
	}
	return false
}

// Namespace discovery may include workloads explicitly managed by another
// environment/workspace in that physical namespace. Their canonical ownership
// is an additional boundary; absence of managed labels leaves the namespace
// grant as the authority for ordinary unmanaged observations.
func observationManagedScopeAllowed(object models.AgentObservedObject, workspace, environment primitive.ObjectID) bool {
	for _, label := range []struct{ key, expected string }{
		{"kubeorch.io/workspace-id", workspace.Hex()}, {"kubeorch_io_workspace_id", workspace.Hex()},
		{"kubeorch.io/environment-id", environment.Hex()}, {"kubeorch_io_environment_id", environment.Hex()},
	} {
		if value, present := object.Labels[label.key]; present && value != label.expected {
			return false
		}
	}
	if value, present := object.Annotations["kubeorch.io/environment-id"]; present && value != environment.Hex() {
		return false
	}
	return true
}
