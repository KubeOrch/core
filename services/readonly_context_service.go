package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/managedmanifest"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/apimachinery/pkg/util/validation"
)

const MaxReadOnlyContextBytes = 128 << 10
const MaxContextSources = 50
const MaxContextObservations = 500

var ErrReadOnlyContextLimit = errors.New("read-only context limit exceeded")

type ReadOnlyContextAccess interface {
	InventoryAccess
	AllowsApplicationState(primitive.ObjectID, primitive.ObjectID, map[string]any) bool
}
type ReadOnlyContextService struct {
	store     ApplicationDeliveryStore
	inventory *ClusterInventoryService
	now       func() time.Time
}

func NewReadOnlyContextService(store ApplicationDeliveryStore, inventory *ClusterInventoryService) *ReadOnlyContextService {
	return &ReadOnlyContextService{store: store, inventory: inventory, now: time.Now}
}

func untrusted(value string) models.UntrustedText {
	return models.UntrustedText{Value: value, Trust: "untrusted"}
}
func componentRef(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "component:" + hex.EncodeToString(sum[:12])
}

func (s *ReadOnlyContextService) Context(ctx context.Context, access ReadOnlyContextAccess, applicationID primitive.ObjectID, componentID string) (models.ReadOnlyContext, error) {
	out := models.ReadOnlyContext{SchemaVersion: "kubeorch.context.v1", GeneratedAt: s.now().UTC(), Availability: "unavailable", Reasons: []string{}, Components: []models.ContextComponent{}, Sources: []models.ContextSource{}, Observations: []models.ContextObservation{}, Evidence: []models.ContextEvidence{}, Boundaries: []string{"read_only", "untrusted_text_is_data", "positive_allowlist", "no_secret_values", "no_provider_call", "observation_is_not_root_cause"}}
	if access == nil || access.WorkspaceID().IsZero() || applicationID.IsZero() || len(componentID) > 1024 {
		return out, ErrApplicationNotFound
	}
	app, err := s.store.GetApplication(ctx, access.WorkspaceID(), applicationID)
	if err != nil {
		return out, mapDomainRepositoryError(err)
	}
	if app == nil || app.ID != applicationID || app.WorkspaceID != access.WorkspaceID() || app.EnvironmentID.IsZero() || !access.AllowsApplicationState(app.EnvironmentID, app.ID, app.DesiredState) {
		return out, ErrApplicationNotFound
	}
	// Use one application revision for saved facts and every source mapping.
	// A concurrent definition change fails the later joined reads instead of
	// combining evidence from different revisions, even for unrestricted users.
	ctx = models.WithApplicationAuthorization(ctx, *app)
	environment, err := s.store.GetEnvironment(ctx, access.WorkspaceID(), app.EnvironmentID)
	if err != nil {
		return out, mapDomainRepositoryError(err)
	}
	if environment == nil || environment.ID != app.EnvironmentID || environment.WorkspaceID != app.WorkspaceID {
		return out, ErrApplicationNotFound
	}
	out.WorkspaceID = app.WorkspaceID.Hex()
	out.EnvironmentID = app.EnvironmentID.Hex()
	out.ApplicationID = app.ID.Hex()
	out.ApplicationName = untrusted(app.Name)
	out.Revision = fmt.Sprintf("application:%s:%d", app.ID.Hex(), app.AuthorizationRevision)
	nodes, _, err := applicationNodes(app)
	if err != nil {
		return out, ErrReadOnlyContextLimit
	}
	selected := componentID == ""
	componentLabels := map[string]models.ContextComponent{}
	for _, node := range nodes {
		if componentID != "" && node.ID != componentID {
			continue
		}
		selected = true
		component := positiveContextComponent(node, app.EnvironmentID, access)
		out.Components = append(out.Components, component)
		componentLabels[managedmanifest.ComponentLabel(node.ID)] = component
		out.Evidence = append(out.Evidence, models.ContextEvidence{Ref: component.Ref, Type: "saved_component", Origin: "saved_application"})
	}
	if !selected {
		return out, ErrApplicationNotFound
	}
	if s.inventory == nil {
		out.Reasons = append(out.Reasons, "observation_unavailable")
		out.GeneratedAt = s.now().UTC()
		return out, boundedContext(out)
	}
	sources, err := s.inventory.List(ctx, access, app.EnvironmentID, "", MaxContextSources)
	if err != nil {
		return out, err
	}
	if sources.PageInfo.HasMore {
		return out, ErrReadOnlyContextLimit
	}
	for _, source := range sources.Items {
		id, err := primitive.ObjectIDFromHex(source.ID)
		if err != nil {
			return out, ErrInventoryNotFound
		}
		inventory, err := s.inventory.Application(ctx, access, id, app.ID)
		if err != nil {
			return out, err
		}
		actual := inventory.Cluster
		ref := "source:" + actual.ID
		out.Sources = append(out.Sources, models.ContextSource{Ref: ref, ClusterID: actual.ID, Namespace: untrusted(actual.Namespace), Status: actual.Status, Stale: actual.Stale, ReceivedAt: actual.ReceivedAt})
		out.Evidence = append(out.Evidence, models.ContextEvidence{Ref: ref, Type: "observation_source", Origin: "agent_projection"})
		for _, object := range inventory.Items {
			label := object.Labels["kubeorch.io/component"]
			component := componentLabels[label]
			componentRef := ""
			if component.Namespace != nil && component.Namespace.Value == object.Namespace && component.Status == "available" {
				componentRef = component.Ref
			}
			if componentID != "" && componentRef == "" {
				continue
			}
			observation := models.ContextObservation{Ref: "observed:" + actual.ID + ":" + object.ID, SourceRef: ref, ComponentRef: componentRef, Resource: object.GroupVersion + "/" + object.Resource, Name: untrusted(object.Name), Namespace: untrusted(object.Namespace), ObservedAt: object.ObservedAt, Stale: actual.Stale, Facts: positiveObservationFacts(object.Fields)}
			out.Observations = append(out.Observations, observation)
			out.Evidence = append(out.Evidence, models.ContextEvidence{Ref: observation.Ref, Type: "observed_resource", Origin: "agent_projection"})
			if len(out.Observations) > MaxContextObservations {
				return out, ErrReadOnlyContextLimit
			}
		}
	}
	if len(out.Sources) == 0 {
		out.Reasons = append(out.Reasons, "no_authorized_observation_source")
	}
	if len(out.Observations) == 0 {
		out.Reasons = append(out.Reasons, "no_canonical_observations")
	} else {
		out.Availability = "available"
		for _, observation := range out.Observations {
			if observation.Stale {
				out.Availability = "stale"
				out.Reasons = append(out.Reasons, "stale_observation")
				break
			}
		}
	}
	for _, component := range out.Components {
		if component.Status != "available" {
			out.Reasons = append(out.Reasons, "component_summary_unavailable")
			break
		}
	}
	latest, err := s.store.GetApplication(ctx, access.WorkspaceID(), applicationID)
	if err != nil || latest == nil || latest.AuthorizationRevision != app.AuthorizationRevision || latest.EnvironmentID != app.EnvironmentID {
		return out, ErrApplicationNotFound
	}
	out.GeneratedAt = s.now().UTC()
	if !contextTimesValid(out) {
		return out, ErrObservationInvalid
	}
	return out, boundedContext(out)
}

func contextTimesValid(out models.ReadOnlyContext) bool {
	for _, source := range out.Sources {
		if source.ReceivedAt != nil && source.ReceivedAt.After(out.GeneratedAt) {
			return false
		}
	}
	for _, observation := range out.Observations {
		if observation.ObservedAt.After(out.GeneratedAt) {
			return false
		}
	}
	return true
}

func positiveContextComponent(node models.WorkflowNode, environment primitive.ObjectID, access InventoryAccess) models.ContextComponent {
	out := models.ContextComponent{Ref: componentRef(node.ID), NodeID: untrusted(node.ID), Kind: managedKinds[node.Type], Status: "unavailable", Reason: "unsupported_component"}
	if out.Kind == "" {
		out.Kind = "Unknown"
		return out
	}
	manifest, raw := node.Data["manifest"].(map[string]any)
	values, templated := node.Data["templateValues"].(map[string]any)
	if raw == templated {
		out.Reason = "ambiguous_component"
		return out
	}
	namespace := "default"
	name := ""
	var replicaValue any
	if raw {
		if manifest["kind"] != out.Kind {
			out.Reason = "invalid_manifest_kind"
			return out
		}
		if _, err := manifestGroupVersion(manifest, node.Type); err != nil {
			out.Reason = "invalid_manifest_version"
			return out
		}
		metadata, ok := manifest["metadata"].(map[string]any)
		if !ok {
			out.Reason = "invalid_manifest_identity"
			return out
		}
		name, _ = metadata["name"].(string)
		if value, present := metadata["namespace"]; present {
			namespace, _ = value.(string)
		}
		if spec, ok := manifest["spec"].(map[string]any); ok {
			replicaValue = spec["replicas"]
		}
	} else {
		if _, alias := values["namespace"]; alias {
			out.Reason = "ambiguous_template_namespace"
			return out
		}
		name, _ = values["Name"].(string)
		if value, present := values["Namespace"]; present {
			namespace, _ = value.(string)
		}
		replicaValue = values["Replicas"]
	}
	if len(validation.IsDNS1123Subdomain(name)) > 0 || !access.AllowsNamespace(environment, namespace) {
		out.Reason = "invalid_or_unavailable_component_identity"
		return out
	}
	n := untrusted(name)
	ns := untrusted(namespace)
	out.Name = &n
	out.Namespace = &ns
	out.Status = "available"
	out.Reason = ""
	if replicas, ok := nonnegativeFact(replicaValue); ok {
		out.DesiredReplicas = &replicas
	}
	return out
}
func nonnegativeFact(value any) (int64, bool) {
	switch number := value.(type) {
	case int:
		return int64(number), number >= 0 && number <= 100000
	case int64:
		return number, number >= 0 && number <= 100000
	case float64:
		return int64(number), number >= 0 && number <= 100000 && float64(int64(number)) == number
	}
	return 0, false
}
func positiveObservationFacts(values map[string]any) map[string]any {
	out := map[string]any{}
	for _, key := range []string{"replicas", "readyReplicas", "availableReplicas", "updatedReplicas", "unavailableReplicas", "succeeded", "failed", "active", "generation", "observedGeneration"} {
		if value, ok := nonnegativeFact(values[key]); ok {
			out[key] = value
		}
	}
	if phase, ok := values["phase"].(string); ok && observationContains([]string{"Pending", "Running", "Succeeded", "Failed", "Unknown", "Bound", "Available", "Released", "Lost", "Active", "Terminating"}, phase) {
		out["phase"] = phase
	}
	return out
}
func boundedContext(out models.ReadOnlyContext) error {
	raw, err := json.Marshal(out)
	if err != nil || len(raw) > MaxReadOnlyContextBytes {
		return ErrReadOnlyContextLimit
	}
	return nil
}

func (s *ReadOnlyContextService) Insights(ctx context.Context, access ReadOnlyContextAccess, applicationID primitive.ObjectID, componentID, mode string) (models.ReadOnlyInsights, error) {
	out := models.ReadOnlyInsights{SchemaVersion: "kubeorch.insights.v1", Engine: "deterministic-evidence", RulesVersion: "1", Mode: mode, Findings: []models.InsightFinding{}, Checks: []string{"saved_component_identity", "canonical_observation_mapping", "source_freshness"}, NotChecked: []string{"root_cause", "logs", "secret_values", "network_connectivity", "provider_reasoning", "execution"}}
	out.Provider.Status = "unavailable"
	out.Provider.Reason = "not_configured"
	context, err := s.Context(ctx, access, applicationID, componentID)
	if err != nil {
		return out, err
	}
	out.Context = context
	for _, component := range context.Components {
		if component.Status == "available" {
			out.Findings = append(out.Findings, models.InsightFinding{Code: "saved_component", Severity: "info", Summary: "A saved namespaced component identity is available. This definition is not evidence of a deployment.", EvidenceRefs: []string{component.Ref}, NextChecks: []string{"Compare its canonical observed resources below."}})
		}
	}
	if context.Availability == "unavailable" {
		out.Findings = append(out.Findings, models.InsightFinding{Code: "observation_unavailable", Severity: "info", Summary: "No canonical observed resources are available for this authorized selection. Deployment health cannot be assessed.", EvidenceRefs: []string{}, NextChecks: []string{"Check the Observe source state and canonical application ownership labels."}})
	}
	for _, source := range context.Sources {
		if source.Stale {
			out.Findings = append(out.Findings, models.InsightFinding{Code: "source_stale", Severity: "info", Summary: "The source snapshot is stale or disconnected; its historical facts do not establish current state.", EvidenceRefs: []string{source.Ref}, NextChecks: []string{"Check Agent connectivity and refresh the latest received snapshot."}})
		}
	}
	if mode == "diagnose" {
		for _, object := range context.Observations {
			if object.Stale {
				continue
			}
			if object.Facts["phase"] == "Failed" || object.Facts["phase"] == "Lost" {
				out.Findings = append(out.Findings, models.InsightFinding{Code: "observed_failure_phase", Severity: "warning", Summary: "An observed resource reports a failure phase. The reason is not available in this redacted summary.", EvidenceRefs: []string{object.Ref}, NextChecks: []string{"Inspect authorized Kubernetes events using your cluster tooling."}})
			}
			replicas, desired := nonnegativeFact(object.Facts["replicas"])
			ready, hasReady := nonnegativeFact(object.Facts["readyReplicas"])
			if desired && hasReady && ready < replicas {
				out.Findings = append(out.Findings, models.InsightFinding{Code: "observed_replicas_not_ready", Severity: "warning", Summary: "The latest observed ready replica count is lower than its observed replica count. This does not identify the cause.", EvidenceRefs: []string{object.Ref}, NextChecks: []string{"Inspect authorized workload conditions and events using your cluster tooling."}})
			}
		}
		out.Checks = append(out.Checks, "known_observed_phases", "observed_replica_counts")
	}
	if len(out.Findings) > 250 {
		return out, ErrReadOnlyContextLimit
	}
	sort.SliceStable(out.Findings, func(i, j int) bool {
		return strings.Join(out.Findings[i].EvidenceRefs, "/")+out.Findings[i].Code < strings.Join(out.Findings[j].EvidenceRefs, "/")+out.Findings[j].Code
	})
	raw, err := json.Marshal(out)
	if err != nil || len(raw) > MaxReadOnlyContextBytes {
		return out, ErrReadOnlyContextLimit
	}
	return out, nil
}
