package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/utils/config"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

var (
	ErrSecurityAuditUnauthorized = errors.New("current account required")
	ErrSecurityAuditForbidden    = errors.New("current platform admin required")
	ErrSecurityAuditQuery        = errors.New("invalid security evidence query")
)

type SecurityAuditStore interface {
	Reserve(context.Context, primitive.ObjectID, time.Time) error
	Append(context.Context, models.SecurityAuditEvent) error
	CurrentUser(context.Context, primitive.ObjectID) (*models.User, error)
	List(context.Context, primitive.ObjectID, bool, models.SecurityAuditQuery, repositories.SecurityAuditPosition, time.Time) ([]models.SecurityAuditEvent, bool, error)
}

type SecurityAuditService struct{ store SecurityAuditStore }

func NewSecurityAuditService(store SecurityAuditStore) *SecurityAuditService {
	return &SecurityAuditService{store: store}
}

func (s *SecurityAuditService) CurrentUser(ctx context.Context, id primitive.ObjectID) (*models.User, error) {
	if id.IsZero() {
		return nil, ErrSecurityAuditUnauthorized
	}
	u, err := s.store.CurrentUser(ctx, id)
	if errors.Is(err, mongo.ErrNoDocuments) || (err == nil && (u == nil || u.ID != id || !u.IsActive())) {
		return nil, ErrSecurityAuditUnauthorized
	}
	return u, err
}

func (s *SecurityAuditService) Begin(ctx context.Context, action, requestID string, actor primitive.ObjectID) (models.SecurityAuditEvent, error) {
	event := models.SecurityAuditEvent{}
	if !models.ValidSecurityAuditAction(action) {
		return event, errors.New("invalid security action")
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.store.Reserve(ctx, actor, now); err != nil {
		return event, err
	}
	requestUUID, err := uuid.Parse(requestID)
	if err != nil || requestUUID == uuid.Nil {
		requestUUID = uuid.New()
	}
	event = models.SecurityAuditEvent{
		ID: primitive.NewObjectID(), OperationID: primitive.NewObjectID(), RequestID: requestUUID.String(),
		ActorType: "anonymous", ActorID: actor, SubjectID: actor, Action: action,
		Outcome: "attempted", Reason: "started", Phase: "attempted", CreatedAt: now, ExpiresAt: now.Add(models.SecurityAuditRetention),
	}
	if !actor.IsZero() {
		event.ActorType = "human"
	}
	return event, s.store.Append(ctx, event)
}

func (s *SecurityAuditService) Complete(ctx context.Context, attempted models.SecurityAuditEvent, actor primitive.ObjectID, succeeded bool, reason string) error {
	if !ValidSecurityAuditEvent(attempted) || attempted.Outcome != "attempted" {
		return errors.New("invalid security attempt")
	}
	event := attempted
	event.ID = primitive.NewObjectID()
	event.Phase = "completed"
	event.CreatedAt = time.Now().UTC().Truncate(time.Millisecond)
	event.Outcome, event.Reason = "failed", reason
	if succeeded {
		event.Outcome, event.Reason = "succeeded", "completed"
	}
	// Never attach a guessed user from failed email/password input. The caller
	// supplies an identity only after a trusted signature/password/code resolves it.
	if !actor.IsZero() {
		event.ActorID, event.SubjectID, event.ActorType = actor, actor, "human"
	}
	if !ValidSecurityAuditEvent(event) {
		return errors.New("invalid security completion")
	}
	return s.store.Append(ctx, event)
}

func ValidSecurityAuditEvent(e models.SecurityAuditEvent) bool {
	requestID, err := uuid.Parse(e.RequestID)
	if err != nil || requestID == uuid.Nil || e.RequestID != requestID.String() || e.ID.IsZero() || e.OperationID.IsZero() ||
		!models.ValidSecurityAuditAction(e.Action) || !models.ValidSecurityAuditReason(e.Outcome, e.Reason) ||
		!validSecurityAuditTime(e.CreatedAt) || !validSecurityAuditTime(e.ExpiresAt) || !e.ExpiresAt.After(e.CreatedAt) || e.ExpiresAt.Sub(e.CreatedAt) > models.SecurityAuditRetention ||
		(e.Outcome == "attempted" && e.Phase != "attempted") || (e.Outcome != "attempted" && e.Phase != "completed") {
		return false
	}
	return (e.ActorType == "anonymous" && e.ActorID.IsZero() && e.SubjectID.IsZero()) ||
		(e.ActorType == "human" && !e.ActorID.IsZero() && e.ActorID == e.SubjectID)
}

// BSON dates can represent years that JSON/RFC3339 cannot. Validate both dates
// before pagination or response serialization, including the lookahead record.
func validSecurityAuditTime(at time.Time) bool {
	_, offset := at.Zone()
	return !at.IsZero() && at.Year() >= 1 && at.Year() <= 9999 && offset == 0
}

type securityAuditCursor struct {
	Purpose string             `json:"purpose"`
	Actor   string             `json:"actor"`
	Role    string             `json:"role"`
	Scope   string             `json:"scope"`
	Query   string             `json:"query"`
	Time    time.Time          `json:"time"`
	ID      primitive.ObjectID `json:"id"`
	jwt.RegisteredClaims
}

func securityAuditFingerprint(q models.SecurityAuditQuery) string {
	q.Cursor = ""
	data, _ := json.Marshal(q)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (s *SecurityAuditService) List(ctx context.Context, actor primitive.ObjectID, platform bool, q models.SecurityAuditQuery) (models.SecurityAuditListResponse, error) {
	response := models.SecurityAuditListResponse{Items: []models.SecurityAuditEvent{}}
	u, err := s.CurrentUser(ctx, actor)
	if err != nil {
		return response, err
	}
	if platform && u.Role != models.RoleAdmin {
		return response, ErrSecurityAuditForbidden
	}
	if q.Limit < 1 || q.Limit > 50 || (q.Action != "" && !models.ValidSecurityAuditAction(q.Action)) ||
		(q.Outcome != "" && !models.ValidAuditOutcome(q.Outcome)) || (!q.From.IsZero() && !q.To.IsZero() && q.From.After(q.To)) || len(q.Cursor) > 2048 {
		return response, ErrSecurityAuditQuery
	}
	key := config.GetJWTSecret()
	if key == "" {
		return response, errors.New("security evidence signing unavailable")
	}
	scope := "account"
	if platform {
		scope = "platform"
	}
	now := time.Now().UTC()
	position := repositories.SecurityAuditPosition{}
	if q.Cursor != "" {
		claims := securityAuditCursor{}
		token, parseErr := jwt.ParseWithClaims(q.Cursor, &claims, func(*jwt.Token) (interface{}, error) { return []byte(key), nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
		if parseErr != nil || !token.Valid || claims.Purpose != "security_audit_page_v1" || claims.Actor != actor.Hex() || claims.Role != string(u.Role) || claims.Scope != scope || claims.Query != securityAuditFingerprint(q) || claims.Time.IsZero() || claims.ID.IsZero() {
			return response, ErrSecurityAuditQuery
		}
		position = repositories.SecurityAuditPosition{Time: claims.Time, ID: claims.ID}
	}
	events, hasMore, err := s.store.List(ctx, actor, platform, q, position, now)
	if err != nil {
		return response, err
	}
	for _, event := range events {
		if !ValidSecurityAuditEvent(event) || !event.ExpiresAt.After(now) || (!platform && event.ActorID != actor && event.SubjectID != actor) {
			return response, errors.New("security evidence invalid")
		}
	}
	if len(events) > q.Limit+1 || (hasMore != (len(events) > q.Limit)) {
		return response, errors.New("security evidence page invalid")
	}
	if hasMore {
		events = events[:q.Limit]
	}
	response.Items = events
	response.PageInfo.HasMore = hasMore
	if hasMore && len(events) > 0 {
		last := events[len(events)-1]
		claims := securityAuditCursor{Purpose: "security_audit_page_v1", Actor: actor.Hex(), Role: string(u.Role), Scope: scope,
			Query: securityAuditFingerprint(q), Time: last.CreatedAt, ID: last.ID,
			RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute)), IssuedAt: jwt.NewNumericDate(now)}}
		signed, signErr := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(key))
		if signErr != nil {
			return models.SecurityAuditListResponse{}, signErr
		}
		response.PageInfo.NextCursor = &signed
	}
	return response, nil
}
