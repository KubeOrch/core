package repositories

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// AgentEventRepository stores only the bounded event/log projections exposed
// by the workspace read contract. It never stores raw Kubernetes objects.
type AgentEventRepository struct {
	events *mongo.Collection
	logs   *mongo.Collection
}

func NewAgentEventRepository(db *mongo.Database) *AgentEventRepository {
	if db == nil {
		return &AgentEventRepository{}
	}
	return &AgentEventRepository{events: db.Collection("agent_events"), logs: db.Collection("agent_log_lines")}
}

func (r *AgentEventRepository) EnsureIndexes(ctx context.Context) error {
	if r.events == nil || r.logs == nil {
		return errors.New("agent event store unavailable")
	}
	eventIndexes := []mongo.IndexModel{
		{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "registration_id", Value: 1}, {Key: "occurred_at", Value: -1}, {Key: "_id", Value: -1}}},
		{Keys: bson.D{{Key: "occurred_at", Value: 1}}, Options: options.Index().SetName("agent_events_retention").SetExpireAfterSeconds(int32((7 * 24 * time.Hour).Seconds()))},
	}
	logIndexes := []mongo.IndexModel{
		{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "registration_id", Value: 1}, {Key: "occurred_at", Value: -1}, {Key: "_id", Value: -1}}},
		{Keys: bson.D{{Key: "occurred_at", Value: 1}}, Options: options.Index().SetName("agent_log_lines_retention").SetExpireAfterSeconds(int32((7 * 24 * time.Hour).Seconds()))},
	}
	if _, err := r.events.Indexes().CreateMany(ctx, eventIndexes); err != nil {
		return err
	}
	_, err := r.logs.Indexes().CreateMany(ctx, logIndexes)
	return err
}

func (r *AgentEventRepository) AppendEvent(ctx context.Context, event models.AgentEvent) error {
	if r.events == nil {
		return errors.New("agent event store unavailable")
	}
	if err := event.Validate(); err != nil {
		return err
	}
	_, err := r.events.InsertOne(ctx, event)
	return err
}

func (r *AgentEventRepository) AppendLog(ctx context.Context, line models.AgentLogLine) error {
	if r.logs == nil {
		return errors.New("agent log store unavailable")
	}
	if err := line.Validate(); err != nil {
		return err
	}
	_, err := r.logs.InsertOne(ctx, line)
	return err
}

// TrimRetention enforces the second retention bound when a source has more
// than MaxAgentRetentionRows rows. Mongo TTL enforces the time bound; this
// explicit bounded trim protects a hot source even when timestamps are fresh.
func (r *AgentEventRepository) TrimRetention(ctx context.Context, workspace, registration primitive.ObjectID) error {
	if r.events == nil || r.logs == nil {
		return errors.New("agent event store unavailable")
	}
	if err := trimAgentCollection(ctx, r.events, workspace, registration); err != nil {
		return err
	}
	return trimAgentCollection(ctx, r.logs, workspace, registration)
}

func trimAgentCollection(ctx context.Context, collection *mongo.Collection, workspace, registration primitive.ObjectID) error {
	filter := bson.M{"workspace_id": workspace, "registration_id": registration}
	cur, err := collection.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "occurred_at", Value: -1}, {Key: "_id", Value: -1}}).SetSkip(models.MaxAgentRetentionRows).SetProjection(bson.M{"_id": 1}))
	if err != nil {
		return err
	}
	defer cur.Close(ctx)
	ids := make([]primitive.ObjectID, 0, 256)
	for cur.Next(ctx) {
		var row struct {
			ID primitive.ObjectID `bson:"_id"`
		}
		if err := cur.Decode(&row); err != nil {
			return err
		}
		ids = append(ids, row.ID)
		if len(ids) >= 1000 {
			if _, err := collection.DeleteMany(ctx, bson.M{"_id": bson.M{"$in": ids}, "workspace_id": workspace, "registration_id": registration}); err != nil {
				return err
			}
			ids = ids[:0]
		}
	}
	if err := cur.Err(); err != nil {
		return err
	}
	if len(ids) > 0 {
		_, err = collection.DeleteMany(ctx, bson.M{"_id": bson.M{"$in": ids}, "workspace_id": workspace, "registration_id": registration})
	}
	return err
}

func (r *AgentEventRepository) ListEvents(ctx context.Context, q models.AgentEventListQuery) ([]models.AgentEvent, error) {
	if r.events == nil {
		return nil, errors.New("agent event store unavailable")
	}
	filter := agentEventFilter(q)
	findOpts := options.Find().SetSort(bson.D{{Key: "occurred_at", Value: -1}, {Key: "_id", Value: -1}}).SetLimit(int64(q.Limit + 1))
	cur, err := r.events.Find(ctx, filter, findOpts)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var result []models.AgentEvent
	err = cur.All(ctx, &result)
	return result, err
}

func (r *AgentEventRepository) ListLogs(ctx context.Context, q models.AgentLogListQuery) ([]models.AgentLogLine, error) {
	if r.logs == nil {
		return nil, errors.New("agent log store unavailable")
	}
	filter := agentLogFilter(q)
	findOpts := options.Find().SetSort(bson.D{{Key: "occurred_at", Value: -1}, {Key: "_id", Value: -1}}).SetLimit(int64(q.Limit + 1))
	cur, err := r.logs.Find(ctx, filter, findOpts)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var result []models.AgentLogLine
	err = cur.All(ctx, &result)
	return result, err
}

func agentEventFilter(q models.AgentEventListQuery) bson.M {
	filter := bson.M{"workspace_id": q.WorkspaceID, "registration_id": q.RegistrationID}
	if !q.EnvironmentID.IsZero() {
		filter["environment_id"] = q.EnvironmentID
	}
	if q.Namespace != "" {
		filter["namespace"] = q.Namespace
	}
	if q.Kind != "" {
		filter["kind"] = q.Kind
	}
	if q.Source != "" {
		filter["source"] = q.Source
	}
	addTimeFilter(filter, q.From, q.To, q.BeforeAt, q.BeforeID)
	return filter
}

func agentLogFilter(q models.AgentLogListQuery) bson.M {
	filter := bson.M{"workspace_id": q.WorkspaceID, "registration_id": q.RegistrationID}
	if !q.EnvironmentID.IsZero() {
		filter["environment_id"] = q.EnvironmentID
	}
	if q.Namespace != "" {
		filter["namespace"] = q.Namespace
	}
	if q.Stream != "" {
		filter["stream"] = q.Stream
	}
	addTimeFilter(filter, q.From, q.To, q.BeforeAt, q.BeforeID)
	return filter
}

func addTimeFilter(filter bson.M, from, to, before time.Time, beforeID primitive.ObjectID) {
	rangeFilter := bson.M{}
	if !from.IsZero() {
		rangeFilter["$gte"] = from
	}
	if !to.IsZero() {
		rangeFilter["$lte"] = to
	}
	if !before.IsZero() && !beforeID.IsZero() {
		filter["$or"] = bson.A{bson.M{"occurred_at": bson.M{"$lt": before}}, bson.M{"occurred_at": before, "_id": bson.M{"$lt": beforeID}}}
	}
	if len(rangeFilter) > 0 {
		filter["occurred_at"] = rangeFilter
	}
}

// MemoryAgentEventRepository is used by service tests and keeps the same
// bounded, deterministic ordering as Mongo.
type MemoryAgentEventRepository struct {
	mu     sync.RWMutex
	events []models.AgentEvent
	logs   []models.AgentLogLine
}

func NewMemoryAgentEventRepository() *MemoryAgentEventRepository {
	return &MemoryAgentEventRepository{}
}
func (r *MemoryAgentEventRepository) AppendEvent(_ context.Context, e models.AgentEvent) error {
	if err := e.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	if len(r.events) > models.MaxAgentRetentionRows {
		sort.Slice(r.events, func(i, j int) bool {
			return newerTime(r.events[i].OccurredAt, r.events[i].ID, r.events[j].OccurredAt, r.events[j].ID)
		})
		r.events = r.events[:models.MaxAgentRetentionRows]
	}
	return nil
}
func (r *MemoryAgentEventRepository) AppendLog(_ context.Context, l models.AgentLogLine) error {
	if err := l.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, l)
	if len(r.logs) > models.MaxAgentRetentionRows {
		sort.Slice(r.logs, func(i, j int) bool {
			return newerTime(r.logs[i].OccurredAt, r.logs[i].ID, r.logs[j].OccurredAt, r.logs[j].ID)
		})
		r.logs = r.logs[:models.MaxAgentRetentionRows]
	}
	return nil
}
func (r *MemoryAgentEventRepository) ListEvents(ctx context.Context, q models.AgentEventListQuery) ([]models.AgentEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]models.AgentEvent, 0)
	for _, e := range r.events {
		if eventMatches(e, q) {
			result = append(result, e)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return newerTime(result[i].OccurredAt, result[i].ID, result[j].OccurredAt, result[j].ID)
	})
	if len(result) > q.Limit+1 {
		result = result[:q.Limit+1]
	}
	return result, nil
}
func (r *MemoryAgentEventRepository) ListLogs(ctx context.Context, q models.AgentLogListQuery) ([]models.AgentLogLine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]models.AgentLogLine, 0)
	for _, l := range r.logs {
		if logMatches(l, q) {
			result = append(result, l)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return newerTime(result[i].OccurredAt, result[i].ID, result[j].OccurredAt, result[j].ID)
	})
	if len(result) > q.Limit+1 {
		result = result[:q.Limit+1]
	}
	return result, nil
}
func newerTime(a time.Time, aid primitive.ObjectID, b time.Time, bid primitive.ObjectID) bool {
	if !a.Equal(b) {
		return a.After(b)
	}
	return aid.Hex() > bid.Hex()
}
func eventMatches(e models.AgentEvent, q models.AgentEventListQuery) bool {
	if e.WorkspaceID != q.WorkspaceID || e.RegistrationID != q.RegistrationID || (!q.EnvironmentID.IsZero() && e.EnvironmentID != q.EnvironmentID) || (q.Namespace != "" && e.Namespace != q.Namespace) || (q.Kind != "" && e.Kind != q.Kind) || (q.Source != "" && e.Source != q.Source) || (!q.From.IsZero() && e.OccurredAt.Before(q.From)) || (!q.To.IsZero() && e.OccurredAt.After(q.To)) {
		return false
	}
	return q.BeforeAt.IsZero() || e.OccurredAt.Before(q.BeforeAt) || (e.OccurredAt.Equal(q.BeforeAt) && e.ID.Hex() < q.BeforeID.Hex())
}
func logMatches(l models.AgentLogLine, q models.AgentLogListQuery) bool {
	if l.WorkspaceID != q.WorkspaceID || l.RegistrationID != q.RegistrationID || (!q.EnvironmentID.IsZero() && l.EnvironmentID != q.EnvironmentID) || (q.Namespace != "" && l.Namespace != q.Namespace) || (q.Stream != "" && l.Stream != q.Stream) || (!q.From.IsZero() && l.OccurredAt.Before(q.From)) || (!q.To.IsZero() && l.OccurredAt.After(q.To)) {
		return false
	}
	return q.BeforeAt.IsZero() || l.OccurredAt.Before(q.BeforeAt) || (l.OccurredAt.Equal(q.BeforeAt) && l.ID.Hex() < q.BeforeID.Hex())
}
