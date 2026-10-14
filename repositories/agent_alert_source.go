package repositories

import (
	"context"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"time"
)

func alertSourceAvailable() bson.M {
	return bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$alert_source.expires_at", time.Unix(0, 0)}}, "$$NOW"}}
}
func alertSourceResource(condition string) bson.M {
	if condition == "job_failed" {
		return bson.M{"group": "batch", "version": "v1", "resource": "jobs"}
	}
	return bson.M{"group": "", "version": "v1", "resource": "pods"}
}
func alertSourceRegistration(rule *models.WorkspaceAlertRule, session primitive.ObjectID) bson.M {
	f := bson.M{"_id": rule.RegistrationID, "workspace_id": rule.WorkspaceID, "environment_id": rule.EnvironmentID, "namespace": rule.Namespace, "status": models.AgentActive, "revoked_at": nil, "capabilities": "observe", "$and": bson.A{bson.M{"$or": bson.A{bson.M{"resources": nil}, bson.M{"resources": bson.M{"$elemMatch": alertSourceResource(rule.Condition)}}}}, bson.M{"$or": bson.A{bson.M{"current_session_id": nil}, bson.M{"current_session_id": primitive.NilObjectID}, bson.M{"current_session_id": session}}}}}
	return f
}
func alertSourceSession(rule *models.WorkspaceAlertRule, session primitive.ObjectID) bson.M {
	return bson.M{"_id": session, "registration_id": rule.RegistrationID, "workspace_id": rule.WorkspaceID, "environment_id": rule.EnvironmentID, "namespace": rule.Namespace, "revoked_at": nil, "capabilities": "observe", "resources": bson.M{"$elemMatch": alertSourceResource(rule.Condition)}, "$expr": bson.M{"$gt": bson.A{"$expires_at", bson.M{"$add": bson.A{"$$NOW", 15000}}}}}
}

// Registration fencing protects revoke and session rotation. Heartbeats may
// extend expiry; an already expired source never becomes alert evidence.
func (r *AgentRegistrationRepository) AcquireAlertSource(ctx context.Context, rule *models.WorkspaceAlertRule, session primitive.ObjectID, token string, received time.Time) error {
	if r.registrations == nil || r.sessions == nil || session.IsZero() || token == "" {
		return models.ErrWorkspaceAlertUnavailable
	}
	f := alertSourceRegistration(rule, session)
	f["$expr"] = bson.M{"$and": bson.A{alertSourceAvailable(), bson.M{"$lte": bson.A{received, "$$NOW"}}, bson.M{"$gt": bson.A{received, bson.M{"$subtract": bson.A{"$$NOW", 105000}}}}}}
	p := mongo.Pipeline{{{Key: "$set", Value: bson.M{"alert_source": bson.M{"token": token, "session_id": session, "expires_at": bson.M{"$add": bson.A{"$$NOW", 30000}}}}}}}
	result, err := r.registrations.UpdateOne(ctx, f, p)
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return models.ErrWorkspaceAlertConflict
	}
	n, err := r.sessions.CountDocuments(ctx, alertSourceSession(rule, session), options.Count().SetLimit(1))
	if err == nil && n != 1 {
		err = models.ErrWorkspaceAlertConflict
	}
	if err != nil {
		_ = r.ReleaseAlertSource(ctx, rule.RegistrationID, token)
	}
	return err
}
func (r *AgentRegistrationRepository) CheckAlertSource(ctx context.Context, rule *models.WorkspaceAlertRule, session primitive.ObjectID, token string, received time.Time) error {
	if r.registrations == nil || r.sessions == nil {
		return models.ErrWorkspaceAlertUnavailable
	}
	f := alertSourceRegistration(rule, session)
	f["alert_source.token"] = token
	f["alert_source.session_id"] = session
	f["$expr"] = bson.M{"$and": bson.A{bson.M{"$gt": bson.A{"$alert_source.expires_at", "$$NOW"}}, bson.M{"$lte": bson.A{received, "$$NOW"}}, bson.M{"$gt": bson.A{received, bson.M{"$subtract": bson.A{"$$NOW", 120000}}}}}}
	n, err := r.registrations.CountDocuments(ctx, f, options.Count().SetLimit(1))
	if err != nil {
		return err
	}
	if n != 1 {
		return models.ErrWorkspaceAlertConflict
	}
	n, err = r.sessions.CountDocuments(ctx, alertSourceSession(rule, session), options.Count().SetLimit(1))
	if err == nil && n != 1 {
		return models.ErrWorkspaceAlertConflict
	}
	return err
}
func (r *AgentRegistrationRepository) ReleaseAlertSource(ctx context.Context, id primitive.ObjectID, token string) error {
	if r.registrations == nil {
		return models.ErrWorkspaceAlertUnavailable
	}
	_, err := r.registrations.UpdateOne(ctx, bson.M{"_id": id, "alert_source.token": token}, bson.M{"$unset": bson.M{"alert_source": ""}})
	return err
}
