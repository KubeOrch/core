package services

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"sync"
	"time"
)

const TerminalTicketAudience = "terminal"

const maxTerminalTickets = 10000

var (
	ErrTerminalTicketInvalid = errors.New("invalid terminal session ticket")
	ErrTerminalTicketExpired = errors.New("terminal session ticket expired")
	ErrTerminalTicketReplay  = errors.New("terminal session ticket already used")
)

type terminalTicket struct {
	userID, resourceID primitive.ObjectID
	audience, method   string
	expiresAt, usedAt  time.Time
}

// TerminalTicketService is an in-process bounded ticket store. A Mongo atomic store can replace it for multi-node deployments.
type TerminalTicketService struct {
	mu    sync.Mutex
	items map[[32]byte]terminalTicket
	now   func() time.Time
}

func NewTerminalTicketService() *TerminalTicketService {
	return &TerminalTicketService{items: make(map[[32]byte]terminalTicket), now: time.Now}
}

var terminalTicketService = NewTerminalTicketService()

func GetTerminalTicketService() *TerminalTicketService { return terminalTicketService }
func (s *TerminalTicketService) Issue(userID, resourceID primitive.ObjectID, method string) (string, time.Time, error) {
	if userID.IsZero() || resourceID.IsZero() || method == "" {
		return "", time.Time{}, ErrTerminalTicketInvalid
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	hash := sha256.Sum256(raw)
	now := s.now().UTC()
	expires := now.Add(2 * time.Minute)
	s.mu.Lock()
	s.pruneLocked(now)
	if len(s.items) >= maxTerminalTickets {
		// Evict the oldest expiry first so issuance remains bounded under abuse.
		var oldest [32]byte
		var oldestExpiry time.Time
		for key, item := range s.items {
			if oldestExpiry.IsZero() || item.expiresAt.Before(oldestExpiry) {
				oldest, oldestExpiry = key, item.expiresAt
			}
		}
		if !oldestExpiry.IsZero() {
			delete(s.items, oldest)
		}
	}
	s.items[hash] = terminalTicket{userID: userID, resourceID: resourceID, audience: TerminalTicketAudience, method: method, expiresAt: expires}
	s.mu.Unlock()
	return base64.RawURLEncoding.EncodeToString(raw), expires, nil
}
func (s *TerminalTicketService) Consume(raw string, userID, resourceID primitive.ObjectID, audience, method string) error {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(decoded) != 32 {
		return ErrTerminalTicketInvalid
	}
	hash := sha256.Sum256(decoded)
	now := s.now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	ticket, ok := s.items[hash]
	if !ok {
		return ErrTerminalTicketInvalid
	}
	if !ticket.usedAt.IsZero() {
		return ErrTerminalTicketReplay
	}
	if !ticket.expiresAt.After(now) {
		delete(s.items, hash)
		return ErrTerminalTicketExpired
	}
	if ticket.userID != userID || ticket.resourceID != resourceID || ticket.audience != audience || ticket.method != method {
		return ErrTerminalTicketInvalid
	}
	ticket.usedAt = now
	s.items[hash] = ticket
	return nil
}

// ConsumeTerminalTicket validates audience/resource/method and returns the user
// identity embedded in the ticket for the WebSocket request context.
func (s *TerminalTicketService) ConsumeForResource(raw string, resourceID primitive.ObjectID, audience, method string) (primitive.ObjectID, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(decoded) != 32 {
		return primitive.NilObjectID, ErrTerminalTicketInvalid
	}
	hash := sha256.Sum256(decoded)
	now := s.now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	ticket, ok := s.items[hash]
	if !ok {
		return primitive.NilObjectID, ErrTerminalTicketInvalid
	}
	if !ticket.usedAt.IsZero() {
		return primitive.NilObjectID, ErrTerminalTicketReplay
	}
	if !ticket.expiresAt.After(now) {
		delete(s.items, hash)
		return primitive.NilObjectID, ErrTerminalTicketExpired
	}
	if ticket.resourceID != resourceID || ticket.audience != audience || ticket.method != method {
		return primitive.NilObjectID, ErrTerminalTicketInvalid
	}
	ticket.usedAt = now
	s.items[hash] = ticket
	return ticket.userID, nil
}
func (s *TerminalTicketService) pruneLocked(now time.Time) {
	for key, ticket := range s.items {
		if ticket.expiresAt.Before(now.Add(-10 * time.Minute)) {
			delete(s.items, key)
		}
	}
}
