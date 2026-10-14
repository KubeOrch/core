package repositories

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

func (r *AgentRegistrationRepository) SwapActiveSessionContext(ctx context.Context, id, expected, next primitive.ObjectID, now time.Time) (bool, error) {
	if r.registrations == nil {
		return false, errors.New("agent registration collection unavailable")
	}
	filter := bson.M{"_id": id, "status": models.AgentActive, "current_session_id": expected, "$expr": alertSourceAvailable()}
	if expected == primitive.NilObjectID {
		delete(filter, "current_session_id")
		filter["$or"] = bson.A{bson.M{"current_session_id": bson.M{"$exists": false}}, bson.M{"current_session_id": expected}}
	}
	result, err := r.registrations.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"current_session_id": next, "updated_at": now}})
	if err != nil {
		return false, err
	}
	return result.MatchedCount == 1, nil
}
