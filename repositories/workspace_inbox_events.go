package repositories

import (
	"context"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// InboxEvents reads authoritative occurrences in one bounded query. Its positive
// projection never loads source-controlled text, delivery credentials/outcomes,
// acknowledgement history, or operation receipts into the personal inbox.
func (r *WorkspaceAlertRepository) InboxEvents(ctx context.Context, workspace primitive.ObjectID, follows []models.WorkspaceInboxFollow, cutoff time.Time) ([]models.WorkspaceAlertEvent, error) {
	if !r.Ready() || workspace.IsZero() || len(follows) > models.WorkspaceInboxFollowLimit || cutoff.IsZero() {
		return nil, models.ErrWorkspaceInboxUnavailable
	}
	clauses := bson.A{}
	ruleIDs := bson.A{}
	for _, follow := range follows {
		if follow.Enabled && follow.StartedAt.Before(cutoff) {
			ruleIDs = append(ruleIDs, follow.RuleID)
			clauses = append(clauses, bson.M{"rule_id": follow.RuleID, "fired_at": bson.M{"$gt": follow.StartedAt, "$lte": cutoff}})
		}
	}
	if len(clauses) == 0 {
		return []models.WorkspaceAlertEvent{}, nil
	}
	// An occurrence with no trustworthy time cannot be classified as before or
	// after the recipient's follow boundary. Do not silently turn that unknown
	// attribution into an empty inbox through the subsequent range predicate.
	invalidTime := bson.M{"workspace_id": workspace, "rule_id": bson.M{"$in": ruleIDs}, "$or": bson.A{bson.M{"$expr": bson.M{"$ne": bson.A{bson.M{"$type": "$fired_at"}, "date"}}}, bson.M{"fired_at": bson.M{"$lte": time.UnixMilli(0)}}, bson.M{"fired_at": bson.M{"$gt": time.UnixMilli(253402300799999)}}}}
	bad, err := r.events.CountDocuments(ctx, invalidTime, options.Count().SetLimit(1))
	if err != nil {
		return nil, err
	}
	if bad != 0 {
		return nil, models.ErrWorkspaceInboxUnavailable
	}
	filter := bson.M{"workspace_id": workspace, "$or": clauses}
	if err := r.oversized(ctx, r.events, filter); err != nil {
		return nil, err
	}
	projection := bson.M{}
	for _, field := range []string{"_id", "workspace_id", "environment_id", "registration_id", "rule_id", "rule_revision", "user_id", "namespace", "condition", "severity", "object_uid", "object_name", "group_version", "resource", "phase", "failed_count", "observed_at", "received_at", "fired_at"} {
		projection[field] = 1
	}
	findOptions := options.Find().SetProjection(projection).SetLimit(models.WorkspaceInboxReadLimit + 1).SetSort(bson.D{{Key: "fired_at", Value: -1}, {Key: "_id", Value: -1}})
	cursor, err := r.events.Find(ctx, filter, findOptions)
	if err != nil {
		return nil, err
	}
	defer closeMongoCursor(ctx, cursor, "workspace_inbox_events")
	rows := []models.WorkspaceAlertEvent{}
	if err = cursor.All(ctx, &rows); err != nil {
		return nil, err
	}
	if len(rows) > models.WorkspaceInboxReadLimit {
		return nil, models.ErrWorkspaceInboxUnavailable
	}
	return rows, nil
}
