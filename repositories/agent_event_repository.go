package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync/atomic"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const AgentEvidenceMaxDocumentBytes = 9 * 1024 * 1024

type AgentEvidenceBatchRecord struct {
	Kind       string                     `bson:"kind"`
	BatchID    string                     `bson:"batch_id"`
	Sequence   uint64                     `bson:"sequence"`
	Source     models.AgentEvidenceSource `bson:"source"`
	ReceivedAt time.Time                  `bson:"received_at"`
	Digest     string                     `bson:"digest"`
	Body       []byte                     `bson:"body"`
}
type AgentEvidenceDocument struct {
	ID             primitive.ObjectID         `bson:"_id"`
	WorkspaceID    primitive.ObjectID         `bson:"workspace_id"`
	RegistrationID primitive.ObjectID         `bson:"registration_id"`
	SessionID      primitive.ObjectID         `bson:"session_id"`
	Revision       int64                      `bson:"revision"`
	LastEvents     uint64                     `bson:"last_events"`
	LastLogs       uint64                     `bson:"last_logs"`
	ExpiresAt      time.Time                  `bson:"expires_at"`
	Batches        []AgentEvidenceBatchRecord `bson:"batches"`
}

func AgentEvidenceDocumentID(registration, session primitive.ObjectID) primitive.ObjectID {
	h := sha256.Sum256([]byte("agent-evidence-v1:" + registration.Hex() + ":" + session.Hex()))
	var id primitive.ObjectID
	copy(id[:], h[:12])
	return id
}
func AgentEvidenceDigest(raw []byte) string { h := sha256.Sum256(raw); return hex.EncodeToString(h[:]) }

type AgentEventRepository struct {
	collection, observations *mongo.Collection
	initialized              atomic.Bool
}

func NewAgentEventRepository(db *mongo.Database) *AgentEventRepository {
	if db == nil {
		return &AgentEventRepository{}
	}
	return &AgentEventRepository{collection: db.Collection("agent_evidence_v1"), observations: db.Collection("agent_observed_state")}
}
func (r *AgentEventRepository) Observation(ctx context.Context, w, e, reg primitive.ObjectID) (models.AgentObservedState, error) {
	var state models.AgentObservedState
	if r == nil || r.observations == nil {
		return state, models.ErrAgentEvidenceUnavailable
	}
	guard := bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, 4 * 1024 * 1024}}
	cur, err := r.observations.Aggregate(ctx, mongo.Pipeline{{{Key: "$match", Value: bson.M{"_id": reg, "workspace_id": w, "environment_id": e}}}, {{Key: "$project", Value: bson.M{"_id": 0, "safe": guard, "document": bson.M{"$cond": bson.A{guard, "$$ROOT", nil}}}}}})
	if err != nil {
		return state, err
	}
	defer func() { _ = cur.Close(ctx) }()
	if !cur.Next(ctx) {
		return state, models.ErrAgentEvidenceUnavailable
	}
	var row struct {
		Safe     bool     `bson:"safe"`
		Document bson.Raw `bson:"document"`
	}
	if cur.Decode(&row) != nil || !row.Safe || !validEvidenceObservationKeys(row.Document) || bson.Unmarshal(row.Document, &state) != nil || len(state.Objects) > models.MaxObservedObjects {
		return state, models.ErrAgentEvidenceUnavailable
	}
	if state.RolloutCoverage != nil {
		for _, object := range state.Objects {
			if object.GroupVersion == "apps/v1" && (object.Resource == "deployments" || object.Resource == "replicasets") && object.Rollout == nil {
				return state, models.ErrAgentEvidenceUnavailable
			}
		}
	}
	return state, nil
}
func validEvidenceObservationKeys(raw bson.Raw) bool {
	if !observationTopKeys(raw) {
		return false
	}
	objects, ok := raw.Lookup("objects").ArrayOK()
	if !ok {
		return false
	}
	values, err := objects.Values()
	if err != nil || len(values) > models.MaxObservedObjects {
		return false
	}
	for _, value := range values {
		object, ok := value.DocumentOK()
		if !ok {
			return false
		}
		elements, err := object.Elements()
		if err != nil {
			return false
		}
		seen := map[string]bool{}
		for _, element := range elements {
			key := element.Key()
			if seen[key] {
				return false
			}
			seen[key] = true
			switch key {
			case "group_version", "resource", "namespace", "name", "uid", "resource_version", "labels", "annotations", "fields", "observed_at":
			case "rollout":
				projection, ok := element.Value().DocumentOK()
				var typed models.AgentRolloutProjection
				if !ok || !strictRolloutBSON(projection, &typed) || !typed.Valid() {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}
func observationTopKeys(raw bson.Raw) bool {
	elements, err := raw.Elements()
	if err != nil {
		return false
	}
	seen := map[string]bool{}
	for _, e := range elements {
		key := e.Key()
		if seen[key] {
			return false
		}
		seen[key] = true
		switch key {
		case "_id", "workspace_id", "environment_id", "registration_id", "session_id", "sequence", "revision", "objects", "received_at":
		case "rollout_coverage":
			doc, ok := e.Value().DocumentOK()
			var typed models.AgentRolloutCoverage
			if !ok || !strictRolloutBSON(doc, &typed) || !typed.Valid() {
				return false
			}
		default:
			return false
		}
	}
	for _, key := range []string{"_id", "workspace_id", "environment_id", "registration_id", "session_id", "sequence", "revision", "objects", "received_at"} {
		if !seen[key] {
			return false
		}
	}
	return true
}
func strictRolloutBSON(raw bson.Raw, out any) bool {
	if bson.Unmarshal(raw, out) != nil {
		return false
	}
	canonical, err := bson.Marshal(out)
	return err == nil && sameRolloutBSONKeys(raw, canonical)
}
func sameRolloutBSONKeys(raw, canonical bson.Raw) bool {
	a, err := raw.Elements()
	if err != nil {
		return false
	}
	b, err := canonical.Elements()
	if err != nil || len(a) != len(b) {
		return false
	}
	expected := map[string]bson.RawValue{}
	for _, e := range b {
		expected[e.Key()] = e.Value()
	}
	seen := map[string]bool{}
	for _, e := range a {
		key := e.Key()
		v, ok := expected[key]
		if !ok || seen[key] {
			return false
		}
		if e.Value().Type != v.Type {
			return false
		}
		seen[key] = true
		if doc, ok := e.Value().DocumentOK(); ok {
			other, valid := v.DocumentOK()
			if !valid || !sameRolloutBSONKeys(doc, other) {
				return false
			}
		} else if arr, ok := e.Value().ArrayOK(); ok {
			other, valid := v.ArrayOK()
			if !valid || !sameRolloutBSONKeys(arr, other) {
				return false
			}
		}
	}
	return true
}
func (r *AgentEventRepository) Ready() bool {
	return r != nil && r.collection != nil && r.initialized.Load()
}
func (r *AgentEventRepository) EnsureIndexes(ctx context.Context) error {
	if r == nil || r.collection == nil {
		return models.ErrAgentEvidenceUnavailable
	}
	_, err := r.collection.Indexes().CreateMany(ctx, []mongo.IndexModel{{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0).SetName("agent_evidence_expiry")}, {Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "registration_id", Value: 1}, {Key: "session_id", Value: 1}}}})
	if err == nil {
		r.initialized.Store(true)
	}
	return err
}
func (r *AgentEventRepository) Load(ctx context.Context, w, registration, session primitive.ObjectID, now time.Time) (AgentEvidenceDocument, bool, error) {
	var row AgentEvidenceDocument
	if !r.Ready() {
		return row, false, models.ErrAgentEvidenceUnavailable
	}
	match := bson.M{"_id": AgentEvidenceDocumentID(registration, session), "workspace_id": w, "registration_id": registration, "session_id": session, "expires_at": bson.M{"$gt": now}}
	// Size quarantine happens in Mongo before BSON decoding/materialization.
	sizeOK := bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, AgentEvidenceMaxDocumentBytes}}
	pipeline := mongo.Pipeline{{{Key: "$match", Value: match}}, {{Key: "$project", Value: bson.M{"_id": 0, "safe": sizeOK, "document": bson.M{"$cond": bson.A{sizeOK, "$$ROOT", nil}}}}}}
	cur, err := r.collection.Aggregate(ctx, pipeline)
	if err != nil {
		return row, false, err
	}
	defer func() { _ = cur.Close(ctx) }()
	if !cur.Next(ctx) {
		return row, false, cur.Err()
	}
	var result struct {
		Safe     bool     `bson:"safe"`
		Document bson.Raw `bson:"document"`
	}
	if cur.Decode(&result) != nil || !result.Safe || !validEvidenceDocumentKeys(result.Document) {
		return row, false, models.ErrAgentEvidenceUnavailable
	}
	if bson.Unmarshal(result.Document, &row) != nil {
		return row, false, models.ErrAgentEvidenceUnavailable
	}
	return row, true, nil
}
func (r *AgentEventRepository) Save(ctx context.Context, previous *AgentEvidenceDocument, next AgentEvidenceDocument) error {
	if !r.Ready() {
		return models.ErrAgentEvidenceUnavailable
	}
	raw, err := bson.Marshal(next)
	if err != nil || len(raw) > AgentEvidenceMaxDocumentBytes || len(next.Batches) > models.AgentEvidenceMaxBatches {
		return models.ErrAgentEvidenceLimit
	}
	if previous == nil {
		replaced, replaceErr := r.collection.ReplaceOne(ctx, bson.M{"_id": next.ID, "workspace_id": next.WorkspaceID, "registration_id": next.RegistrationID, "session_id": next.SessionID, "expires_at": bson.M{"$lte": next.ExpiresAt.Add(-models.AgentEvidenceRetention)}}, next)
		if replaceErr != nil {
			return replaceErr
		}
		if replaced.MatchedCount == 1 {
			return nil
		}
		_, err = r.collection.InsertOne(ctx, next)
		if mongo.IsDuplicateKeyError(err) {
			return models.ErrAgentEvidenceBusy
		}
		return err
	}
	result, err := r.collection.ReplaceOne(ctx, bson.M{"_id": next.ID, "workspace_id": next.WorkspaceID, "registration_id": next.RegistrationID, "session_id": next.SessionID, "revision": previous.Revision}, next)
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return models.ErrAgentEvidenceBusy
	}
	return nil
}
func validEvidenceDocumentKeys(raw bson.Raw) bool {
	if !bsonKeys(raw, "_id", "workspace_id", "registration_id", "session_id", "revision", "last_events", "last_logs", "expires_at", "batches") {
		return false
	}
	batches, ok := raw.Lookup("batches").ArrayOK()
	if !ok {
		return false
	}
	values, err := batches.Values()
	if err != nil || len(values) > models.AgentEvidenceMaxBatches {
		return false
	}
	for _, value := range values {
		batch, ok := value.DocumentOK()
		if !ok || !bsonKeys(batch, "kind", "batch_id", "sequence", "source", "received_at", "digest", "body") {
			return false
		}
		source, ok := batch.Lookup("source").DocumentOK()
		if !ok || !bsonKeys(source, "registration_id", "session_id", "workspace_id", "environment_id", "namespace", "resource_id", "resource") {
			return false
		}
		resource, ok := source.Lookup("resource").DocumentOK()
		if !ok || !bsonKeys(resource, "group", "version", "resource", "name", "uid") {
			return false
		}
	}
	return true
}
func bsonKeys(raw bson.Raw, allowed ...string) bool {
	elements, err := raw.Elements()
	if err != nil {
		return false
	}
	seen := map[string]bool{}
	for _, element := range elements {
		key := element.Key()
		if seen[key] {
			return false
		}
		seen[key] = true
		known := false
		for _, v := range allowed {
			if v == key {
				known = true
			}
		}
		if !known {
			return false
		}
	}
	for _, key := range allowed {
		if key != "group" && !seen[key] {
			return false
		}
	}
	return true
}

// AcquireEvidenceSource reuses the source lease honored by revoke and resume.
// Its finite 15s lifetime also bounds all observation writer exclusions.
func (r *AgentRegistrationRepository) AcquireEvidenceSource(ctx context.Context, reg models.AgentRegistration, sess models.AgentSession, claim, capability string, resource models.AgentEvidenceResource) error {
	if r.registrations == nil || r.sessions == nil || claim == "" {
		return models.ErrAgentEvidenceUnavailable
	}
	grant := bson.M{"group": resource.Group, "version": resource.Version, "resource": resource.Resource}
	filter := bson.M{"_id": reg.ID, "workspace_id": reg.WorkspaceID, "environment_id": reg.EnvironmentID, "namespace": reg.Namespace, "current_session_id": sess.ID, "status": models.AgentActive, "revoked_at": nil, "capabilities": capability, "$expr": alertSourceAvailable(), "$or": bson.A{bson.M{"resources": nil}, bson.M{"resources": bson.M{"$elemMatch": grant}}}}
	// Match the whole persisted registration grant snapshot. A narrowing
	// between authentication and claim acquisition must not authorize old data.
	filter["capabilities"], filter["resources"] = reg.Capabilities, reg.Resources
	delete(filter, "$or")
	if capability == "observe" {
		filter["current_session_id"] = bson.M{"$in": bson.A{sess.ID, nil, primitive.NilObjectID}}
	}
	if capability == "observe" && resource.Resource == "" {
		delete(filter, "$or")
	}
	pipeline := mongo.Pipeline{{{Key: "$set", Value: bson.M{"alert_source": bson.M{"token": claim, "session_id": sess.ID, "expires_at": bson.M{"$add": bson.A{"$$NOW", 15000}}}}}}}
	result, err := r.registrations.UpdateOne(ctx, filter, pipeline)
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return models.ErrAgentEvidenceBusy
	}
	sessionFilter := bson.M{"_id": sess.ID, "registration_id": reg.ID, "workspace_id": reg.WorkspaceID, "environment_id": reg.EnvironmentID, "namespace": reg.Namespace, "revoked_at": nil, "capabilities": capability, "resources": bson.M{"$elemMatch": grant}, "$expr": bson.M{"$gt": bson.A{"$expires_at", bson.M{"$add": bson.A{"$$NOW", 15000}}}}}
	if capability == "observe" && resource.Resource == "" {
		delete(sessionFilter, "resources")
	}
	n, err := r.sessions.CountDocuments(ctx, sessionFilter, options.Count().SetLimit(1))
	if err != nil || n != 1 {
		_ = r.ReleaseAlertSource(ctx, reg.ID, claim)
		if err != nil {
			return err
		}
		return models.ErrAgentEvidenceUnavailable
	}
	return nil
}
func (r *AgentRegistrationRepository) CheckEvidenceSource(ctx context.Context, reg, session primitive.ObjectID, claim string) error {
	if r.registrations == nil {
		return models.ErrAgentEvidenceUnavailable
	}
	n, err := r.registrations.CountDocuments(ctx, bson.M{"_id": reg, "status": models.AgentActive, "revoked_at": nil, "current_session_id": bson.M{"$in": bson.A{session, nil, primitive.NilObjectID}}, "alert_source.token": claim, "alert_source.session_id": session, "$expr": bson.M{"$gt": bson.A{"$alert_source.expires_at", "$$NOW"}}}, options.Count().SetLimit(1))
	if err != nil {
		return err
	}
	if n != 1 {
		return models.ErrAgentEvidenceUnavailable
	}
	return nil
}

func NewAPITokenRepositoryWithCollection(collection *mongo.Collection) *APITokenRepository {
	return &APITokenRepository{collection}
}
func (r *APITokenRepository) AcquireAgentEvidenceToken(ctx context.Context, token models.APIToken, claim primitive.ObjectID) error {
	if r.collection == nil {
		return models.ErrAgentEvidenceUnavailable
	}
	result, err := r.collection.UpdateOne(ctx, bson.M{"_id": token.ID, "workspace_id": token.WorkspaceID, "user_id": token.UserID, "hash": token.Hash, "rotation_count": token.RotationCount, "revoked_at": nil, "$expr": bson.M{"$and": bson.A{bson.M{"$gt": bson.A{"$expires_at", bson.M{"$add": bson.A{"$$NOW", 15000}}}}, bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$agent_evidence.expires_at", time.Unix(0, 0)}}, "$$NOW"}}}}}, mongo.Pipeline{{{Key: "$set", Value: bson.M{"agent_evidence": bson.M{"claim_id": claim, "expires_at": bson.M{"$add": bson.A{"$$NOW", 15000}}}}}}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return models.ErrAgentEvidenceBusy
	}
	return nil
}
func (r *APITokenRepository) ReleaseAgentEvidenceToken(ctx context.Context, id, claim primitive.ObjectID) error {
	if r.collection == nil {
		return models.ErrAgentEvidenceUnavailable
	}
	_, err := r.collection.UpdateOne(ctx, bson.M{"_id": id, "agent_evidence.claim_id": claim}, bson.M{"$unset": bson.M{"agent_evidence": ""}})
	return err
}
func evidenceTokenAvailable() bson.M {
	return bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$agent_evidence.expires_at", time.Unix(0, 0)}}, "$$NOW"}}
}
func NewAgentEvidenceWorkspaceRepository(db *mongo.Database) *WorkspaceRepository {
	return &WorkspaceRepository{collection: db.Collection("workspaces")}
}
func NewAgentEvidenceEnvironmentRepository(db *mongo.Database) *EnvironmentApplicationRepository {
	return &EnvironmentApplicationRepository{environments: db.Collection("environments"), applications: db.Collection("applications")}
}
func NewAgentEvidenceAuditRepository(db *mongo.Database) *AuditEventRepository {
	return &AuditEventRepository{collection: db.Collection("audit_events")}
}
