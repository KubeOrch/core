package services

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"sort"
)

func rolloutFacts(o models.AgentObservedObject) models.AgentRolloutResourceFacts {
	return models.AgentRolloutResourceFacts{ResourceID: observedResourceID(o), Name: o.Name, UID: o.UID, ObservedAt: o.ObservedAt, Facts: o.Rollout}
}
func explicitRolloutGrants(session, registration []models.AgentResource) bool {
	if session == nil || registration == nil {
		return false
	}
	for _, grant := range models.RolloutResources() {
		for _, resources := range [][]models.AgentResource{session, registration} {
			found := false
			for _, r := range resources {
				if r == grant {
					found = true
				}
			}
			if !found {
				return false
			}
		}
	}
	return true
}
func rolloutCondition(r *models.AgentRolloutProjection, kind, status, reason string) bool {
	for _, c := range r.Conditions {
		if c.Type == kind && c.Status == status && (reason == "" || c.ReasonCode == reason) {
			return true
		}
	}
	return false
}
func assessRollout(d *models.AgentRolloutProjection, sets []models.AgentRolloutResourceFacts) (models.AgentRolloutAssessment, string) {
	out := models.AgentRolloutAssessment{State: "unknown", Reasons: []string{}}
	reason := func(s string) (models.AgentRolloutAssessment, string) {
		out.Reasons = append(out.Reasons, s)
		return out, ""
	}
	if d == nil {
		return reason("projection_unavailable")
	}
	if d.Deleting {
		out.State = "terminating"
		return reason("terminating")
	}
	if *d.Paused {
		out.State = "paused"
		return reason("paused")
	}
	if d.ObservedGeneration != d.Generation {
		return reason("generation_lag")
	}
	if d.Revision == nil {
		return reason("revision_unavailable")
	}
	current := []models.AgentRolloutResourceFacts{}
	for _, r := range sets {
		if r.Facts.Revision == nil {
			return reason("revision_unavailable")
		}
		if *r.Facts.Revision == *d.Revision {
			current = append(current, r)
		}
	}
	if len(current) == 0 {
		return reason("replicaset_unavailable")
	}
	if len(current) != 1 {
		return reason("replicaset_ambiguous")
	}
	rs := current[0].Facts
	if rs.Deleting {
		return reason("replicaset_unavailable")
	}
	if rs.ObservedGeneration != rs.Generation {
		return reason("generation_lag")
	}
	if rolloutCondition(d, "Progressing", "False", "ProgressDeadlineExceeded") {
		out.State = "failed"
		out.Reasons = []string{"progress_deadline_exceeded"}
		return out, current[0].UID
	}
	if rolloutCondition(d, "ReplicaFailure", "True", "") || rolloutCondition(rs, "ReplicaFailure", "True", "") || rolloutCondition(d, "Progressing", "False", "ReplicaSetCreateError") {
		out.State = "failed"
		out.Reasons = []string{"replica_failure"}
		return out, current[0].UID
	}
	complete := rolloutCondition(d, "Progressing", "True", "NewReplicaSetAvailable") && rolloutCondition(d, "Available", "True", "") && d.Replicas == d.DesiredReplicas && d.ReadyReplicas == d.DesiredReplicas && d.AvailableReplicas == d.DesiredReplicas && *d.UpdatedReplicas == d.DesiredReplicas && *d.UnavailableReplicas == 0 && rs.DesiredReplicas == d.DesiredReplicas && rs.Replicas == d.DesiredReplicas && rs.ReadyReplicas == d.DesiredReplicas && rs.AvailableReplicas == d.DesiredReplicas
	for _, r := range sets {
		if r.UID != current[0].UID {
			if r.Facts.ObservedGeneration != r.Facts.Generation {
				return reason("generation_lag")
			}
			if r.Facts.Replicas != 0 || r.Facts.DesiredReplicas != 0 || r.Facts.ReadyReplicas != 0 || r.Facts.AvailableReplicas != 0 {
				complete = false
			}
		}
	}
	if complete {
		out.State = "complete"
		out.Reasons = []string{"rollout_complete"}
		if d.DesiredReplicas == 0 {
			out.ScaledToZero = true
			out.Reasons = append(out.Reasons, "scaled_to_zero")
		}
		return out, current[0].UID
	}
	if rolloutCondition(d, "Progressing", "True", "") {
		out.State = "progressing"
		out.Reasons = []string{"rollout_progressing", "replica_mismatch"}
		return out, current[0].UID
	}
	out.Reasons = []string{"projection_unavailable"}
	return out, current[0].UID
}
func (s *AgentEventService) RolloutHeld(ctx context.Context, a AgentEvidenceAccess, token *models.APIToken, reg primitive.ObjectID, q AgentEvidenceQuery, uid string) (out models.AgentRolloutResponse, lease *AgentEvidenceReadLease, err error) {
	c, err := s.beginRead(ctx, a, token, reg, q, "rollouts")
	if err != nil {
		return out, nil, err
	}
	defer func() {
		if err != nil {
			s.finish(c, err)
		}
	}()
	if uid == "" || uid != c.source.Resource.UID {
		return out, nil, ErrAgentEventScope
	}
	state, err := s.Store.Observation(c.ctx, c.reg.WorkspaceID, c.reg.EnvironmentID, c.reg.ID)
	if err != nil {
		return out, nil, err
	}
	if state.Revision == 0 || !state.ReceivedAt.Equal(c.received) || state.SessionID != c.sess.ID {
		return out, nil, models.ErrAgentEvidenceUnavailable
	}
	out = models.AgentRolloutResponse{SchemaVersion: "kubeorch.rollout.v1", Source: c.source, ReceivedAt: state.ReceivedAt, SnapshotRevision: state.Revision, Availability: "unavailable", Assessment: models.AgentRolloutAssessment{State: "unknown", Reasons: []string{}}, ReplicaSets: []models.AgentRolloutResourceFacts{}, Boundaries: []string{"read_only", "controller_report_only", "no_application_or_release_equivalence"}}
	found := false
	uids := map[string]bool{}
	for _, o := range state.Objects {
		if o.Rollout != nil && (!o.Rollout.Valid() || o.GroupVersion != "apps/v1" || o.Resource != "deployments" && o.Resource != "replicasets" || o.Resource == "deployments" && o.Rollout.Kind != "Deployment" || o.Resource == "replicasets" && o.Rollout.Kind != "ReplicaSet" || o.Namespace != c.reg.Namespace || o.UID == "" || o.ObservedAt.IsZero() || o.ObservedAt.After(s.now())) {
			return out, nil, models.ErrAgentEvidenceUnavailable
		}
		if o.Rollout != nil {
			if uids[o.UID] {
				return out, nil, models.ErrAgentEvidenceUnavailable
			}
			uids[o.UID] = true
		}
		if observedResourceID(o) == q.ResourceID {
			if o.ObservedAt.IsZero() || o.ObservedAt.After(s.now()) {
				return out, nil, models.ErrAgentEvidenceUnavailable
			}
			if o.UID != uid {
				return out, nil, ErrAgentEventScope
			}
			out.Deployment = rolloutFacts(o)
			found = true
		}
	}
	if !found {
		return out, nil, ErrAgentEventScope
	}
	if state.RolloutCoverage == nil {
		out.Assessment.Reasons = []string{"coverage_unavailable"}
	} else {
		out.Coverage = state.RolloutCoverage
		for _, o := range state.Objects {
			if o.GroupVersion != "apps/v1" || o.Resource != "replicasets" || o.Namespace != c.reg.Namespace || o.Rollout == nil || o.Rollout.ControllerOwner == nil {
				continue
			}
			owner := o.Rollout.ControllerOwner
			if owner.UID != uid || owner.Name != c.source.Resource.Name {
				continue
			}
			if !observationManagedScopeAllowed(o, c.reg.WorkspaceID, c.reg.EnvironmentID) {
				return out, nil, models.ErrAgentEvidenceUnavailable
			}
			if len(out.ReplicaSets) >= models.AgentRolloutMaxReplicaSets {
				return out, nil, models.ErrAgentEvidenceUnavailable
			}
			out.ReplicaSets = append(out.ReplicaSets, rolloutFacts(o))
		}
		sort.Slice(out.ReplicaSets, func(i, j int) bool { return out.ReplicaSets[i].UID < out.ReplicaSets[j].UID })
		out.Assessment, out.CurrentReplicaSetUID = assessRollout(out.Deployment.Facts, out.ReplicaSets)
		if out.Assessment.State != "unknown" {
			out.Availability = "available"
		}
	}
	encoded, encodeErr := json.Marshal(out)
	if encodeErr != nil || len(encoded) > models.AgentRolloutMaxBytes {
		return out, nil, models.ErrAgentEvidenceUnavailable
	}
	digest := rolloutSnapshotDigest(state)
	validate := func() error {
		if err := s.validateFinal(c, "rollouts"); err != nil {
			return err
		}
		current, err := s.Store.Observation(c.ctx, c.reg.WorkspaceID, c.reg.EnvironmentID, c.reg.ID)
		if err != nil {
			return err
		}
		if rolloutSnapshotDigest(current) != digest {
			return models.ErrAgentEvidenceUnavailable
		}
		return nil
	}
	if err = validate(); err != nil {
		return out, nil, err
	}
	return out, &AgentEvidenceReadLease{finish: func(outcome error) { s.finish(c, outcome) }, validate: validate}, nil
}
func rolloutSnapshotDigest(state models.AgentObservedState) [32]byte {
	raw, _ := json.Marshal(struct {
		State    models.AgentObservedState
		Coverage *models.AgentRolloutCoverage
		Revision uint64
		Sequence uint64
		Session  primitive.ObjectID
	}{state, state.RolloutCoverage, state.Revision, state.Sequence, state.SessionID})
	return sha256.Sum256(raw)
}
