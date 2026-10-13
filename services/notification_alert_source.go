package services

import (
	"context"
	"errors"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/utils/config"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

var ErrAlertSourceUnauthorized = errors.New("alert source authorization unavailable")

func acquireLegacyAlertSource(ctx context.Context, owner primitive.ObjectID, kind models.AlertRuleType, details map[string]interface{}) (func(), error) {
	mode, err := config.GetDeploymentMode()
	if err != nil || mode != config.DeploymentCommunity {
		return nil, ErrAlertSourceUnauthorized
	}
	if database.Database == nil {
		return nil, ErrAlertSourceUnauthorized
	}
	return acquireLegacyAlertSourceCollections(ctx, database.WorkflowColl, database.Database.Collection("clusters"), owner, kind, details)
}
func acquireLegacyAlertSourceCollections(ctx context.Context, workflows, clusters *mongo.Collection, owner primitive.ObjectID, kind models.AlertRuleType, details map[string]interface{}) (func(), error) {
	if owner.IsZero() {
		return nil, ErrAlertSourceUnauthorized
	}
	value := func(key string) string { s, _ := details[key].(string); return s }
	switch kind {
	case models.AlertRuleTypeWorkflow:
		id, err := primitive.ObjectIDFromHex(value("workflow_id"))
		if err != nil || workflows == nil {
			return nil, ErrAlertSourceUnauthorized
		}
		lease := primitive.NewObjectID()
		filter := LegacyWorkflowFilter(bson.M{"_id": id, "owner_id": owner, "deleted_at": nil, "migration_pending": bson.M{"$ne": true}})
		result, err := workflows.UpdateOne(ctx, filter, bson.M{"$push": bson.M{"legacy_read_leases": lease}})
		if err != nil || result.MatchedCount != 1 {
			return nil, ErrAlertSourceUnauthorized
		}
		return func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = workflows.UpdateOne(cleanup, LegacyWorkflowFilter(bson.M{"_id": id}), bson.M{"$pull": bson.M{"legacy_read_leases": lease}})
		}, nil
	case models.AlertRuleTypeCluster, models.AlertRuleTypeResource:
		if clusters == nil {
			return nil, ErrAlertSourceUnauthorized
		}
		filter := bson.M{"workspace_id": bson.M{"$in": bson.A{nil, primitive.NilObjectID}}, "$or": bson.A{bson.M{"user_id": owner}, bson.M{"shared_with": owner}}}
		if raw := value("cluster_id"); raw != "" {
			id, err := primitive.ObjectIDFromHex(raw)
			if err != nil {
				return nil, ErrAlertSourceUnauthorized
			}
			filter["_id"] = id
		} else if name := value("cluster_name"); name != "" {
			filter["name"] = name
		} else {
			return nil, ErrAlertSourceUnauthorized
		}
		if clusters.FindOne(ctx, filter).Err() != nil {
			return nil, ErrAlertSourceUnauthorized
		}
		return func() {}, nil
	default:
		return nil, ErrAlertSourceUnauthorized
	}
}
