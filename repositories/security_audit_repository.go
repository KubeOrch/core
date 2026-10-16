package repositories

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
)

var ErrSecurityAuditQuota = errors.New("security audit capacity unavailable")

const (
	SecurityAuditAnonymousHourlyOperations     = 4096
	SecurityAuditAuthenticatedHourlyOperations = 16384
	SecurityAuditActorHourlyOperations         = 128
)

type SecurityAuditPosition struct {
	Time time.Time
	ID   primitive.ObjectID
}

type SecurityAuditRepository struct {
	events  *mongo.Collection
	budgets *mongo.Collection
	users   *mongo.Collection
	once    sync.Once
	err     error
}

func NewSecurityAuditRepository(db *mongo.Database) *SecurityAuditRepository {
	r := &SecurityAuditRepository{}
	if db != nil {
		opts := options.Collection().SetWriteConcern(writeconcern.Majority())
		r.events = db.Collection("security_audit_events", opts)
		r.budgets = db.Collection("security_audit_budgets", opts)
		r.users = db.Collection("users")
	}
	return r
}

func NewConfiguredSecurityAuditRepository() *SecurityAuditRepository {
	return NewSecurityAuditRepository(database.Database)
}

func (r *SecurityAuditRepository) ensureIndexes(ctx context.Context) error {
	if r.events == nil || r.budgets == nil {
		return errors.New("security audit database unavailable")
	}
	r.once.Do(func() {
		_, r.err = r.events.Indexes().CreateMany(ctx, []mongo.IndexModel{
			{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetName("security_audit_expiry").SetExpireAfterSeconds(0)},
			{Keys: bson.D{{Key: "operation_id", Value: 1}, {Key: "phase", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "actor_id", Value: 1}, {Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}},
			{Keys: bson.D{{Key: "subject_id", Value: 1}, {Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}},
			{Keys: bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}},
		})
		if r.err == nil {
			_, r.err = r.budgets.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)})
		}
	})
	return r.err
}

// Reserve allocates both append slots before effects. Losing or failed requests
// consume their reservation; no lease expiry can reopen an in-flight operation.
func (r *SecurityAuditRepository) Reserve(ctx context.Context, actor primitive.ObjectID, now time.Time) error {
	if err := r.ensureIndexes(ctx); err != nil {
		return err
	}
	hour := now.UTC().Truncate(time.Hour)
	if !actor.IsZero() {
		if err := r.reserveCounter(ctx, "actor:"+actor.Hex()+":"+hour.Format(time.RFC3339), SecurityAuditActorHourlyOperations, hour); err != nil {
			return err
		}
		return r.reserveCounter(ctx, "authenticated:"+hour.Format(time.RFC3339), SecurityAuditAuthenticatedHourlyOperations, hour)
	}
	return r.reserveCounter(ctx, "anonymous:"+hour.Format(time.RFC3339), SecurityAuditAnonymousHourlyOperations, hour)
}

func (r *SecurityAuditRepository) reserveCounter(ctx context.Context, key string, operations int, hour time.Time) error {
	filter := bson.M{"_id": key, "slots": bson.M{"$lte": int64(operations*2 - 2)}}
	update := bson.M{"$inc": bson.M{"slots": int64(2)}, "$setOnInsert": bson.M{"expires_at": hour.Add(72 * time.Hour)}}
	_, err := r.budgets.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		// Another instance may have initialized this still-available counter.
		result, retryErr := r.budgets.UpdateOne(ctx, filter, bson.M{"$inc": bson.M{"slots": int64(2)}})
		if retryErr != nil {
			return retryErr
		}
		if result.MatchedCount == 0 {
			return ErrSecurityAuditQuota
		}
		return nil
	}
	return err
}

func (r *SecurityAuditRepository) Append(ctx context.Context, event models.SecurityAuditEvent) error {
	if err := r.ensureIndexes(ctx); err != nil {
		return err
	}
	_, err := r.events.InsertOne(ctx, event)
	return err
}

func (r *SecurityAuditRepository) CurrentUser(ctx context.Context, id primitive.ObjectID) (*models.User, error) {
	if r.users == nil || id.IsZero() {
		return nil, mongo.ErrNoDocuments
	}
	var user models.User
	// Query equality/type predicates can match an array element. Expression
	// $type checks the exact BSON field before projection can hide malformed state.
	filter := bson.M{"_id": id, "$expr": bson.M{"$and": bson.A{
		bson.M{"$eq": bson.A{bson.M{"$type": "$_id"}, "objectId"}},
		bson.M{"$eq": bson.A{bson.M{"$type": "$role"}, "string"}},
		bson.M{"$in": bson.A{"$role", bson.A{"admin", "user"}}},
		bson.M{"$in": bson.A{bson.M{"$type": "$deleted_at"}, bson.A{"missing", "null"}}},
	}}}
	err := r.users.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1, "role": 1})).Decode(&user)
	return &user, err
}

func (r *SecurityAuditRepository) List(ctx context.Context, actor primitive.ObjectID, platform bool, q models.SecurityAuditQuery, after SecurityAuditPosition, now time.Time) ([]models.SecurityAuditEvent, bool, error) {
	if err := r.ensureIndexes(ctx); err != nil {
		return nil, false, err
	}
	filter := bson.M{"expires_at": bson.M{"$gt": now}}
	clauses := bson.A{}
	if !platform {
		clauses = append(clauses, bson.M{"$or": bson.A{bson.M{"actor_id": actor}, bson.M{"subject_id": actor}}})
	}
	if !after.ID.IsZero() {
		clauses = append(clauses, bson.M{"$or": bson.A{bson.M{"created_at": bson.M{"$lt": after.Time}}, bson.M{"created_at": after.Time, "_id": bson.M{"$lt": after.ID}}}})
	}
	if len(clauses) > 0 {
		filter["$and"] = clauses
	}
	if q.Action != "" {
		filter["action"] = q.Action
	}
	if q.Outcome != "" {
		filter["outcome"] = q.Outcome
	}
	dates := bson.M{}
	if !q.From.IsZero() {
		dates["$gte"] = q.From
	}
	if !q.To.IsZero() {
		dates["$lte"] = q.To
	}
	if len(dates) > 0 {
		filter["created_at"] = dates
	}
	cursor, err := r.events.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}).SetLimit(int64(q.Limit+1)))
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = cursor.Close(ctx) }()
	events := []models.SecurityAuditEvent{}
	// Decode only a bounded positive schema, never an arbitrary legacy document.
	for cursor.Next(ctx) {
		var raw bson.Raw
		if err := cursor.Decode(&raw); err != nil {
			return nil, false, err
		}
		if len(raw) > 2048 {
			return nil, false, errors.New("security evidence invalid")
		}
		elements, err := raw.Elements()
		if err != nil {
			return nil, false, err
		}
		for _, element := range elements {
			switch element.Key() {
			case "_id", "operation_id", "request_id", "actor_type", "actor_id", "subject_id", "action", "outcome", "reason", "created_at", "expires_at", "phase":
			default:
				return nil, false, errors.New("security evidence invalid")
			}
		}
		var event models.SecurityAuditEvent
		if err := bson.Unmarshal(raw, &event); err != nil {
			return nil, false, err
		}
		events = append(events, event)
	}
	if err := cursor.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(events) > q.Limit
	return events, hasMore, nil
}
