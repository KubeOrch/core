package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"time"
)

type AgentRegistrationRepository struct{ registrations, sessions *mongo.Collection }

func NewAgentRegistrationRepository() *AgentRegistrationRepository {
	return &AgentRegistrationRepository{database.AgentRegistrationColl, database.AgentSessionColl}
}

// NewAgentRegistrationRepositoryWithDatabase isolates deployment/test stores
// without mutating the package's global Mongo collection handles.
func NewAgentRegistrationRepositoryWithDatabase(db *mongo.Database) *AgentRegistrationRepository {
	return &AgentRegistrationRepository{db.Collection("agent_registrations"), db.Collection("agent_sessions")}
}
func (r *AgentRegistrationRepository) PutRegistration(v models.AgentRegistration) error {
	return r.CreateRegistrationContext(context.Background(), v)
}
func (r *AgentRegistrationRepository) GetRegistration(id primitive.ObjectID) (models.AgentRegistration, bool) {
	v, ok, err := r.LookupRegistrationContext(context.Background(), id)
	return v, ok && err == nil
}
func (r *AgentRegistrationRepository) PutSession(v models.AgentSession) error {
	return r.CreateSessionContext(context.Background(), v)
}
func (r *AgentRegistrationRepository) GetSession(id primitive.ObjectID) (models.AgentSession, bool) {
	v, ok, err := r.LookupSessionContext(context.Background(), id)
	return v, ok && err == nil
}
func (r *AgentRegistrationRepository) UpdateSession(v models.AgentSession) error {
	// A compatibility setter must never replace a session or revive revocation.
	if r.sessions == nil {
		return errors.New("agent session collection unavailable")
	}
	res, err := r.sessions.UpdateOne(context.Background(), bson.M{"_id": v.ID, "revoked_at": bson.M{"$exists": false}, "last_sequence": bson.M{"$lt": v.LastSequence}}, bson.M{"$set": bson.M{"last_sequence": v.LastSequence, "last_heartbeat": v.LastHeartbeat, "expires_at": v.ExpiresAt}})
	if err == nil && res.MatchedCount != 1 {
		return errors.New("agent session update rejected")
	}
	return err
}
func (r *AgentRegistrationRepository) ConsumeEnrollment(id primitive.ObjectID, secret string, now time.Time) (models.AgentRegistration, bool) {
	v, ok, err := r.ConsumeEnrollmentContext(context.Background(), id, secret, now)
	return v, ok && err == nil
}
func (r *AgentRegistrationRepository) AuthenticateSession(id primitive.ObjectID, credential string) (models.AgentSession, bool) {
	v, ok, err := r.AuthenticateSessionContext(context.Background(), id, credential)
	return v, ok && err == nil
}
func (r *AgentRegistrationRepository) RevokeRegistration(id primitive.ObjectID, now time.Time) bool {
	v, ok, err := r.LookupRegistrationContext(context.Background(), id)
	if !ok || err != nil {
		return false
	}
	found, err := r.RevokeRegistrationContext(context.Background(), v.WorkspaceID, id, now)
	return found && err == nil
}
func hash(v string) string { h := sha256.Sum256([]byte(v)); return hex.EncodeToString(h[:]) }

func (r *AgentRegistrationRepository) CreateRegistrationContext(ctx context.Context, v models.AgentRegistration) error {
	if r.registrations == nil {
		return errors.New("agent registration collection unavailable")
	}
	quotaFinish, quotaErr := AdmitMetadata(ctx, r.registrations, v.WorkspaceID, "agent_registrations", &v, nil)
	if quotaErr != nil {
		return quotaErr
	}
	_, err := r.registrations.InsertOne(ctx, v)
	quotaFinish(err)
	err = AdmissionWriteError(err)
	return err
}
func (r *AgentRegistrationRepository) CreateSessionContext(ctx context.Context, v models.AgentSession) error {
	if r.sessions == nil {
		return errors.New("agent session collection unavailable")
	}
	_, err := r.sessions.InsertOne(ctx, v)
	return err
}
func (r *AgentRegistrationRepository) LookupRegistrationContext(ctx context.Context, id primitive.ObjectID) (models.AgentRegistration, bool, error) {
	var v models.AgentRegistration
	if r.registrations == nil {
		return v, false, errors.New("agent registration collection unavailable")
	}
	err := r.registrations.FindOne(ctx, bson.M{"_id": id}).Decode(&v)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return v, false, nil
	}
	return v, err == nil, err
}
func (r *AgentRegistrationRepository) LookupSessionContext(ctx context.Context, id primitive.ObjectID) (models.AgentSession, bool, error) {
	var v models.AgentSession
	if r.sessions == nil {
		return v, false, errors.New("agent session collection unavailable")
	}
	err := r.sessions.FindOne(ctx, bson.M{"_id": id}).Decode(&v)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return v, false, nil
	}
	return v, err == nil, err
}
func (r *AgentRegistrationRepository) ConsumeEnrollmentContext(ctx context.Context, id primitive.ObjectID, secret string, now time.Time) (models.AgentRegistration, bool, error) {
	var v models.AgentRegistration
	if r.registrations == nil {
		return v, false, errors.New("agent registration collection unavailable")
	}
	err := r.registrations.FindOneAndUpdate(ctx, bson.M{"_id": id, "status": models.AgentPending, "enrollment_expires_at": bson.M{"$gt": now}, "secret_hash": hash(secret)}, bson.M{"$set": bson.M{"status": models.AgentActive, "updated_at": now}, "$unset": bson.M{"secret_hash": ""}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&v)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return v, false, nil
	}
	return v, err == nil, err
}
func (r *AgentRegistrationRepository) AuthenticateSessionContext(ctx context.Context, id primitive.ObjectID, credential string) (models.AgentSession, bool, error) {
	var v models.AgentSession
	if r.sessions == nil {
		return v, false, errors.New("agent session collection unavailable")
	}
	err := r.sessions.FindOne(ctx, bson.M{"_id": id, "credential_hash": hash(credential)}).Decode(&v)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return v, false, nil
	}
	return v, err == nil, err
}
func (r *AgentRegistrationRepository) AdvanceSessionContext(ctx context.Context, id primitive.ObjectID, seq uint64, now, expires time.Time) (models.AgentSession, bool, error) {
	var v models.AgentSession
	if r.sessions == nil {
		return v, false, errors.New("agent session collection unavailable")
	}
	err := r.sessions.FindOneAndUpdate(ctx, bson.M{"_id": id, "revoked_at": bson.M{"$exists": false}, "expires_at": bson.M{"$gt": now}, "$or": bson.A{bson.M{"last_sequence": bson.M{"$lt": seq}}, bson.M{"last_sequence": bson.M{"$exists": false}}}}, bson.M{"$set": bson.M{"last_sequence": seq, "last_heartbeat": now, "expires_at": expires}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&v)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return v, false, nil
	}
	return v, err == nil, err
}
func (r *AgentRegistrationRepository) RevokeRegistrationContext(ctx context.Context, workspace, id primitive.ObjectID, now time.Time) (bool, error) {
	if r.registrations == nil || r.sessions == nil {
		return false, errors.New("agent persistence unavailable")
	}
	res, err := r.registrations.UpdateOne(ctx, bson.M{"_id": id, "workspace_id": workspace, "$expr": alertSourceAvailable()}, bson.M{"$set": bson.M{"status": models.AgentRevoked, "revoked_at": now, "updated_at": now}})
	if err != nil {
		return false, err
	}
	if res.MatchedCount != 1 {
		blocked, lookupErr := r.registrations.CountDocuments(ctx, bson.M{"_id": id, "workspace_id": workspace, "$expr": bson.M{"$gt": bson.A{bson.M{"$ifNull": bson.A{"$alert_source.expires_at", time.Unix(0, 0)}}, "$$NOW"}}}, options.Count().SetLimit(1))
		if lookupErr != nil {
			return false, lookupErr
		}
		if blocked > 0 {
			return false, models.ErrAgentSourceBusy
		}
		return false, nil
	}
	_, err = r.sessions.UpdateMany(ctx, bson.M{"registration_id": id}, bson.M{"$set": bson.M{"revoked_at": now}})
	return true, err
}
