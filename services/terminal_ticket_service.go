package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const TerminalTicketAudience = "terminal"
const terminalTicketTTL = 2 * time.Minute
const terminalTicketStoreTimeout = 3 * time.Second

var (
	ErrTerminalTicketInvalid          = errors.New("invalid or expired terminal session ticket")
	ErrTerminalTicketExpired          = ErrTerminalTicketInvalid
	ErrTerminalTicketReplay           = ErrTerminalTicketInvalid
	ErrTerminalTicketStoreUnavailable = errors.New("terminal session storage unavailable")
)

type TerminalTicketStore interface {
	Insert(context.Context, models.TerminalTicket) error
	Consume(context.Context, string, models.TerminalTicketBinding, time.Time) (*models.TerminalTicket, error)
}

// Production uses shared Mongo storage exclusively. Test stores must be explicit;
// a missing database or failed write can never fall back to process-local state.
type TerminalTicketService struct {
	store TerminalTicketStore
	now   func() time.Time
}

func NewTerminalTicketService(stores ...TerminalTicketStore) *TerminalTicketService {
	var store TerminalTicketStore = repositories.NewTerminalTicketRepository(nil)
	if len(stores) > 0 {
		store = stores[0]
	}
	return &TerminalTicketService{store: store, now: time.Now}
}

var terminalTicketService = NewTerminalTicketService()

func GetTerminalTicketService() *TerminalTicketService { return terminalTicketService }

func (s *TerminalTicketService) Issue(userID, resourceID primitive.ObjectID, method string) (string, time.Time, error) {
	return s.IssueContext(context.Background(), userID, resourceID, method)
}

func (s *TerminalTicketService) IssueContext(ctx context.Context, userID, resourceID primitive.ObjectID, method string) (string, time.Time, error) {
	if userID.IsZero() || resourceID.IsZero() || method != "exec" {
		return "", time.Time{}, ErrTerminalTicketInvalid
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, ErrTerminalTicketStoreUnavailable
	}
	hash := sha256.Sum256(raw)
	expires := s.now().UTC().Add(terminalTicketTTL)
	ctx, cancel := context.WithTimeout(ctx, terminalTicketStoreTimeout)
	defer cancel()
	if s.store == nil {
		return "", time.Time{}, ErrTerminalTicketStoreUnavailable
	}
	err := s.store.Insert(ctx, models.TerminalTicket{Hash: hex.EncodeToString(hash[:]), UserID: userID, ResourceID: resourceID, Audience: TerminalTicketAudience, Method: method, ExpiresAt: expires})
	if err != nil {
		return "", time.Time{}, ErrTerminalTicketStoreUnavailable
	}
	return base64.RawURLEncoding.EncodeToString(raw), expires, nil
}

func (s *TerminalTicketService) Consume(raw string, userID, resourceID primitive.ObjectID, audience, method string) error {
	if userID.IsZero() {
		return ErrTerminalTicketInvalid
	}
	_, err := s.consume(context.Background(), raw, models.TerminalTicketBinding{UserID: userID, ResourceID: resourceID, Audience: audience, Method: method})
	return err
}

func (s *TerminalTicketService) ConsumeForResource(raw string, resourceID primitive.ObjectID, audience, method string) (primitive.ObjectID, error) {
	return s.ConsumeForResourceContext(context.Background(), raw, resourceID, audience, method)
}

func (s *TerminalTicketService) ConsumeForResourceContext(ctx context.Context, raw string, resourceID primitive.ObjectID, audience, method string) (primitive.ObjectID, error) {
	return s.consume(ctx, raw, models.TerminalTicketBinding{ResourceID: resourceID, Audience: audience, Method: method})
}

func (s *TerminalTicketService) consume(ctx context.Context, raw string, binding models.TerminalTicketBinding) (primitive.ObjectID, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(decoded) != 32 || base64.RawURLEncoding.EncodeToString(decoded) != raw || binding.ResourceID.IsZero() || binding.Audience != TerminalTicketAudience || binding.Method != "exec" {
		return primitive.NilObjectID, ErrTerminalTicketInvalid
	}
	hash := sha256.Sum256(decoded)
	ctx, cancel := context.WithTimeout(ctx, terminalTicketStoreTimeout)
	defer cancel()
	if s.store == nil {
		return primitive.NilObjectID, ErrTerminalTicketStoreUnavailable
	}
	ticket, err := s.store.Consume(ctx, hex.EncodeToString(hash[:]), binding, s.now().UTC())
	if err != nil {
		return primitive.NilObjectID, ErrTerminalTicketStoreUnavailable
	}
	if ticket == nil || ticket.UserID.IsZero() {
		return primitive.NilObjectID, ErrTerminalTicketInvalid
	}
	return ticket.UserID, nil
}
