package services

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// AuditRecorder accepts fixed fields only. ID and timestamp are server-generated.
type AuditRecorder interface {
	Record(context.Context, models.AuditEvent) error
}
type AuditEventStore interface {
	Append(context.Context, *models.AuditEvent) error
	List(context.Context, primitive.ObjectID, models.AuditQuery) ([]models.AuditEvent, string, error)
}
type AuditEventService struct{ store AuditEventStore }

func NewAuditEventService(store AuditEventStore) *AuditEventService {
	return &AuditEventService{store: store}
}
func (s *AuditEventService) Record(ctx context.Context, event models.AuditEvent) error {
	if !models.ValidAuditAction(event.Action) || !models.ValidAuditOutcome(event.Outcome) || event.ActorID.IsZero() || event.OperationID.IsZero() || (event.WorkspaceID.IsZero() && !(event.Action == "workspace.created" && event.Outcome != "succeeded")) {
		return errors.New("invalid audit event")
	}
	if id, err := uuid.Parse(event.RequestID); err == nil {
		event.RequestID = id.String()
	} else {
		event.RequestID = uuid.NewString()
	}
	event.ActorType = "human"
	if !event.TokenID.IsZero() {
		event.ActorType = "api-token"
	}
	if event.Action == "agent_cost.requested" || event.Action == "agent_event.recorded" || event.Action == "agent_log.recorded" {
		event.ActorType = "agent"
	}
	event.ResourceType = strings.SplitN(event.Action, ".", 2)[0]
	if event.ResourceType == "approval" {
		event.ResourceType = "plan"
	}
	event.ID = primitive.NewObjectID()
	event.CreatedAt = time.Now().UTC().Truncate(time.Millisecond)
	return s.store.Append(ctx, &event)
}
func (s *AuditEventService) List(ctx context.Context, id primitive.ObjectID, q models.AuditQuery) (models.AuditEventListResponse, error) {
	events, next, err := s.store.List(ctx, id, q)
	if events == nil {
		events = []models.AuditEvent{}
	}
	var cursor *string
	if next != "" {
		cursor = &next
	}
	return models.AuditEventListResponse{Items: events, PageInfo: models.PageInfo{NextCursor: cursor, HasMore: next != ""}}, err
}
