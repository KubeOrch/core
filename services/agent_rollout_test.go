package services

import (
	"context"
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func intRollout(v int64) *int64 { return &v }
func boolRollout(v bool) *bool  { return &v }
func healthyRollout(kind string) *models.AgentRolloutProjection {
	r := &models.AgentRolloutProjection{SchemaVersion: "kubeorch.rollout-object.v1", Kind: kind, Generation: 2, ObservedGeneration: 2, Revision: intRollout(2), DesiredReplicas: 1, Replicas: 1, ReadyReplicas: 1, AvailableReplicas: 1, Conditions: []models.AgentRolloutCondition{}}
	if kind == "Deployment" {
		r.UpdatedReplicas = intRollout(1)
		r.UnavailableReplicas = intRollout(0)
		r.Paused = boolRollout(false)
		r.Conditions = []models.AgentRolloutCondition{{Type: "Progressing", Status: "True", ReasonCode: "NewReplicaSetAvailable"}, {Type: "Available", Status: "True", ReasonCode: "MinimumReplicasAvailable"}}
	}
	return r
}
func TestRolloutAssessmentRequiresControllerLineageAndCurrentCoherentFacts(t *testing.T) {
	for _, test := range []struct {
		name, state, reason string
		modify              func(*models.AgentRolloutProjection, *models.AgentRolloutProjection)
	}{
		{"complete", "complete", "rollout_complete", func(d, r *models.AgentRolloutProjection) {}}, {"generationlag", "unknown", "generation_lag", func(d, r *models.AgentRolloutProjection) { d.ObservedGeneration = 1 }}, {"paused", "paused", "paused", func(d, r *models.AgentRolloutProjection) { d.Paused = boolRollout(true) }}, {"deleting", "terminating", "terminating", func(d, r *models.AgentRolloutProjection) { d.Deleting = true }}, {"deadline", "failed", "progress_deadline_exceeded", func(d, r *models.AgentRolloutProjection) {
			d.Conditions[0] = models.AgentRolloutCondition{Type: "Progressing", Status: "False", ReasonCode: "ProgressDeadlineExceeded"}
		}}, {"revisionmissing", "unknown", "revision_unavailable", func(d, r *models.AgentRolloutProjection) { d.Revision = nil }}, {"countsnotready", "progressing", "replica_mismatch", func(d, r *models.AgentRolloutProjection) { d.ReadyReplicas = 0 }}, {"rsnotready", "progressing", "replica_mismatch", func(d, r *models.AgentRolloutProjection) { r.ReadyReplicas = 0 }}, {"rsnotcurrent", "unknown", "generation_lag", func(d, r *models.AgentRolloutProjection) { r.ObservedGeneration = 1 }}, {"noconditions", "unknown", "projection_unavailable", func(d, r *models.AgentRolloutProjection) { d.Conditions = []models.AgentRolloutCondition{} }}, {"scaledzero", "complete", "scaled_to_zero", func(d, r *models.AgentRolloutProjection) {
			d.DesiredReplicas = 0
			d.Replicas = 0
			d.ReadyReplicas = 0
			d.AvailableReplicas = 0
			d.UpdatedReplicas = intRollout(0)
			r.DesiredReplicas = 0
			r.Replicas = 0
			r.ReadyReplicas = 0
			r.AvailableReplicas = 0
		}}} {
		t.Run(test.name, func(t *testing.T) {
			d, r := healthyRollout("Deployment"), healthyRollout("ReplicaSet")
			test.modify(d, r)
			out, _ := assessRollout(d, []models.AgentRolloutResourceFacts{{UID: "current", Facts: r}})
			require.Equal(t, test.state, out.State)
			require.Contains(t, out.Reasons, test.reason)
			require.Equal(t, test.name == "scaledzero", out.ScaledToZero)
		})
	}
}
func rolloutMongo(t *testing.T) (evidenceFixture, AgentEvidenceQuery, string) {
	uri := os.Getenv("ROLLOUT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set ROLLOUT_TEST_MONGO_URI for disposable rollout authority coverage")
	}
	t.Setenv("AGENT_EVENT_TEST_MONGO_URI", uri)
	f := evidenceMongo(t)
	f.ingest(t, f.batch(1))
	f.reg.Capabilities = append(f.reg.Capabilities, models.AgentRolloutCapability)
	f.reg.Resources = append(f.reg.Resources, models.RolloutResources()...)
	f.sess.Capabilities = f.reg.Capabilities
	f.sess.Resources = f.reg.Resources
	for _, collection := range []string{"agent_registrations", "agent_sessions"} {
		id := f.reg.ID
		if collection == "agent_sessions" {
			id = f.sess.ID
		}
		_, err := f.db.Collection(collection).UpdateOne(t.Context(), bson.M{"_id": id}, bson.M{"$set": bson.M{"capabilities": f.reg.Capabilities, "resources": f.reg.Resources}})
		require.NoError(t, err)
	}
	dep := models.AgentObservedObject{GroupVersion: "apps/v1", Resource: "deployments", Namespace: "apps", Name: "web", UID: uuid.NewString(), ObservedAt: f.now, Rollout: healthyRollout("Deployment")}
	rs := models.AgentObservedObject{GroupVersion: "apps/v1", Resource: "replicasets", Namespace: "apps", Name: "web-current", UID: uuid.NewString(), ObservedAt: f.now, Rollout: healthyRollout("ReplicaSet")}
	rs.Rollout.ControllerOwner = &models.AgentRolloutOwner{Kind: "Deployment", Name: dep.Name, UID: dep.UID}
	old := rs
	old.Name = "web-old"
	old.UID = uuid.NewString()
	raw := evidenceJSON(t, rs.Rollout)
	old.Rollout = nil
	require.NoError(t, json.Unmarshal(raw, &old.Rollout))
	old.Rollout.Revision = intRollout(1)
	old.Rollout.DesiredReplicas = 0
	old.Rollout.Replicas = 0
	old.Rollout.ReadyReplicas = 0
	old.Rollout.AvailableReplicas = 0
	foreign := rs
	foreign.Name = "foreign"
	foreign.UID = uuid.NewString()
	raw = evidenceJSON(t, rs.Rollout)
	foreign.Rollout = nil
	require.NoError(t, json.Unmarshal(raw, &foreign.Rollout))
	foreign.Rollout.ControllerOwner.UID = uuid.NewString()
	pod := models.AgentObservedObject{GroupVersion: "v1", Resource: "pods", Namespace: "apps", Name: f.source.Resource.Name, UID: f.source.Resource.UID, ObservedAt: f.now}
	state := models.AgentObservedState{ID: f.reg.ID, WorkspaceID: f.reg.WorkspaceID, EnvironmentID: f.reg.EnvironmentID, RegistrationID: f.reg.ID, SessionID: f.sess.ID, Sequence: 2, Revision: 2, ReceivedAt: f.now, Objects: []models.AgentObservedObject{dep, rs, old, foreign, pod}, RolloutCoverage: &models.AgentRolloutCoverage{SchemaVersion: "kubeorch.rollout-coverage.v1", Complete: true, Resources: models.RolloutResources()}}
	_, err := f.db.Collection("agent_observed_state").ReplaceOne(t.Context(), bson.M{"_id": f.reg.ID}, state)
	require.NoError(t, err)
	return f, AgentEvidenceQuery{EnvironmentID: f.reg.EnvironmentID, Namespace: "apps", ResourceID: observedResourceID(dep)}, dep.UID
}
func TestRolloutMongoCurrentOwnerUIDCoverageAndOldConsumers(t *testing.T) {
	f, q, uid := rolloutMongo(t)
	out, lease, err := f.a.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.NoError(t, err)
	require.Equal(t, "complete", out.Assessment.State)
	require.Len(t, out.ReplicaSets, 2)
	require.NoError(t, lease.Validate())
	lease.Finish(nil)
	_, _, err = f.b.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, "old-uid")
	require.ErrorIs(t, err, ErrAgentEventScope)
	_, err = f.a.Events(t.Context(), f.access, nil, f.reg.ID, f.query())
	require.NoError(t, err, "new rollout facts must not quarantine existing event reads")
	state, err := f.a.Store.Observation(t.Context(), f.reg.WorkspaceID, f.reg.EnvironmentID, f.reg.ID)
	require.NoError(t, err)
	raw := evidenceJSON(t, RedactAgentObservedObject(state.Objects[0], f.now))
	require.NotContains(t, string(raw), "rollout")
	_, err = f.db.Collection("agent_observed_state").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$unset": bson.M{"rollout_coverage": "", "objects.0.rollout": ""}})
	require.NoError(t, err)
	out, lease, err = f.b.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.NoError(t, err)
	require.Equal(t, "unavailable", out.Availability)
	require.Equal(t, "unknown", out.Assessment.State)
	require.Contains(t, out.Assessment.Reasons, "coverage_unavailable")
	lease.Finish(nil)
}
func TestRolloutMongoHeldAuthorityScopeTokenSourceAndUIDReplacement(t *testing.T) {
	f, q, uid := rolloutMongo(t)
	_, lease, err := f.a.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.NoError(t, err)
	repo := repositories.NewAgentEvidenceWorkspaceRepository(f.db)
	_, err = repo.SetMembershipAccessScope(t.Context(), f.reg.WorkspaceID, f.owner, f.access.MembershipID(), nil, 0)
	require.Error(t, err)
	require.ErrorIs(t, NewAgentRegistrationService(f.b.Agents).RevokeScopedContext(t.Context(), f.reg.WorkspaceID, f.reg.ID), models.ErrAgentSourceBusy)
	_, _, err = NewAgentRegistrationService(f.b.Agents).ResumeCredentialContext(t.Context(), f.reg.ID, f.sess.ID)
	require.ErrorIs(t, err, models.ErrAgentSourceBusy)
	_, err = f.db.Collection("agent_observed_state").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$set": bson.M{"objects.0.uid": uuid.NewString()}})
	require.NoError(t, err)
	require.Error(t, lease.Validate())
	lease.Finish(nil)
	_, _, err = f.b.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.ErrorIs(t, err, ErrAgentEventScope)
	q.Namespace = "other"
	_, _, err = f.b.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.ErrorIs(t, err, ErrAgentEventScope)
}
func TestRolloutMongoStrictStoredRefusalAndCapacity(t *testing.T) {
	f, q, uid := rolloutMongo(t)
	_, err := f.db.Collection("agent_observed_state").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$unset": bson.M{"objects.2.rollout": ""}})
	require.NoError(t, err)
	_, _, err = f.a.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
	state, findErr := repositories.NewAgentObservationRepository(f.db).Get(t.Context(), f.reg.WorkspaceID, f.reg.EnvironmentID, f.reg.ID)
	require.NoError(t, findErr)
	restored := healthyRollout("ReplicaSet")
	restored.Revision = intRollout(1)
	restored.DesiredReplicas = 0
	restored.Replicas = 0
	restored.ReadyReplicas = 0
	restored.AvailableReplicas = 0
	restored.ControllerOwner = &models.AgentRolloutOwner{Kind: "Deployment", Name: "web", UID: uid}
	state.Objects[2].Rollout = restored
	_, err = f.db.Collection("agent_observed_state").ReplaceOne(t.Context(), bson.M{"_id": f.reg.ID}, state)
	require.NoError(t, err)
	_, err = f.db.Collection("agent_observed_state").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$set": bson.M{"objects.0.rollout.message": "PRIVATE_SECRET"}})
	require.NoError(t, err)
	_, _, err = f.a.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
	_, err = f.db.Collection("agent_observed_state").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$unset": bson.M{"objects.0.rollout.message": ""}, "$set": bson.M{"objects.0.rollout.deleting": nil, "objects.0.rollout.desired_replicas": nil}})
	require.NoError(t, err)
	_, _, err = f.a.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
	_, err = f.db.Collection("agent_observed_state").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$unset": bson.M{"objects.0.rollout.message": ""}, "$set": bson.M{"padding": strings.Repeat("x", 5*1024*1024)}})
	require.NoError(t, err)
	_, _, err = f.b.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
}
func TestRolloutObserveNegotiationStrictFactsAndGenericOmission(t *testing.T) {
	f, _, _ := rolloutMongo(t)
	observer := NewAgentObservationService(f.a.Agents, repositories.NewAgentObservationRepository(f.db))
	state, err := f.a.Store.Observation(t.Context(), f.reg.WorkspaceID, f.reg.EnvironmentID, f.reg.ID)
	require.NoError(t, err)
	batch := models.AgentObservationBatch{WorkspaceID: f.reg.WorkspaceID.Hex(), EnvironmentID: f.reg.EnvironmentID.Hex(), Capability: "observe", Sequence: 3, Snapshot: true, RolloutCoverage: state.RolloutCoverage, Events: []models.AgentObservationEvent{}}
	for _, o := range state.Objects {
		batch.Events = append(batch.Events, models.AgentObservationEvent{Type: "ADDED", Object: o})
	}
	_, err = observer.IngestMTLS(t.Context(), f.sess.ID, f.reg.ID, f.credential, batch)
	require.NoError(t, err)
	raw := evidenceJSON(t, batch)
	raw = []byte(strings.Replace(string(raw), "\"conditions\":[", "\"message\":\"PRIVATE_SECRET\",\"conditions\":[", 1))
	var bad models.AgentObservationBatch
	require.Error(t, json.Unmarshal(raw, &bad))
	batch.Sequence = 4
	batch.RolloutCoverage = nil
	_, err = observer.IngestMTLS(t.Context(), f.sess.ID, f.reg.ID, f.credential, batch)
	require.ErrorIs(t, err, ErrObservationInvalid)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err = f.a.RolloutHeld(ctx, f.access, nil, f.reg.ID, AgentEvidenceQuery{}, "uid")
	require.Error(t, err)
}
func TestRolloutMongoScopedTokenRevocationAndCurrentMembership(t *testing.T) {
	f, q, uid := rolloutMongo(t)
	token := models.APIToken{ID: primitive.NewObjectID(), WorkspaceID: f.reg.WorkspaceID, UserID: f.access.UserID(), Hash: "rollout-test-hash", Scopes: []string{"agents:rollouts:read"}, EnvironmentIDs: []string{f.reg.EnvironmentID.Hex()}, Namespaces: []string{"apps"}, ExpiresAt: time.Now().Add(time.Hour)}
	require.NoError(t, f.a.Tokens.Insert(t.Context(), token))
	_, lease, err := f.a.RolloutHeld(t.Context(), f.access, &token, f.reg.ID, q, uid)
	require.NoError(t, err)
	require.ErrorIs(t, f.b.Tokens.Revoke(t.Context(), token, time.Now()), models.ErrAgentEvidenceBusy)
	lease.Finish(nil)
	require.NoError(t, f.b.Tokens.Revoke(t.Context(), token, time.Now()))
	_, _, err = f.b.RolloutHeld(t.Context(), f.access, &token, f.reg.ID, q, uid)
	require.ErrorIs(t, err, ErrAgentEventScope)
	repo := repositories.NewAgentEvidenceWorkspaceRepository(f.db)
	scope := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: f.reg.EnvironmentID.Hex(), Namespaces: []string{"other"}}}}
	_, err = repo.SetMembershipAccessScope(t.Context(), f.reg.WorkspaceID, f.owner, f.access.MembershipID(), scope, 0)
	require.NoError(t, err)
	current, found, err := repo.FindMembership(t.Context(), f.reg.WorkspaceID, f.access.UserID())
	require.NoError(t, err)
	require.True(t, found)
	_, _, err = f.b.RolloutHeld(t.Context(), evidenceAccess{current}, nil, f.reg.ID, q, uid)
	require.ErrorIs(t, err, ErrAgentEventScope)
}
func TestRolloutMongoReplicaSetBoundAndFinalCoverageProof(t *testing.T) {
	f, q, uid := rolloutMongo(t)
	_, lease, err := f.a.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.NoError(t, err)
	_, err = f.db.Collection("agent_observed_state").UpdateOne(t.Context(), bson.M{"_id": f.reg.ID}, bson.M{"$unset": bson.M{"rollout_coverage": ""}})
	require.NoError(t, err)
	require.Error(t, lease.Validate())
	lease.Finish(nil)
	state, err := f.a.Store.Observation(t.Context(), f.reg.WorkspaceID, f.reg.EnvironmentID, f.reg.ID)
	require.NoError(t, err)
	state.RolloutCoverage = &models.AgentRolloutCoverage{SchemaVersion: "kubeorch.rollout-coverage.v1", Complete: true, Resources: models.RolloutResources()}
	for i := 0; i < 33; i++ {
		facts := healthyRollout("ReplicaSet")
		facts.ControllerOwner = &models.AgentRolloutOwner{Kind: "Deployment", Name: "web", UID: uid}
		state.Objects = append(state.Objects, models.AgentObservedObject{GroupVersion: "apps/v1", Resource: "replicasets", Namespace: "apps", Name: "extra-" + strconv.Itoa(i), UID: uuid.NewString(), ObservedAt: f.now, Rollout: facts})
	}
	_, err = f.db.Collection("agent_observed_state").ReplaceOne(t.Context(), bson.M{"_id": f.reg.ID}, state)
	require.NoError(t, err)
	_, _, err = f.b.RolloutHeld(t.Context(), f.access, nil, f.reg.ID, q, uid)
	require.ErrorIs(t, err, models.ErrAgentEvidenceUnavailable)
}
