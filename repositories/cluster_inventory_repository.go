package repositories

import (
	"context"
	"errors"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// All management inventory lookups include workspace ownership in Mongo itself.
func (r *AgentRegistrationRepository) FindObservationSource(ctx context.Context, workspace, id primitive.ObjectID) (models.AgentRegistration, bool, error) {
	var registration models.AgentRegistration
	if r.registrations == nil {
		return registration, false, errors.New("agent registration collection unavailable")
	}
	err := r.registrations.FindOne(ctx, bson.M{"_id": id, "workspace_id": workspace}).Decode(&registration)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return registration, false, nil
	}
	return registration, err == nil, err
}
func (r *AgentRegistrationRepository) ListObservationSources(ctx context.Context, workspace, environment, before primitive.ObjectID, limit int) ([]models.AgentRegistration, error) {
	if r.registrations == nil {
		return nil, errors.New("agent registration collection unavailable")
	}
	filter := bson.M{"workspace_id": workspace}
	if !environment.IsZero() {
		filter["environment_id"] = environment
	}
	if !before.IsZero() {
		filter["_id"] = bson.M{"$lt": before}
	}
	cursor, err := r.registrations.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "_id", Value: -1}}).SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = cursor.Close(ctx) }()
	rows := []models.AgentRegistration{}
	err = cursor.All(ctx, &rows)
	return rows, err
}
