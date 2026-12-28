package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
)

var ErrInvalidAuditQuery = errors.New("invalid audit query")

type AuditEventRepository struct{ collection *mongo.Collection }

func NewAuditEventRepository() *AuditEventRepository {
	var coll *mongo.Collection
	if database.AuditEventColl != nil {
		coll, _ = database.AuditEventColl.Clone(options.Collection().SetWriteConcern(writeconcern.Majority()))
	}
	return &AuditEventRepository{collection: coll}
}
func (r *AuditEventRepository) Append(ctx context.Context, event *models.AuditEvent) error {
	if r.collection == nil {
		return errors.New("audit database unavailable")
	}
	_, err := r.collection.InsertOne(ctx, event)
	return err
}
func (r *AuditEventRepository) List(ctx context.Context, workspaceID primitive.ObjectID, query models.AuditQuery) ([]models.AuditEvent, string, error) {
	filter, err := BuildAuditFilter(workspaceID, query)
	if err != nil {
		return nil, "", err
	}
	if r.collection == nil {
		return nil, "", errors.New("audit database unavailable")
	}
	cursor, err := r.collection.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}).SetLimit(int64(query.Limit+1)))
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = cursor.Close(ctx) }()
	events := make([]models.AuditEvent, 0)
	if err := cursor.All(ctx, &events); err != nil {
		return nil, "", err
	}
	next := ""
	if len(events) > query.Limit {
		events = events[:query.Limit]
		next = EncodeAuditCursor(workspaceID, query, events[len(events)-1])
	}
	return events, next, nil
}

// Filter fingerprint binds cursors to the entire query, not only the workspace.
func auditFingerprint(workspaceID primitive.ObjectID, q models.AuditQuery) [32]byte {
	q.Cursor = ""
	q.Limit = 0
	data, _ := json.Marshal(struct {
		Workspace primitive.ObjectID
		Query     models.AuditQuery
	}{workspaceID, q})
	return sha256.Sum256(data)
}

type auditCursor struct {
	Scope [32]byte           `json:"s"`
	Time  time.Time          `json:"t"`
	ID    primitive.ObjectID `json:"i"`
}

func EncodeAuditCursor(workspaceID primitive.ObjectID, q models.AuditQuery, event models.AuditEvent) string {
	raw, _ := json.Marshal(auditCursor{auditFingerprint(workspaceID, q), event.CreatedAt, event.ID})
	return base64.RawURLEncoding.EncodeToString(raw)
}
func BuildAuditFilter(workspaceID primitive.ObjectID, q models.AuditQuery) (bson.M, error) {
	if (q.ActorType != "" && !models.ValidAuditActorType(q.ActorType)) || (q.ResourceType != "" && !models.ValidAuditResourceType(q.ResourceType)) || workspaceID.IsZero() || q.Limit < 1 || q.Limit > 100 || (q.Action != "" && !models.ValidAuditAction(q.Action)) || (q.Outcome != "" && !models.ValidAuditOutcome(q.Outcome)) || (!q.From.IsZero() && !q.To.IsZero() && q.From.After(q.To)) {
		return nil, ErrInvalidAuditQuery
	}
	filter := bson.M{"workspace_id": workspaceID}
	if q.ActorType != "" {
		filter["actor_type"] = q.ActorType
	}
	if q.ResourceType != "" {
		filter["resource_type"] = q.ResourceType
	}
	if !q.ResourceID.IsZero() {
		filter["resource_id"] = q.ResourceID
	}
	if q.Action != "" {
		filter["action"] = q.Action
	}
	if q.Outcome != "" {
		filter["outcome"] = q.Outcome
	}
	if !q.ActorID.IsZero() {
		filter["actor_id"] = q.ActorID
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
	if q.Cursor != "" {
		if len(q.Cursor) > 1024 {
			return nil, ErrInvalidCursor
		}
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil {
			return nil, ErrInvalidCursor
		}
		var cursor auditCursor
		if json.Unmarshal(raw, &cursor) != nil || cursor.Scope != auditFingerprint(workspaceID, q) || cursor.Time.IsZero() || cursor.ID.IsZero() {
			return nil, fmt.Errorf("%w: audit scope", ErrInvalidCursor)
		}
		filter["$or"] = bson.A{bson.M{"created_at": bson.M{"$lt": cursor.Time}}, bson.M{"created_at": cursor.Time, "_id": bson.M{"$lt": cursor.ID}}}
	}
	return filter, nil
}
