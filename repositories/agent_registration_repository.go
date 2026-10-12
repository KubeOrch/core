package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
func (r *AgentRegistrationRepository) PutRegistration(v models.AgentRegistration) {
	_, _ = r.registrations.ReplaceOne(context.Background(), bson.M{"_id": v.ID}, v, options.Replace().SetUpsert(true))
}
func (r *AgentRegistrationRepository) GetRegistration(id primitive.ObjectID) (models.AgentRegistration, bool) {
	var v models.AgentRegistration
	err := r.registrations.FindOne(context.Background(), bson.M{"_id": id}).Decode(&v)
	return v, err == nil
}
func (r *AgentRegistrationRepository) PutSession(v models.AgentSession) {
	_, _ = r.sessions.ReplaceOne(context.Background(), bson.M{"_id": v.ID}, v, options.Replace().SetUpsert(true))
}
func (r *AgentRegistrationRepository) GetSession(id primitive.ObjectID) (models.AgentSession, bool) {
	var v models.AgentSession
	err := r.sessions.FindOne(context.Background(), bson.M{"_id": id}).Decode(&v)
	return v, err == nil
}
func (r *AgentRegistrationRepository) UpdateSession(v models.AgentSession) { r.PutSession(v) }
func (r *AgentRegistrationRepository) ConsumeEnrollment(id primitive.ObjectID, secret string, now time.Time) (models.AgentRegistration, bool) {
	var v models.AgentRegistration
	err := r.registrations.FindOneAndUpdate(context.Background(), bson.M{"_id": id, "status": models.AgentPending, "enrollment_expires_at": bson.M{"$gt": now}, "secret_hash": hash(secret)}, bson.M{"$set": bson.M{"status": models.AgentActive, "updated_at": now}, "$unset": bson.M{"secret_hash": ""}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&v)
	return v, err == nil
}
func (r *AgentRegistrationRepository) AuthenticateSession(id primitive.ObjectID, credential string) (models.AgentSession, bool) {
	var v models.AgentSession
	err := r.sessions.FindOne(context.Background(), bson.M{"_id": id, "credential_hash": hash(credential)}).Decode(&v)
	return v, err == nil
}
func (r *AgentRegistrationRepository) RevokeRegistration(id primitive.ObjectID, now time.Time) bool {
	res, err := r.registrations.UpdateOne(context.Background(), bson.M{"_id": id, "status": bson.M{"$ne": models.AgentRevoked}}, bson.M{"$set": bson.M{"status": models.AgentRevoked, "revoked_at": now, "updated_at": now}})
	if err != nil || res.MatchedCount != 1 {
		return false
	}
	_, _ = r.sessions.UpdateMany(context.Background(), bson.M{"registration_id": id}, bson.M{"$set": bson.M{"revoked_at": now}})
	return true
}
func hash(v string) string { h := sha256.Sum256([]byte(v)); return hex.EncodeToString(h[:]) }
