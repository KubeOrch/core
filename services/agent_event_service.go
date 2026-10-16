package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var (
	ErrAgentEventScope       = errors.New("agent event scope denied")
	ErrAgentEventUnavailable = errors.New("agent event service unavailable")
	ErrAgentEventCursor      = errors.New("invalid agent event cursor")
	ErrAgentEventLimit       = errors.New("invalid agent event limit")
	ErrAgentEventCapability  = errors.New("agent event capability denied")
)

const agentEventCursorTTL = 5 * time.Minute

// AgentWorkspaceReadAuthorization is intentionally a value object. HTTP
// middleware can populate it from the canonical workspace authorization and
// the service rechecks every source and current membership scope at read time.
type AgentWorkspaceReadAuthorization struct {
	WorkspaceID         primitive.ObjectID
	ActorID             primitive.ObjectID
	MembershipID        primitive.ObjectID
	MembershipActive    bool
	Role                models.MembershipRole
	AccessScope         *models.ResourceAccessScope
	AccessScopeRevision int64
}

// NewAgentWorkspaceReadAuthorization adapts a validated workspace middleware
// value to the service proof. The caller must only invoke it after canonical
// membership middleware has accepted the current membership.
func NewAgentWorkspaceReadAuthorization(workspace, actor, membership primitive.ObjectID, role models.MembershipRole, scope *models.ResourceAccessScope, revision int64) AgentWorkspaceReadAuthorization {
	return AgentWorkspaceReadAuthorization{WorkspaceID: workspace, ActorID: actor, MembershipID: membership, MembershipActive: true, Role: role, AccessScope: scope, AccessScopeRevision: revision}
}

type AgentEventFilter struct {
	RegistrationID primitive.ObjectID
	EnvironmentID  primitive.ObjectID
	Namespace      string
	Kind           string
	Source         string
	From           time.Time
	To             time.Time
	Limit          int
	Cursor         string
}

type AgentLogFilter struct {
	RegistrationID primitive.ObjectID
	EnvironmentID  primitive.ObjectID
	Namespace      string
	Stream         string
	From           time.Time
	To             time.Time
	Limit          int
	Cursor         string
}

type AgentEventLogStore interface {
	AppendEvent(context.Context, models.AgentEvent) error
	AppendLog(context.Context, models.AgentLogLine) error
	ListEvents(context.Context, models.AgentEventListQuery) ([]models.AgentEvent, error)
	ListLogs(context.Context, models.AgentLogListQuery) ([]models.AgentLogLine, error)
}

// AgentEventEnvironmentStore lets production wiring prove that the selected
// environment still belongs to the workspace. Tests may omit it when the
// registration fixture itself is the environment proof.
type AgentEventEnvironmentStore interface {
	GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error)
}

type agentCursor struct {
	Version        int    `json:"v"`
	Kind           string `json:"kind"`
	ExpiresAt      int64  `json:"exp"`
	ActorID        string `json:"actor"`
	WorkspaceID    string `json:"workspace"`
	MembershipID   string `json:"membership"`
	ScopeRevision  int64  `json:"scopeRevision"`
	RegistrationID string `json:"registration"`
	EnvironmentID  string `json:"environment"`
	Namespace      string `json:"namespace"`
	Source         string `json:"source,omitempty"`
	KindFilter     string `json:"kindFilter,omitempty"`
	Stream         string `json:"stream,omitempty"`
	From           int64  `json:"from,omitempty"`
	To             int64  `json:"to,omitempty"`
	Limit          int    `json:"limit"`
	BeforeAt       int64  `json:"beforeAt"`
	BeforeID       string `json:"beforeId"`
}

type AgentEventService struct {
	store        AgentEventLogStore
	agents       AgentStore
	environments AgentEventEnvironmentStore
	key          []byte
	now          func() time.Time
}

func (s *AgentEventService) WithEnvironments(store AgentEventEnvironmentStore) *AgentEventService {
	s.environments = store
	return s
}

func NewAgentEventService(store AgentEventLogStore, agents AgentStore, signingKey []byte) *AgentEventService {
	return &AgentEventService{store: store, agents: agents, key: append([]byte(nil), signingKey...), now: time.Now}
}

func (s *AgentEventService) ListEvents(ctx context.Context, auth AgentWorkspaceReadAuthorization, filter AgentEventFilter) (models.AgentEventPage, error) {
	page := models.AgentEventPage{Items: []models.AgentEvent{}}
	if s.store == nil {
		return page, ErrAgentEventUnavailable
	}
	if err := s.authorizeRead(ctx, auth, filter.RegistrationID, filter.EnvironmentID, filter.Namespace); err != nil {
		return page, err
	}
	if filter.Source != "" && filter.Source != filter.RegistrationID.Hex() {
		return page, ErrAgentEventScope
	}
	filter.Source = filter.RegistrationID.Hex()
	if err := validateAgentFilter(filter.Limit, filter.EnvironmentID, filter.Namespace, filter.From, filter.To); err != nil || !validAgentFilterText(filter.Kind, 128) {
		return page, err
	}
	query := models.AgentEventListQuery{WorkspaceID: auth.WorkspaceID, RegistrationID: filter.RegistrationID, EnvironmentID: filter.EnvironmentID, Namespace: filter.Namespace, Kind: filter.Kind, Source: filter.Source, From: filter.From.UTC(), To: filter.To.UTC(), Limit: normalizeAgentLimit(filter.Limit)}
	var cursor agentCursor
	if filter.Cursor != "" {
		var err error
		cursor, err = s.decodeCursor(filter.Cursor, "events", auth, filter.RegistrationID, filter.EnvironmentID, filter.Namespace, filter.Kind, "", filter.Source, filter.From, filter.To, filter.Limit)
		if err != nil {
			return page, err
		}
		query.BeforeAt = time.UnixMilli(cursor.BeforeAt).UTC()
		query.BeforeID, _ = primitive.ObjectIDFromHex(cursor.BeforeID)
	}
	rows, err := s.store.ListEvents(ctx, query)
	if err != nil {
		return page, err
	}
	items, more := boundedEvents(rows, query.Limit)
	page.Items = items
	page.HasMore = more
	if len(items) > 0 && more {
		last := items[len(items)-1]
		token, err := s.encodeCursor(agentCursor{Kind: "events", ActorID: auth.ActorID.Hex(), WorkspaceID: auth.WorkspaceID.Hex(), MembershipID: auth.MembershipID.Hex(), ScopeRevision: auth.AccessScopeRevision, RegistrationID: filter.RegistrationID.Hex(), EnvironmentID: filter.EnvironmentID.Hex(), Namespace: filter.Namespace, Source: filter.Source, KindFilter: filter.Kind, From: filter.From.UnixMilli(), To: filter.To.UnixMilli(), Limit: query.Limit, BeforeAt: last.OccurredAt.UnixMilli(), BeforeID: last.ID.Hex()})
		if err != nil {
			return models.AgentEventPage{}, err
		}
		page.NextCursor = &token
	}
	return page, nil
}

func (s *AgentEventService) ListLogs(ctx context.Context, auth AgentWorkspaceReadAuthorization, filter AgentLogFilter) (models.AgentLogPage, error) {
	page := models.AgentLogPage{Items: []models.AgentLogLine{}}
	if s.store == nil {
		return page, ErrAgentEventUnavailable
	}
	if err := s.authorizeRead(ctx, auth, filter.RegistrationID, filter.EnvironmentID, filter.Namespace); err != nil {
		return page, err
	}
	if err := validateAgentFilter(filter.Limit, filter.EnvironmentID, filter.Namespace, filter.From, filter.To); err != nil || !validAgentFilterText(filter.Stream, 32) {
		return page, err
	}
	query := models.AgentLogListQuery{WorkspaceID: auth.WorkspaceID, RegistrationID: filter.RegistrationID, EnvironmentID: filter.EnvironmentID, Namespace: filter.Namespace, Stream: filter.Stream, From: filter.From.UTC(), To: filter.To.UTC(), Limit: normalizeAgentLimit(filter.Limit)}
	if filter.Cursor != "" {
		cursor, err := s.decodeCursor(filter.Cursor, "logs", auth, filter.RegistrationID, filter.EnvironmentID, filter.Namespace, "", filter.Stream, "", filter.From, filter.To, filter.Limit)
		if err != nil {
			return page, err
		}
		query.BeforeAt = time.UnixMilli(cursor.BeforeAt).UTC()
		query.BeforeID, _ = primitive.ObjectIDFromHex(cursor.BeforeID)
	}
	rows, err := s.store.ListLogs(ctx, query)
	if err != nil {
		return page, err
	}
	items, more := boundedLogs(rows, query.Limit)
	page.Items = items
	page.HasMore = more
	if len(items) > 0 && more {
		last := items[len(items)-1]
		token, err := s.encodeCursor(agentCursor{Kind: "logs", ActorID: auth.ActorID.Hex(), WorkspaceID: auth.WorkspaceID.Hex(), MembershipID: auth.MembershipID.Hex(), ScopeRevision: auth.AccessScopeRevision, RegistrationID: filter.RegistrationID.Hex(), EnvironmentID: filter.EnvironmentID.Hex(), Namespace: filter.Namespace, Stream: filter.Stream, From: filter.From.UnixMilli(), To: filter.To.UnixMilli(), Limit: query.Limit, BeforeAt: last.OccurredAt.UnixMilli(), BeforeID: last.ID.Hex()})
		if err != nil {
			return models.AgentLogPage{}, err
		}
		page.NextCursor = &token
	}
	return page, nil
}

// RecordEvent and RecordLog are the mTLS source-side append boundaries. They
// require the current registration/session and a capability; workspace pages
// remain read-only.
func (s *AgentEventService) RecordEvent(ctx context.Context, sessionID, registrationID primitive.ObjectID, credential string, event models.AgentEvent) error {
	if s.store == nil {
		return ErrAgentEventUnavailable
	}
	sess, reg, err := s.authorizeSession(ctx, sessionID, registrationID, credential, "observe")
	if err != nil {
		return err
	}
	if event.WorkspaceID != reg.WorkspaceID || event.EnvironmentID != reg.EnvironmentID || event.Namespace != reg.Namespace || event.RegistrationID != reg.ID || event.SessionID != sess.ID || event.Source != reg.ID.Hex() {
		return ErrAgentEventScope
	}
	return s.store.AppendEvent(ctx, event)
}
func (s *AgentEventService) RecordLog(ctx context.Context, sessionID, registrationID primitive.ObjectID, credential string, line models.AgentLogLine) error {
	if s.store == nil {
		return ErrAgentEventUnavailable
	}
	sess, reg, err := s.authorizeSession(ctx, sessionID, registrationID, credential, "logs")
	if err != nil {
		return err
	}
	if line.WorkspaceID != reg.WorkspaceID || line.EnvironmentID != reg.EnvironmentID || line.Namespace != reg.Namespace || line.RegistrationID != reg.ID || line.SessionID != sess.ID || line.Source != reg.ID.Hex() {
		return ErrAgentEventScope
	}
	return s.store.AppendLog(ctx, line)
}

func (s *AgentEventService) authorizeRead(ctx context.Context, auth AgentWorkspaceReadAuthorization, registrationID, environmentID primitive.ObjectID, namespace string) error {
	if auth.WorkspaceID.IsZero() || auth.ActorID.IsZero() || auth.MembershipID.IsZero() || !auth.MembershipActive || !auth.Role.IsValid() || !auth.Role.AllowsScope("agents:read") || registrationID.IsZero() || environmentID.IsZero() || namespace == "" || models.ValidateNamespaceRestrictions([]string{namespace}) != nil || !auth.AccessScope.AllowsNamespace(environmentID, namespace) {
		return ErrAgentEventScope
	}
	_, _, err := s.authorizeSource(ctx, auth.WorkspaceID, registrationID, environmentID, namespace)
	if err != nil {
		return err
	}
	if s.environments != nil {
		env, lookupErr := s.environments.GetEnvironment(ctx, auth.WorkspaceID, environmentID)
		if lookupErr != nil {
			return ErrAgentEventUnavailable
		}
		if env == nil || env.ID != environmentID || env.WorkspaceID != auth.WorkspaceID {
			return ErrAgentEventScope
		}
	}
	return nil
}
func (s *AgentEventService) authorizeSource(ctx context.Context, workspace, registrationID, environmentID primitive.ObjectID, namespace string) (models.AgentSession, models.AgentRegistration, error) {
	if s.agents == nil {
		return models.AgentSession{}, models.AgentRegistration{}, ErrAgentEventUnavailable
	}
	p, ok := s.agents.(AgentPersistence)
	if !ok {
		return models.AgentSession{}, models.AgentRegistration{}, ErrAgentEventUnavailable
	}
	reg, found, err := p.LookupRegistrationContext(ctx, registrationID)
	if err != nil {
		return models.AgentSession{}, models.AgentRegistration{}, ErrAgentEventUnavailable
	}
	if !found || reg.Status != models.AgentActive || reg.WorkspaceID != workspace || reg.EnvironmentID != environmentID || reg.Namespace != namespace || reg.CurrentSessionID.IsZero() {
		return models.AgentSession{}, models.AgentRegistration{}, ErrAgentEventScope
	}
	sess, found, err := p.LookupSessionContext(ctx, reg.CurrentSessionID)
	if err != nil {
		return models.AgentSession{}, models.AgentRegistration{}, ErrAgentEventUnavailable
	}
	if !found || sess.ID != reg.CurrentSessionID || sess.RegistrationID != reg.ID || sess.WorkspaceID != reg.WorkspaceID || sess.EnvironmentID != reg.EnvironmentID || sess.Namespace != reg.Namespace || sess.RevokedAt != nil || !sess.ExpiresAt.After(s.now()) {
		return models.AgentSession{}, models.AgentRegistration{}, ErrAgentEventScope
	}
	return sess, reg, nil
}
func (s *AgentEventService) authorizeSession(ctx context.Context, sessionID, registrationID primitive.ObjectID, credential, capability string) (models.AgentSession, models.AgentRegistration, error) {
	if s.agents == nil {
		return models.AgentSession{}, models.AgentRegistration{}, ErrAgentEventUnavailable
	}
	sess, reg, err := NewAgentRegistrationService(s.agents).AuthorizeSessionContext(ctx, sessionID, registrationID, credential)
	if err != nil {
		return sess, reg, err
	}
	if !hasAgentCapability(sess.Capabilities, capability) {
		return sess, reg, ErrAgentEventCapability
	}
	return sess, reg, nil
}

func (s *AgentEventService) encodeCursor(c agentCursor) (string, error) {
	if len(s.key) < 32 {
		return "", ErrAgentEventUnavailable
	}
	c.Version, c.ExpiresAt = 1, s.now().Add(agentEventCursorTTL).Unix()
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write(raw)
	packed := append(raw, mac.Sum(nil)...)
	return base64.RawURLEncoding.EncodeToString(packed), nil
}
func (s *AgentEventService) decodeCursor(token, kind string, auth AgentWorkspaceReadAuthorization, registrationID, environmentID primitive.ObjectID, namespace, kindFilter, stream, source string, from, to time.Time, limit int) (agentCursor, error) {
	var c agentCursor
	if len(s.key) < 32 || len(token) > 4096 {
		return c, ErrAgentEventCursor
	}
	packed, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(packed) < sha256.Size {
		return c, ErrAgentEventCursor
	}
	raw, sig := packed[:len(packed)-sha256.Size], packed[len(packed)-sha256.Size:]
	mac := hmac.New(sha256.New, s.key)
	mac.Write(raw)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return c, ErrAgentEventCursor
	}
	if json.Unmarshal(raw, &c) != nil || c.Version != 1 || c.Kind != kind || c.ExpiresAt <= s.now().Unix() || c.ActorID != auth.ActorID.Hex() || c.WorkspaceID != auth.WorkspaceID.Hex() || c.MembershipID != auth.MembershipID.Hex() || c.ScopeRevision != auth.AccessScopeRevision || c.RegistrationID != registrationID.Hex() || c.EnvironmentID != environmentID.Hex() || c.Namespace != namespace || c.KindFilter != kindFilter || c.Stream != stream || c.Source != source || c.Limit != normalizeAgentLimit(limit) || c.From != from.UnixMilli() || c.To != to.UnixMilli() {
		return c, ErrAgentEventCursor
	}
	if _, err = primitive.ObjectIDFromHex(c.BeforeID); err != nil || c.BeforeAt <= 0 {
		return c, ErrAgentEventCursor
	}
	return c, nil
}

func validateAgentFilter(limit int, env primitive.ObjectID, namespace string, from, to time.Time) error {
	if env.IsZero() || namespace == "" || len(namespace) > 253 || strings.ContainsAny(namespace, " /\\\r\n") || models.ValidateNamespaceRestrictions([]string{namespace}) != nil || (limit != 0 && (limit < 1 || limit > models.MaxAgentPageSize)) || (!from.IsZero() && !to.IsZero() && from.After(to)) {
		return ErrAgentEventLimit
	}
	return nil
}
func normalizeAgentLimit(v int) int {
	if v == 0 {
		return 50
	}
	return v
}

func validAgentFilterText(value string, max int) bool {
	return len(value) <= max && !strings.ContainsAny(value, "\x00\r\n")
}
func hasAgentCapability(caps []string, wanted string) bool {
	for _, c := range caps {
		if c == wanted {
			return true
		}
	}
	return false
}
func boundedEvents(rows []models.AgentEvent, limit int) ([]models.AgentEvent, bool) {
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	items := make([]models.AgentEvent, 0, len(rows))
	size := 2
	for _, item := range rows {
		encoded, _ := json.Marshal(item)
		if size+len(encoded)+1 > models.MaxAgentPageBytes && len(items) > 0 {
			return items, true
		}
		items = append(items, item)
		size += len(encoded) + 1
	}
	return items, more
}
func boundedLogs(rows []models.AgentLogLine, limit int) ([]models.AgentLogLine, bool) {
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	items := make([]models.AgentLogLine, 0, len(rows))
	size := 2
	for _, item := range rows {
		encoded, _ := json.Marshal(item)
		if size+len(encoded)+1 > models.MaxAgentPageBytes && len(items) > 0 {
			return items, true
		}
		items = append(items, item)
		size += len(encoded) + 1
	}
	return items, more
}
