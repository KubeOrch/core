package repositories

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"time"
)

const WorkspaceAlertOperationTimeout = 15 * time.Second

type WorkspaceAlertRepository struct {
	rules, events *mongo.Collection
	ready         error
}

func NewWorkspaceAlertRepository(ctx context.Context, db *mongo.Database) *WorkspaceAlertRepository {
	r := &WorkspaceAlertRepository{rules: db.Collection("alert_rules"), events: db.Collection("workspace_alert_events")}
	_, r.ready = r.rules.UpdateMany(ctx, bson.M{"workspace_id": bson.M{"$exists": false}}, bson.M{"$set": bson.M{"workspace_id": primitive.NilObjectID}})
	if r.ready != nil {
		return r
	}
	_, r.ready = r.rules.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "alert_receipts.key", Value: 1}}, Options: options.Index().SetName("workspace_alert_operation").SetUnique(true).SetPartialFilterExpression(bson.M{"schema_version": 1, "alert_receipts.key": bson.M{"$type": "string"}})})
	if r.ready != nil {
		return r
	}
	_, r.ready = r.events.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "rule_id", Value: 1}, {Key: "object_uid", Value: 1}}, Options: options.Index().SetName("workspace_alert_occurrence").SetUnique(true)})
	return r
}
func (r *WorkspaceAlertRepository) Ready() bool { return r != nil && r.ready == nil }
func alertError(err error) error {
	if errors.Is(err, mongo.ErrNoDocuments) {
		return models.ErrWorkspaceAlertNotFound
	}
	if mongo.IsDuplicateKeyError(err) {
		return models.ErrWorkspaceAlertConflict
	}
	return err
}
func alertMutation(result *mongo.UpdateResult, err error) error {
	if err != nil {
		return alertError(err)
	}
	if result.MatchedCount != 1 {
		return models.ErrWorkspaceAlertConflict
	}
	return nil
}
func alertSized(filter bson.M) bson.M {
	filter["$expr"] = bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, 65536}}
	return filter
}
func (r *WorkspaceAlertRepository) GetRule(ctx context.Context, w, id primitive.ObjectID) (models.WorkspaceAlertRule, error) {
	var row models.WorkspaceAlertRule
	if !r.Ready() {
		return row, models.ErrWorkspaceAlertUnavailable
	}
	err := r.rules.FindOne(ctx, alertSized(bson.M{"_id": id, "workspace_id": w, "schema_version": 1})).Decode(&row)
	return row, alertError(err)
}
func (r *WorkspaceAlertRepository) Original(ctx context.Context, u, id primitive.ObjectID) (models.WorkspaceAlertRule, error) {
	var row models.WorkspaceAlertRule
	if !r.Ready() {
		return row, models.ErrWorkspaceAlertUnavailable
	}
	err := r.rules.FindOne(ctx, alertSized(bson.M{"_id": id, "user_id": u})).Decode(&row)
	return row, alertError(err)
}
func (r *WorkspaceAlertRepository) Existing(ctx context.Context, w primitive.ObjectID, key string) (models.WorkspaceAlertRule, error) {
	var row models.WorkspaceAlertRule
	if !r.Ready() {
		return row, models.ErrWorkspaceAlertUnavailable
	}
	err := r.rules.FindOne(ctx, alertSized(bson.M{"workspace_id": w, "schema_version": 1, "alert_receipts.key": key})).Decode(&row)
	return row, alertError(err)
}
func (r *WorkspaceAlertRepository) CountRules(ctx context.Context, w primitive.ObjectID) (int64, error) {
	if !r.Ready() {
		return 0, models.ErrWorkspaceAlertUnavailable
	}
	return r.rules.CountDocuments(ctx, bson.M{"workspace_id": w, "schema_version": 1}, options.Count().SetLimit(32))
}
func (r *WorkspaceAlertRepository) Insert(ctx context.Context, row models.WorkspaceAlertRule) error {
	if !r.Ready() {
		return models.ErrWorkspaceAlertUnavailable
	}
	_, err := r.rules.InsertOne(ctx, row)
	return alertError(err)
}
func alertRuleExpired() bson.M {
	return bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$evaluation_until", time.Unix(0, 0)}}, "$$NOW"}}
}
func (r *WorkspaceAlertRepository) Update(ctx context.Context, row models.WorkspaceAlertRule, expected int64, receipt models.WorkspaceAlertReceipt) error {
	if !r.Ready() {
		return models.ErrWorkspaceAlertUnavailable
	}
	filter := bson.M{"_id": row.ID, "workspace_id": row.WorkspaceID, "schema_version": 1, "revision": expected, "alert_receipts.127": bson.M{"$exists": false}, "alert_receipts.key": bson.M{"$ne": receipt.Key}, "$expr": alertRuleExpired()}
	set := bson.M{"name": row.Name, "description": row.Description, "severity": row.Severity, "enabled": row.Enabled, "channels": row.Channels, "revision": row.Revision, "updated_at": row.UpdatedAt, "evaluation_status": row.EvaluationStatus, "evaluation_reason": "", "next_evaluation_at": time.Unix(0, 0)}
	if row.ArchivedAt != nil {
		set["archived_at"] = row.ArchivedAt
	}
	result, err := r.rules.UpdateOne(ctx, filter, bson.M{"$set": set, "$push": bson.M{"alert_receipts": receipt}})
	return alertMutation(result, err)
}
func (r *WorkspaceAlertRepository) Migrate(ctx context.Context, row models.WorkspaceAlertRule, expected int64) error {
	if !r.Ready() {
		return models.ErrWorkspaceAlertUnavailable
	}
	revision := any(expected)
	if expected == 0 {
		revision = bson.M{"$in": bson.A{nil, int64(0)}}
	}
	filter := bson.M{"_id": row.ID, "user_id": row.UserID, "workspace_id": primitive.NilObjectID, "revision": revision, "schema_version": bson.M{"$ne": 1}}
	// Whole-document replacement deliberately removes all old unsafe attribution,
	// conditions, channels, templates, errors and trigger history atomically.
	result, err := r.rules.ReplaceOne(ctx, filter, row)
	return alertMutation(result, err)
}

type WorkspaceAlertListQuery struct {
	WorkspaceID, UserID, EnvironmentID, RuleID, After primitive.ObjectID
	Namespace                                         string
	Scope                                             *models.ResourceAccessScope
	Limit                                             int
	Legacy                                            bool
	AfterFiredAt                                      time.Time
	Events                                            bool
}

func alertListFilter(q WorkspaceAlertListQuery) bson.M {
	f := bson.M{"workspace_id": q.WorkspaceID}
	if q.Legacy {
		f = bson.M{"workspace_id": primitive.NilObjectID, "user_id": q.UserID, "schema_version": bson.M{"$ne": 1}}
	}
	if !q.EnvironmentID.IsZero() {
		f["environment_id"] = q.EnvironmentID
	}
	if q.Namespace != "" {
		f["namespace"] = q.Namespace
	}
	if !q.RuleID.IsZero() {
		f["rule_id"] = q.RuleID
	}
	if !q.After.IsZero() {
		if q.Events {
			f["$and"] = bson.A{bson.M{"$or": bson.A{bson.M{"fired_at": bson.M{"$lt": q.AfterFiredAt}}, bson.M{"fired_at": q.AfterFiredAt, "_id": bson.M{"$lt": q.After}}}}}
		} else {
			f["_id"] = bson.M{"$lt": q.After}
		}
	}
	if q.Scope != nil && !q.Legacy {
		clauses := bson.A{}
		for _, g := range q.Scope.Environments {
			id, e := primitive.ObjectIDFromHex(g.EnvironmentID)
			if e == nil {
				clauses = append(clauses, bson.M{"environment_id": id, "namespace": bson.M{"$in": g.Namespaces}})
			}
		}
		if len(clauses) == 0 {
			f["_id"] = primitive.NilObjectID
		} else {
			f["$or"] = clauses
		}
	}
	return f
}
func (r *WorkspaceAlertRepository) oversized(ctx context.Context, coll *mongo.Collection, filter bson.M) error {
	n, err := coll.CountDocuments(ctx, bson.M{"$and": bson.A{filter, bson.M{"$expr": bson.M{"$gt": bson.A{bson.M{"$bsonSize": "$$ROOT"}, 65536}}}}}, options.Count().SetLimit(1))
	if err != nil {
		return err
	}
	if n > 0 {
		return models.ErrWorkspaceAlertUnavailable
	}
	return nil
}
func (r *WorkspaceAlertRepository) ListRules(ctx context.Context, q WorkspaceAlertListQuery) ([]models.WorkspaceAlertRule, error) {
	if !r.Ready() {
		return nil, models.ErrWorkspaceAlertUnavailable
	}
	f := alertListFilter(q)
	if !q.Legacy {
		f["schema_version"] = 1
	}
	if err := r.oversized(ctx, r.rules, f); err != nil {
		return nil, err
	}
	o := options.Find().SetLimit(int64(q.Limit + 1)).SetSort(bson.D{{Key: "_id", Value: -1}})
	if q.Legacy {
		o.SetProjection(bson.M{"_id": 1, "user_id": 1, "workspace_id": 1, "revision": 1, "created_at": 1, "updated_at": 1})
	}
	c, err := r.rules.Find(ctx, alertSized(f), o)
	if err != nil {
		return nil, err
	}
	defer closeMongoCursor(ctx, c, "workspace_alert_rules")
	rows := []models.WorkspaceAlertRule{}
	err = c.All(ctx, &rows)
	return rows, err
}
func (r *WorkspaceAlertRepository) GetEvent(ctx context.Context, w, id primitive.ObjectID) (models.WorkspaceAlertEvent, error) {
	var row models.WorkspaceAlertEvent
	if !r.Ready() {
		return row, models.ErrWorkspaceAlertUnavailable
	}
	err := r.events.FindOne(ctx, alertSized(bson.M{"_id": id, "workspace_id": w})).Decode(&row)
	return row, alertError(err)
}
func (r *WorkspaceAlertRepository) ListEvents(ctx context.Context, q WorkspaceAlertListQuery) ([]models.WorkspaceAlertEvent, error) {
	if !r.Ready() {
		return nil, models.ErrWorkspaceAlertUnavailable
	}
	q.Events = true
	filter := alertListFilter(q)
	if err := r.oversized(ctx, r.events, filter); err != nil {
		return nil, err
	}
	c, err := r.events.Find(ctx, alertSized(filter), options.Find().SetLimit(int64(q.Limit+1)).SetSort(bson.D{{Key: "fired_at", Value: -1}, {Key: "_id", Value: -1}}))
	if err != nil {
		return nil, err
	}
	defer closeMongoCursor(ctx, c, "workspace_alert_events")
	rows := []models.WorkspaceAlertEvent{}
	err = c.All(ctx, &rows)
	return rows, err
}
func (r *WorkspaceAlertRepository) EventStatus(ctx context.Context, row models.WorkspaceAlertEvent, expected int64, receipt models.WorkspaceAlertReceipt) error {
	if !r.Ready() {
		return models.ErrWorkspaceAlertUnavailable
	}
	f := bson.M{"_id": row.ID, "workspace_id": row.WorkspaceID, "revision": expected, "status": bson.M{"$ne": models.AlertEventResolved}, "alert_receipts.127": bson.M{"$exists": false}, "alert_receipts.key": bson.M{"$ne": receipt.Key}}
	set := bson.M{"status": row.Status, "revision": row.Revision, "acknowledged_by": row.AcknowledgedBy}
	if row.AcknowledgedAt != nil {
		set["acknowledged_at"] = row.AcknowledgedAt
	}
	if row.ResolvedAt != nil {
		set["resolved_at"] = row.ResolvedAt
	}
	result, err := r.events.UpdateOne(ctx, f, bson.M{"$set": set, "$push": bson.M{"alert_receipts": receipt}})
	return alertMutation(result, err)
}
func (r *WorkspaceAlertRepository) ClaimEvaluation(ctx context.Context, token string) (*models.WorkspaceAlertRule, error) {
	if !r.Ready() {
		return nil, models.ErrWorkspaceAlertUnavailable
	}
	f := bson.M{"schema_version": 1, "enabled": true, "archived_at": nil, "$expr": bson.M{"$and": bson.A{alertRuleExpired(), bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$next_evaluation_at", time.Unix(0, 0)}}, "$$NOW"}}}}}
	return r.claim(ctx, f, token)
}
func (r *WorkspaceAlertRepository) ClaimRule(ctx context.Context, w, id primitive.ObjectID, revision int64, token string) (*models.WorkspaceAlertRule, error) {
	return r.claim(ctx, bson.M{"_id": id, "workspace_id": w, "schema_version": 1, "revision": revision, "enabled": true, "archived_at": nil, "$expr": alertRuleExpired()}, token)
}
func (r *WorkspaceAlertRepository) claim(ctx context.Context, f bson.M, token string) (*models.WorkspaceAlertRule, error) {
	if !r.Ready() {
		return nil, models.ErrWorkspaceAlertUnavailable
	}
	var row models.WorkspaceAlertRule
	f["$expr"] = bson.M{"$and": bson.A{f["$expr"], bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, 65536}}}}
	p := mongo.Pipeline{{{Key: "$set", Value: bson.M{"evaluation_token": token, "evaluation_until": bson.M{"$add": bson.A{"$$NOW", 30000}}, "next_evaluation_at": bson.M{"$add": bson.A{"$$NOW", 10000}}}}}}
	err := r.rules.FindOneAndUpdate(ctx, f, p, options.FindOneAndUpdate().SetReturnDocument(options.After).SetSort(bson.D{{Key: "next_evaluation_at", Value: 1}, {Key: "_id", Value: 1}})).Decode(&row)
	return &row, alertError(err)
}
func alertEvaluationFilter(row *models.WorkspaceAlertRule) bson.M {
	return bson.M{"_id": row.ID, "workspace_id": row.WorkspaceID, "schema_version": 1, "revision": row.Revision, "enabled": true, "archived_at": nil, "evaluation_token": row.EvaluationToken, "$expr": bson.M{"$gt": bson.A{"$evaluation_until", "$$NOW"}}}
}
func (r *WorkspaceAlertRepository) CheckEvaluation(ctx context.Context, row *models.WorkspaceAlertRule) error {
	if !r.Ready() {
		return models.ErrWorkspaceAlertUnavailable
	}
	n, err := r.rules.CountDocuments(ctx, alertEvaluationFilter(row), options.Count().SetLimit(1))
	if err != nil {
		return err
	}
	if n != 1 {
		return models.ErrWorkspaceAlertConflict
	}
	return nil
}
func (r *WorkspaceAlertRepository) FinishEvaluation(ctx context.Context, row *models.WorkspaceAlertRule, status, reason string) error {
	if !r.Ready() {
		return models.ErrWorkspaceAlertUnavailable
	}
	p := mongo.Pipeline{{{Key: "$set", Value: bson.M{"evaluation_status": status, "evaluation_reason": reason, "last_evaluated_at": "$$NOW"}}}, {{Key: "$unset", Value: bson.A{"evaluation_token", "evaluation_until"}}}}
	res, err := r.rules.UpdateOne(ctx, alertEvaluationFilter(row), p)
	return alertMutation(res, err)
}
func (r *WorkspaceAlertRepository) ReleaseEvaluation(ctx context.Context, row *models.WorkspaceAlertRule) error {
	if !r.Ready() {
		return models.ErrWorkspaceAlertUnavailable
	}
	_, err := r.rules.UpdateOne(ctx, bson.M{"_id": row.ID, "evaluation_token": row.EvaluationToken}, bson.M{"$unset": bson.M{"evaluation_token": "", "evaluation_until": ""}})
	return err
}
func (r *WorkspaceAlertRepository) UpsertEvent(ctx context.Context, rule *models.WorkspaceAlertRule, event *models.WorkspaceAlertEvent) (models.WorkspaceAlertEvent, bool, error) {
	var old models.WorkspaceAlertEvent
	if !r.Ready() {
		return old, false, models.ErrWorkspaceAlertUnavailable
	}
	h := sha256.Sum256([]byte("workspace-alert:v1:" + rule.ID.Hex() + ":" + event.ObjectUID))
	copy(event.ID[:], h[:12])
	event.RuleID = rule.ID
	err := r.events.FindOne(ctx, bson.M{"_id": event.ID, "rule_id": rule.ID, "object_uid": event.ObjectUID}).Decode(&old)
	if err == nil {
		return old, false, nil
	}
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return old, false, err
	}
	if err = r.CheckEvaluation(ctx, rule); err != nil {
		return old, false, err
	}
	n, err := r.events.CountDocuments(ctx, bson.M{"rule_id": rule.ID}, options.Count().SetLimit(128))
	if err != nil {
		return old, false, err
	}
	if n >= 128 {
		return old, false, models.ErrWorkspaceAlertLimit
	}
	_, err = r.events.InsertOne(ctx, event)
	if mongo.IsDuplicateKeyError(err) {
		old, err = r.GetEvent(ctx, rule.WorkspaceID, event.ID)
		return old, false, err
	}
	return *event, err == nil, err
}
func (r *WorkspaceAlertRepository) NextDelivery(ctx context.Context) (models.WorkspaceAlertEvent, int, error) {
	var row models.WorkspaceAlertEvent
	if !r.Ready() {
		return row, 0, models.ErrWorkspaceAlertUnavailable
	}
	err := r.events.FindOne(ctx, alertSized(bson.M{"deliveries.status": "pending"}), options.FindOne().SetSort(bson.D{{Key: "fired_at", Value: 1}, {Key: "_id", Value: 1}})).Decode(&row)
	if err != nil {
		return row, 0, alertError(err)
	}
	for i, d := range row.Deliveries {
		if d.Status == "pending" {
			return row, i, nil
		}
	}
	return row, 0, models.ErrWorkspaceAlertNotFound
}
func (r *WorkspaceAlertRepository) ClaimDelivery(ctx context.Context, rule *models.WorkspaceAlertRule, id primitive.ObjectID, index int) (models.WorkspaceAlertEvent, error) {
	var row models.WorkspaceAlertEvent
	if !r.Ready() {
		return row, models.ErrWorkspaceAlertUnavailable
	}
	if index < 0 || index > 1 {
		return row, models.ErrWorkspaceAlertConflict
	}
	if err := r.CheckEvaluation(ctx, rule); err != nil {
		return row, err
	}
	path := fmt.Sprintf("deliveries.%d", index)
	f := bson.M{"_id": id, "workspace_id": rule.WorkspaceID, "rule_id": rule.ID, "rule_revision": rule.Revision, path + ".status": "pending"}
	// Modifier updates index arrays correctly. Aggregation $set dotted numeric
	// paths instead create a nested "0" field on every element and leave the
	// actual attempt pending, which would permit duplicate outbound requests.
	update := bson.M{"$set": bson.M{path + ".status": "unknown", path + ".attempt_token": rule.EvaluationToken, path + ".reason": "attempt_outcome_unknown"}, "$currentDate": bson.M{path + ".attempted_at": true}}
	err := r.events.FindOneAndUpdate(ctx, f, update, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&row)
	return row, alertError(err)
}
func (r *WorkspaceAlertRepository) FinishDelivery(ctx context.Context, id primitive.ObjectID, index int, token, status, reason string) error {
	if !r.Ready() {
		return models.ErrWorkspaceAlertUnavailable
	}
	if index < 0 || index > 1 {
		return models.ErrWorkspaceAlertConflict
	}
	path := fmt.Sprintf("deliveries.%d", index)
	res, err := r.events.UpdateOne(ctx, bson.M{"_id": id, path + ".status": "unknown", path + ".attempt_token": token}, bson.M{"$set": bson.M{path + ".status": status, path + ".reason": reason}})
	return alertMutation(res, err)
}

func (r *WorkspaceAlertRepository) SuppressDelivery(ctx context.Context, event models.WorkspaceAlertEvent, index int, reason string) error {
	if !r.Ready() {
		return models.ErrWorkspaceAlertUnavailable
	}
	if index < 0 || index > 1 {
		return models.ErrWorkspaceAlertConflict
	}
	path := fmt.Sprintf("deliveries.%d", index)
	res, err := r.events.UpdateOne(ctx, bson.M{"_id": event.ID, "workspace_id": event.WorkspaceID, "rule_revision": event.RuleRevision, path + ".status": "pending"}, bson.M{"$set": bson.M{path + ".status": "unavailable", path + ".reason": reason}})
	return alertMutation(res, err)
}
