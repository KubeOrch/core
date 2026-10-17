package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

var ErrAgentEventScope = errors.New("current agent evidence scope required")
var ErrAgentEventCursor = errors.New("invalid agent evidence cursor")

type AgentEvidenceAccess interface {
	ImportAccess
	MembershipID() primitive.ObjectID
}
type AgentEvidenceQuery struct {
	EnvironmentID                 primitive.ObjectID
	Namespace, ResourceID, Cursor string
	Limit                         int
	Start, End                    time.Time
}
type AgentEventService struct {
	Store          *repositories.AgentEventRepository
	Agents         *repositories.AgentRegistrationRepository
	Memberships    DirectClusterMemberships
	Environments   ImportEnvironmentStore
	Tokens         *repositories.APITokenRepository
	Audit          AuditRecorder
	Observations   AgentObservationStore
	Key            []byte
	Now            func() time.Time
	afterReadClaim func(context.Context)
}

func NewAgentEventService(db *mongo.Database, key []byte) *AgentEventService {
	s := &AgentEventService{Key: append([]byte(nil), key...), Now: time.Now}
	if db != nil {
		s.Store = repositories.NewAgentEventRepository(db)
		s.Agents = repositories.NewAgentRegistrationRepositoryWithDatabase(db)
		s.Memberships = repositories.NewAgentEvidenceWorkspaceRepository(db)
		s.Environments = repositories.NewAgentEvidenceEnvironmentRepository(db)
		s.Tokens = repositories.NewAPITokenRepositoryWithCollection(db.Collection("api_tokens"))
		s.Audit = NewAuditEventService(repositories.NewAgentEvidenceAuditRepository(db))
		s.Observations = repositories.NewAgentObservationRepository(db)
	}
	return s
}
func (s *AgentEventService) ready() bool {
	return s != nil && s.Store.Ready() && s.Agents != nil && s.Memberships != nil && s.Environments != nil && s.Tokens != nil && s.Observations != nil && s.Audit != nil && len(s.Key) >= 32 && s.Now != nil
}
func (s *AgentEventService) now() time.Time { return s.Now().UTC().Truncate(time.Millisecond) }

type evidenceClaim struct {
	m        models.Membership
	token    *models.APIToken
	id       primitive.ObjectID
	reg      models.AgentRegistration
	sess     models.AgentSession
	source   models.AgentEvidenceSource
	received time.Time
	claim    string
	ctx      context.Context
	cancel   context.CancelFunc
}

func (s *AgentEventService) finish(c *evidenceClaim, outcome error) {
	if c == nil {
		return
	}
	defer c.cancel()
	if c.ctx.Err() != nil || !evidenceDefinitive(outcome) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if c.claim != "" {
		_ = s.Agents.ReleaseAlertSource(ctx, c.reg.ID, c.claim)
	}
	if !c.m.ID.IsZero() {
		_ = s.Memberships.ReleaseBuildPublicationPolicy(ctx, c.m.WorkspaceID, c.id)
	}
	if c.token != nil {
		_ = s.Tokens.ReleaseAgentEvidenceToken(ctx, c.token.ID, c.id)
	}
}
func evidenceDefinitive(err error) bool {
	return err == nil || errors.Is(err, ErrAgentEventScope) || errors.Is(err, ErrAgentEventCursor) || errors.Is(err, models.ErrAgentEvidenceBusy) || errors.Is(err, models.ErrAgentEvidenceLimit) || errors.Is(err, models.ErrAgentEvidenceReplay) || errors.Is(err, models.ErrAgentEvidenceInvalid) || errors.Is(err, models.ErrAgentEvidenceUnavailable) || errors.Is(err, ErrAgentNotFound) || errors.Is(err, ErrAgentRevoked) || errors.Is(err, ErrAgentExpired) || errors.Is(err, ErrAgentCapability)
}
func tokenAllowsEvidence(t models.APIToken, scope string, e primitive.ObjectID, ns string, now time.Time) bool {
	if t.ID.IsZero() || t.RevokedAt != nil || !t.ExpiresAt.After(now) || !observationContains(t.Scopes, scope) {
		return false
	}
	if len(t.EnvironmentIDs) > 0 && !observationContains(t.EnvironmentIDs, e.Hex()) {
		return false
	}
	if t.Namespaces != nil && (models.ValidateNamespaceRestrictions(t.Namespaces) != nil || !observationContains(t.Namespaces, ns)) {
		return false
	}
	return true
}
func (s *AgentEventService) beginRead(ctx context.Context, a AgentEvidenceAccess, token *models.APIToken, registration primitive.ObjectID, q AgentEvidenceQuery, kind string) (c *evidenceClaim, err error) {
	if !s.ready() {
		return nil, models.ErrAgentEvidenceUnavailable
	}
	if a == nil || a.WorkspaceID().IsZero() || a.UserID().IsZero() || registration.IsZero() || q.EnvironmentID.IsZero() || models.ValidateNamespaceRestrictions([]string{q.Namespace}) != nil || len(q.ResourceID) != 64 {
		return nil, ErrAgentEventScope
	}
	op, cancel := context.WithTimeout(ctx, 12*time.Second)
	c = &evidenceClaim{ctx: op, cancel: cancel, id: primitive.NewObjectID()}
	defer func() {
		if err != nil {
			s.finish(c, err)
		}
	}()
	m, found, lookupErr := s.Memberships.FindMembership(op, a.WorkspaceID(), a.UserID())
	if lookupErr != nil {
		return c, models.ErrAgentEvidenceUnavailable
	}
	scope := "agents:" + kind + ":read"
	if !found || m.ID.IsZero() || m.ID != a.MembershipID() || m.WorkspaceID != a.WorkspaceID() || m.UserID != a.UserID() || m.Status != models.MembershipStatusActive || !m.Role.IsValid() || m.Role != a.Role() || m.AccessScopeRevision != a.AccessScopeRevision() || m.AccessScope.Validate() != nil || !m.Role.AllowsScope(scope) || !m.AccessScope.AllowsNamespace(q.EnvironmentID, q.Namespace) || !a.AllowsNamespace(q.EnvironmentID, q.Namespace) {
		return c, ErrAgentEventScope
	}
	if token != nil {
		current, lookupErr := s.Tokens.Find(op, m.WorkspaceID, token.ID)
		if lookupErr != nil {
			return c, ErrAgentEventScope
		}
		if current.UserID != m.UserID || current.Hash != token.Hash || current.RotationCount != token.RotationCount || !tokenAllowsEvidence(current, scope, q.EnvironmentID, q.Namespace, s.now()) {
			return c, ErrAgentEventScope
		}
		if err = s.Tokens.AcquireAgentEvidenceToken(op, current, c.id); err != nil {
			return c, err
		}
		c.token = &current
	}
	if _, err = s.Memberships.AcquireInboxPolicy(op, m, c.id); err != nil {
		return c, models.ErrAgentEvidenceBusy
	}
	c.m = m
	env, lookupErr := s.Environments.GetEnvironment(op, m.WorkspaceID, q.EnvironmentID)
	if lookupErr != nil {
		if errors.Is(lookupErr, repositories.ErrEnvironmentNotFound) {
			return c, ErrAgentEventScope
		}
		return c, models.ErrAgentEvidenceUnavailable
	}
	if env == nil || env.ID != q.EnvironmentID || env.WorkspaceID != m.WorkspaceID {
		return c, ErrAgentEventScope
	}
	reg, sess, lookupErr := s.liveSource(op, m.WorkspaceID, registration, q.EnvironmentID, q.Namespace, kind)
	if lookupErr != nil {
		return c, lookupErr
	}
	c.reg, c.sess = reg, sess
	source, _, lookupErr := s.resourceForKind(op, reg, sess, q.ResourceID, kind)
	if lookupErr != nil {
		return c, lookupErr
	}
	c.claim = uuid.NewString()
	if err = s.Agents.AcquireEvidenceSource(op, reg, sess, c.claim, kind+".read", source.Resource); err != nil {
		c.claim = ""
		return c, err
	}
	source, received, lookupErr := s.resourceForKind(op, reg, sess, q.ResourceID, kind)
	if lookupErr != nil {
		return c, lookupErr
	}
	c.source, c.received = source, received
	if kind == "logs" && (source.Resource.Group != "" || source.Resource.Resource != "pods") {
		return c, ErrAgentEventScope
	}
	if s.afterReadClaim != nil {
		s.afterReadClaim(op)
	}
	return c, nil
}
func (s *AgentEventService) liveSource(ctx context.Context, w, registration, environment primitive.ObjectID, ns, kind string) (models.AgentRegistration, models.AgentSession, error) {
	env, environmentErr := s.Environments.GetEnvironment(ctx, w, environment)
	if environmentErr != nil {
		if errors.Is(environmentErr, repositories.ErrEnvironmentNotFound) {
			return models.AgentRegistration{}, models.AgentSession{}, ErrAgentEventScope
		}
		return models.AgentRegistration{}, models.AgentSession{}, models.ErrAgentEvidenceUnavailable
	}
	if env == nil || env.ID != environment || env.WorkspaceID != w {
		return models.AgentRegistration{}, models.AgentSession{}, ErrAgentEventScope
	}
	reg, found, err := s.Agents.LookupRegistrationContext(ctx, registration)
	if err != nil {
		return reg, models.AgentSession{}, models.ErrAgentEvidenceUnavailable
	}
	if !found || reg.ID != registration || reg.WorkspaceID != w || reg.EnvironmentID != environment || reg.Namespace != ns || reg.Status != models.AgentActive || reg.RevokedAt != nil || reg.CurrentSessionID.IsZero() || !observationContains(reg.Capabilities, "observe") || !observationContains(reg.Capabilities, kind+".read") {
		return reg, models.AgentSession{}, ErrAgentEventScope
	}
	sess, found, err := s.Agents.LookupSessionContext(ctx, reg.CurrentSessionID)
	if err != nil {
		return reg, sess, models.ErrAgentEvidenceUnavailable
	}
	if !found || sess.RegistrationID != reg.ID || sess.WorkspaceID != w || sess.EnvironmentID != environment || sess.Namespace != ns || sess.RevokedAt != nil || !sess.ExpiresAt.After(s.now().Add(15*time.Second)) || !observationContains(sess.Capabilities, "observe") || !observationContains(sess.Capabilities, kind+".read") {
		return reg, sess, models.ErrAgentEvidenceUnavailable
	}
	if kind == "rollouts" {
		if !explicitRolloutGrants(sess.Resources, reg.Resources) {
			return reg, sess, ErrAgentEventScope
		}
		for _, grant := range models.RolloutResources() {
			if !sessionObservationResourceAllowed(effectiveAgentResources(sess.Resources, reg.Resources), "apps/v1", grant.Resource) {
				return reg, sess, ErrAgentEventScope
			}
		}
	}
	return reg, sess, nil
}
func (s *AgentEventService) resource(ctx context.Context, reg models.AgentRegistration, sess models.AgentSession, key string) (models.AgentEvidenceSource, time.Time, error) {
	return s.resourceForKind(ctx, reg, sess, key, "events")
}
func (s *AgentEventService) resourceForKind(ctx context.Context, reg models.AgentRegistration, sess models.AgentSession, key, kind string) (models.AgentEvidenceSource, time.Time, error) {
	state, err := s.Store.Observation(ctx, reg.WorkspaceID, reg.EnvironmentID, reg.ID)
	if err != nil {
		return models.AgentEvidenceSource{}, time.Time{}, models.ErrAgentEvidenceUnavailable
	}
	now := s.now()
	if state.SessionID != sess.ID || state.RegistrationID != reg.ID || state.WorkspaceID != reg.WorkspaceID || state.EnvironmentID != reg.EnvironmentID || state.ReceivedAt.Before(now.Add(-2*time.Minute)) || state.ReceivedAt.After(now.Add(5*time.Second)) {
		return models.AgentEvidenceSource{}, time.Time{}, models.ErrAgentEvidenceUnavailable
	}
	for _, obj := range state.Objects {
		if obj.Namespace != reg.Namespace || observedResourceID(obj) != key {
			continue
		}
		gv := strings.Split(obj.GroupVersion, "/")
		resource := models.AgentEvidenceResource{Version: gv[0], Resource: obj.Resource, Name: obj.Name, UID: obj.UID}
		if len(gv) == 2 {
			resource.Group, resource.Version = gv[0], gv[1]
		}
		source := models.AgentEvidenceSource{RegistrationID: reg.ID.Hex(), SessionID: sess.ID.Hex(), WorkspaceID: reg.WorkspaceID.Hex(), EnvironmentID: reg.EnvironmentID.Hex(), Namespace: reg.Namespace, ResourceID: key, Resource: resource}
		valid := source.Valid()
		if kind == "rollouts" {
			valid = source.ValidDeployment()
		}
		if !valid || !sessionObservationResourceAllowed(effectiveAgentResources(sess.Resources, reg.Resources), obj.GroupVersion, obj.Resource) || !observationManagedScopeAllowed(obj, reg.WorkspaceID, reg.EnvironmentID) {
			return source, state.ReceivedAt, ErrAgentEventScope
		}
		return source, state.ReceivedAt, nil
	}
	return models.AgentEvidenceSource{}, state.ReceivedAt, ErrAgentEventScope
}
func (s *AgentEventService) validateFinal(c *evidenceClaim, kind string) error {
	if c.ctx.Err() != nil {
		return c.ctx.Err()
	}
	if err := s.Agents.CheckEvidenceSource(c.ctx, c.reg.ID, c.sess.ID, c.claim); err != nil {
		return err
	}
	reg, sess, err := s.liveSource(c.ctx, c.reg.WorkspaceID, c.reg.ID, c.reg.EnvironmentID, c.reg.Namespace, kind)
	if err != nil {
		return err
	}
	source, stamp, err := s.resourceForKind(c.ctx, reg, sess, c.source.ResourceID, kind)
	if err != nil {
		return err
	}
	if source != c.source || !stamp.Equal(c.received) {
		return models.ErrAgentEvidenceUnavailable
	}
	if !c.m.ID.IsZero() {
		m, found, err := s.Memberships.FindMembership(c.ctx, c.m.WorkspaceID, c.m.UserID)
		if err != nil {
			return models.ErrAgentEvidenceUnavailable
		}
		if !found || m.ID != c.m.ID || m.Status != models.MembershipStatusActive || m.Role != c.m.Role || m.AccessScopeRevision != c.m.AccessScopeRevision || !reflect.DeepEqual(m.AccessScope, c.m.AccessScope) {
			return ErrAgentEventScope
		}
	}
	if c.token != nil {
		t, err := s.Tokens.Find(c.ctx, c.token.WorkspaceID, c.token.ID)
		if err != nil || t.Hash != c.token.Hash || t.RotationCount != c.token.RotationCount || !tokenAllowsEvidence(t, "agents:"+kind+":read", reg.EnvironmentID, reg.Namespace, s.now()) {
			return ErrAgentEventScope
		}
	}
	return nil
}
func (s *AgentEventService) ingest(ctx context.Context, session, identity primitive.ObjectID, credential, kind string, raw []byte) (replayed bool, err error) {
	if !s.ready() {
		return false, models.ErrAgentEvidenceUnavailable
	}
	op, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	sess, reg, err := NewAgentRegistrationService(s.Agents).AuthorizeSessionContext(op, session, identity, credential)
	if err != nil {
		return false, err
	}
	if reg.ID != identity || sess.ID != session || reg.WorkspaceID != sess.WorkspaceID || reg.EnvironmentID != sess.EnvironmentID || reg.Namespace != sess.Namespace || !observationContains(sess.Capabilities, kind+".read") || !observationContains(sess.Capabilities, "observe") {
		return false, ErrAgentCapability
	}
	liveReg, liveSession, sourceErr := s.liveSource(op, reg.WorkspaceID, reg.ID, reg.EnvironmentID, reg.Namespace, kind)
	if sourceErr != nil {
		return false, sourceErr
	}
	if liveSession.ID != sess.ID {
		return false, ErrAgentRevoked
	}
	reg, sess = liveReg, liveSession
	now := s.now()
	record := repositories.AgentEvidenceBatchRecord{Kind: kind, ReceivedAt: now}
	var source models.AgentEvidenceSource
	if kind == "events" {
		var batch models.AgentEventBatch
		if models.DecodeAgentEvidence(raw, &batch) != nil || !batch.Valid(now) {
			return false, models.ErrAgentEvidenceInvalid
		}
		record.BatchID, record.Sequence, source = batch.BatchID, batch.Sequence, batch.Source
		record.Body, _ = json.Marshal(batch)
	} else {
		var batch models.AgentLogBatch
		if models.DecodeAgentEvidence(raw, &batch) != nil || !batch.Valid(now) {
			return false, models.ErrAgentEvidenceInvalid
		}
		record.BatchID, record.Sequence, source = batch.BatchID, batch.Sequence, batch.Source
		record.Body, _ = json.Marshal(batch)
	}
	if source.RegistrationID != reg.ID.Hex() || source.SessionID != sess.ID.Hex() || source.WorkspaceID != reg.WorkspaceID.Hex() || source.EnvironmentID != reg.EnvironmentID.Hex() || source.Namespace != reg.Namespace {
		return false, ErrAgentEventScope
	}
	if len(record.Body) > models.AgentEvidenceMaxBytes {
		return false, models.ErrAgentEvidenceInvalid
	}
	current, _, err := s.resource(op, reg, sess, source.ResourceID)
	if err != nil {
		return false, err
	}
	if source != current {
		return false, ErrAgentEventScope
	}
	claim := uuid.NewString()
	if err = s.Agents.AcquireEvidenceSource(op, reg, sess, claim, kind+".read", source.Resource); err != nil {
		return false, err
	}
	defer func() {
		if op.Err() == nil && evidenceDefinitive(err) {
			clean, done := context.WithTimeout(context.Background(), 3*time.Second)
			defer done()
			_ = s.Agents.ReleaseAlertSource(clean, reg.ID, claim)
		}
	}()
	operation := primitive.NewObjectID()
	requestID := uuid.NewString()
	action := "agent_event.recorded"
	if kind == "logs" {
		action = "agent_log.recorded"
	}
	audit := models.AuditEvent{WorkspaceID: reg.WorkspaceID, ActorID: reg.ID, OperationID: operation, ResourceID: reg.ID, RequestID: requestID, Action: action, Outcome: "attempted"}
	if err = s.Audit.Record(op, audit); err != nil {
		return false, err
	}
	defer func() {
		audit.Outcome = "succeeded"
		if err != nil {
			audit.Outcome = "failed"
		}
		if auditErr := s.Audit.Record(op, audit); auditErr != nil && err == nil {
			err = models.ErrAgentEvidenceUnavailable
		}
	}()
	current, _, err = s.resource(op, reg, sess, source.ResourceID)
	if err != nil {
		return false, err
	}
	if current != source {
		return false, ErrAgentEventScope
	}
	record.Source, record.Digest = source, repositories.AgentEvidenceDigest(record.Body)
	previous, found, err := s.Store.Load(op, reg.WorkspaceID, reg.ID, sess.ID, now)
	if err != nil {
		return false, err
	}
	if found {
		if err = s.validateDocument(previous, reg, sess, now); err != nil {
			return false, err
		}
		for _, old := range previous.Batches {
			if old.BatchID == record.BatchID {
				if old.Kind == record.Kind && old.Sequence == record.Sequence && old.Digest == record.Digest {
					return true, nil
				}
				return false, models.ErrAgentEvidenceReplay
			}
		}
		if kind == "events" {
			var incoming models.AgentEventBatch
			_ = models.DecodeAgentEvidence(record.Body, &incoming)
			ids := map[string]bool{}
			for _, item := range incoming.Events {
				ids[item.EventID] = true
			}
			for _, old := range previous.Batches {
				if old.Kind != "events" || !old.ReceivedAt.After(now.Add(-models.AgentEvidenceRetention)) {
					continue
				}
				var batch models.AgentEventBatch
				_ = models.DecodeAgentEvidence(old.Body, &batch)
				for _, item := range batch.Events {
					if ids[item.EventID] {
						return false, models.ErrAgentEvidenceReplay
					}
				}
			}
		}
		var incomingFirst uint64
		if kind == "events" {
			var batch models.AgentEventBatch
			_ = models.DecodeAgentEvidence(record.Body, &batch)
			incomingFirst = batch.Events[0].Sequence
		} else {
			var batch models.AgentLogBatch
			_ = models.DecodeAgentEvidence(record.Body, &batch)
			if len(batch.Entries) > 0 {
				incomingFirst = batch.Entries[0].Sequence
			}
		}
		if incomingFirst > 0 {
			for _, old := range previous.Batches {
				if old.Kind != kind || !old.ReceivedAt.After(now.Add(-models.AgentEvidenceRetention)) {
					continue
				}
				var last uint64
				if kind == "events" {
					var batch models.AgentEventBatch
					_ = models.DecodeAgentEvidence(old.Body, &batch)
					last = batch.Events[len(batch.Events)-1].Sequence
				} else {
					var batch models.AgentLogBatch
					_ = models.DecodeAgentEvidence(old.Body, &batch)
					if len(batch.Entries) > 0 {
						last = batch.Entries[len(batch.Entries)-1].Sequence
					}
				}
				if incomingFirst <= last {
					return false, models.ErrAgentEvidenceReplay
				}
			}
		}
	}
	next := previous
	if !found {
		next = repositories.AgentEvidenceDocument{ID: repositories.AgentEvidenceDocumentID(reg.ID, sess.ID), WorkspaceID: reg.WorkspaceID, RegistrationID: reg.ID, SessionID: sess.ID, Batches: []repositories.AgentEvidenceBatchRecord{}}
	}
	last := next.LastEvents
	if kind == "logs" {
		last = next.LastLogs
	}
	if record.Sequence <= last {
		return false, models.ErrAgentEvidenceReplay
	}
	kept := make([]repositories.AgentEvidenceBatchRecord, 0, len(next.Batches))
	for _, old := range next.Batches {
		if old.ReceivedAt.After(now.Add(-models.AgentEvidenceRetention)) {
			kept = append(kept, old)
		}
	}
	if len(kept) >= models.AgentEvidenceMaxBatches {
		return false, models.ErrAgentEvidenceLimit
	}
	next.Batches = append(kept, record)
	next.Revision++
	next.ExpiresAt = now.Add(models.AgentEvidenceRetention)
	if kind == "events" {
		next.LastEvents = record.Sequence
	} else {
		next.LastLogs = record.Sequence
	}
	if err = s.Agents.CheckEvidenceSource(op, reg.ID, sess.ID, claim); err != nil {
		return false, err
	}
	currentReg, currentSession, proofErr := s.liveSource(op, reg.WorkspaceID, reg.ID, reg.EnvironmentID, reg.Namespace, kind)
	if proofErr != nil {
		return false, proofErr
	}
	verified, _, proofErr := s.resource(op, currentReg, currentSession, source.ResourceID)
	if proofErr != nil {
		return false, proofErr
	}
	if verified != source {
		return false, ErrAgentEventScope
	}
	var old *repositories.AgentEvidenceDocument
	if found {
		old = &previous
	}
	err = s.Store.Save(op, old, next)
	return false, err
}
func (s *AgentEventService) IngestEvents(ctx context.Context, session, identity primitive.ObjectID, credential string, raw []byte) (bool, error) {
	return s.ingest(ctx, session, identity, credential, "events", raw)
}
func (s *AgentEventService) IngestLogs(ctx context.Context, session, identity primitive.ObjectID, credential string, raw []byte) (bool, error) {
	return s.ingest(ctx, session, identity, credential, "logs", raw)
}

func (s *AgentEventService) validateDocument(row repositories.AgentEvidenceDocument, reg models.AgentRegistration, sess models.AgentSession, now time.Time) error {
	if row.ID != repositories.AgentEvidenceDocumentID(reg.ID, sess.ID) || row.WorkspaceID != reg.WorkspaceID || row.RegistrationID != reg.ID || row.SessionID != sess.ID || row.Revision < 1 || row.LastEvents > models.AgentEvidenceMaxSequence || row.LastLogs > models.AgentEvidenceMaxSequence || !row.ExpiresAt.After(now) || len(row.Batches) > models.AgentEvidenceMaxBatches || row.Batches == nil {
		return models.ErrAgentEvidenceUnavailable
	}
	seen := map[string]bool{}
	eventIDs := map[string]bool{}
	entrySequences := map[string]uint64{}
	last := map[string]uint64{}
	for _, batch := range row.Batches {
		if !models.CanonicalEvidenceUUID(batch.BatchID) || seen[batch.BatchID] || batch.Sequence == 0 || batch.Sequence <= last[batch.Kind] || batch.Sequence > models.AgentEvidenceMaxSequence || batch.ReceivedAt.IsZero() || batch.ReceivedAt.After(now.Add(5*time.Second)) || repositories.AgentEvidenceDigest(batch.Body) != batch.Digest || batch.Source.RegistrationID != reg.ID.Hex() || batch.Source.SessionID != sess.ID.Hex() || batch.Source.WorkspaceID != reg.WorkspaceID.Hex() || batch.Source.EnvironmentID != reg.EnvironmentID.Hex() || batch.Source.Namespace != reg.Namespace || !batch.Source.Valid() {
			return models.ErrAgentEvidenceUnavailable
		}
		seen[batch.BatchID] = true
		last[batch.Kind] = batch.Sequence
		switch batch.Kind {
		case "events":
			var body models.AgentEventBatch
			if models.DecodeAgentEvidence(batch.Body, &body) != nil || !body.Valid(batch.ReceivedAt) || body.BatchID != batch.BatchID || body.Sequence != batch.Sequence || body.Source != batch.Source {
				return models.ErrAgentEvidenceUnavailable
			}
			for _, item := range body.Events {
				if eventIDs[item.EventID] {
					return models.ErrAgentEvidenceUnavailable
				}
				eventIDs[item.EventID] = true
				if item.Sequence <= entrySequences[batch.Kind] {
					return models.ErrAgentEvidenceUnavailable
				}
				entrySequences[batch.Kind] = item.Sequence
			}
		case "logs":
			var body models.AgentLogBatch
			if models.DecodeAgentEvidence(batch.Body, &body) != nil || !body.Valid(batch.ReceivedAt) || body.BatchID != batch.BatchID || body.Sequence != batch.Sequence || body.Source != batch.Source {
				return models.ErrAgentEvidenceUnavailable
			}
			for _, item := range body.Entries {
				if item.Sequence <= entrySequences[batch.Kind] {
					return models.ErrAgentEvidenceUnavailable
				}
				entrySequences[batch.Kind] = item.Sequence
			}
		default:
			return models.ErrAgentEvidenceUnavailable
		}
	}
	if last["events"] > row.LastEvents || last["logs"] > row.LastLogs {
		return models.ErrAgentEvidenceUnavailable
	}
	return nil
}

type evidenceCursor struct {
	Purpose                            string `json:"purpose"`
	Expires                            int64  `json:"expires"`
	Actor, Workspace, Membership, Role string
	Revision                           int64
	Token                              string
	TokenRevision                      int
	Source                             models.AgentEvidenceSource
	Start, End                         time.Time
	Limit                              int
	BatchSequence, EntrySequence       uint64
}

func (s *AgentEventService) cursor(c evidenceCursor) string {
	raw, _ := json.Marshal(c)
	mac := hmac.New(sha256.New, s.Key)
	_, _ = mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(append(raw, mac.Sum(nil)...))
}
func (s *AgentEventService) parseCursor(value string) (evidenceCursor, error) {
	var c evidenceCursor
	if len(value) > 4096 {
		return c, ErrAgentEventCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) <= sha256.Size {
		return c, ErrAgentEventCursor
	}
	body, sig := raw[:len(raw)-sha256.Size], raw[len(raw)-sha256.Size:]
	mac := hmac.New(sha256.New, s.Key)
	_, _ = mac.Write(body)
	if !hmac.Equal(sig, mac.Sum(nil)) || json.Unmarshal(body, &c) != nil || c.Expires <= s.now().Unix() {
		return c, ErrAgentEventCursor
	}
	return c, nil
}
func (s *AgentEventService) selection(c *evidenceClaim, q AgentEvidenceQuery, kind string) (AgentEvidenceQuery, evidenceCursor, error) {
	if q.Limit == 0 {
		q.Limit = 20
	}
	if q.Limit < 1 || q.Limit > 50 {
		return q, evidenceCursor{}, models.ErrAgentEvidenceInvalid
	}
	base := evidenceCursor{Purpose: "agent-evidence-v1:" + kind, Actor: c.m.UserID.Hex(), Workspace: c.m.WorkspaceID.Hex(), Membership: c.m.ID.Hex(), Role: string(c.m.Role), Revision: c.m.AccessScopeRevision, Source: c.source, Limit: q.Limit}
	if c.token != nil {
		base.Token = c.token.ID.Hex()
		base.TokenRevision = c.token.RotationCount
	}
	now := s.now()
	if q.Cursor != "" {
		old, err := s.parseCursor(q.Cursor)
		if err != nil {
			return q, base, err
		}
		if q.Start.IsZero() && q.End.IsZero() {
			q.Start, q.End = old.Start, old.End
		}
		test := base
		test.Start, test.End = q.Start, q.End
		copy := old
		copy.Expires = 0
		copy.BatchSequence = 0
		copy.EntrySequence = 0
		if copy != test {
			return q, base, ErrAgentEventCursor
		}
		base.BatchSequence, base.EntrySequence = old.BatchSequence, old.EntrySequence
	}
	if q.Start.IsZero() != q.End.IsZero() {
		return q, base, models.ErrAgentEvidenceInvalid
	}
	if q.Start.IsZero() {
		q.End = now
		q.Start = now.Add(-5 * time.Minute)
	}
	q.Start, q.End = q.Start.UTC(), q.End.UTC()
	if q.Start.Before(now.Add(-models.AgentEvidenceRetention)) || q.End.After(now.Add(5*time.Second)) || q.End.Before(q.Start) || q.End.Sub(q.Start) > 5*time.Minute {
		return q, base, models.ErrAgentEvidenceInvalid
	}
	base.Start, base.End = q.Start, q.End
	return q, base, nil
}

type evidenceItem struct {
	batch, entry uint64
	event        *models.AgentEventEnvelope
	log          *models.AgentLogEntry
}

type AgentEvidenceReadLease struct {
	finish   func(error)
	validate func() error
}

func (l *AgentEvidenceReadLease) Finish(err error) {
	if l != nil && l.finish != nil {
		l.finish(err)
		l.finish = nil
	}
}
func (l *AgentEvidenceReadLease) Validate() error {
	if l == nil || l.validate == nil {
		return models.ErrAgentEvidenceUnavailable
	}
	return l.validate()
}
func (s *AgentEventService) read(ctx context.Context, a AgentEvidenceAccess, token *models.APIToken, reg primitive.ObjectID, q AgentEvidenceQuery, kind string, hold *AgentEvidenceReadLease) (out any, err error) {
	c, err := s.beginRead(ctx, a, token, reg, q, kind)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err == nil && hold != nil {
			*hold = AgentEvidenceReadLease{finish: func(outcome error) { s.finish(c, outcome) }, validate: func() error { return s.validateFinal(c, kind) }}
			return
		}
		s.finish(c, err)
	}()
	q, cursor, err := s.selection(c, q, kind)
	if err != nil {
		return nil, err
	}
	row, found, err := s.Store.Load(c.ctx, c.reg.WorkspaceID, c.reg.ID, c.sess.ID, s.now())
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, models.ErrAgentEvidenceUnavailable
	}
	if err = s.validateDocument(row, c.reg, c.sess, s.now()); err != nil {
		return nil, err
	}
	entries := []evidenceItem{}
	currentHistory := false
	for _, batch := range row.Batches {
		if batch.Kind != kind || batch.Source != c.source || !batch.ReceivedAt.After(s.now().Add(-models.AgentEvidenceRetention)) {
			continue
		}
		currentHistory = true
		if kind == "events" {
			var data models.AgentEventBatch
			_ = models.DecodeAgentEvidence(batch.Body, &data)
			for i := range data.Events {
				item := data.Events[i]
				if item.OccurredAt.Before(q.Start) || item.OccurredAt.After(q.End) {
					continue
				}
				entries = append(entries, evidenceItem{batch: batch.Sequence, entry: item.Sequence, event: &item})
			}
		} else {
			var data models.AgentLogBatch
			_ = models.DecodeAgentEvidence(batch.Body, &data)
			for i := range data.Entries {
				item := data.Entries[i]
				if item.Timestamp.Before(q.Start) || item.Timestamp.After(q.End) {
					continue
				}
				entries = append(entries, evidenceItem{batch: batch.Sequence, entry: item.Sequence, log: &item})
			}
		}
	}
	if !currentHistory {
		return nil, models.ErrAgentEvidenceUnavailable
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].batch != entries[j].batch {
			return entries[i].batch > entries[j].batch
		}
		return entries[i].entry > entries[j].entry
	})
	selected := []evidenceItem{}
	for _, item := range entries {
		if cursor.BatchSequence > 0 && (item.batch > cursor.BatchSequence || item.batch == cursor.BatchSequence && item.entry >= cursor.EntrySequence) {
			continue
		}
		selected = append(selected, item)
	}
	count := len(selected)
	if count > q.Limit {
		count = q.Limit
	}
	events := []models.AgentEventEnvelope{}
	logs := []models.AgentLogEntry{}
	info := models.PageInfo{}
	size := 0
	for i := 0; i < count; i++ {
		item := selected[i]
		var value any = item.log
		if kind == "events" {
			value = item.event
		}
		raw, _ := json.Marshal(value)
		if size+len(raw) > models.AgentEvidenceMaxBytes-8192 {
			count = i
			break
		}
		size += len(raw)
		if kind == "events" {
			events = append(events, *item.event)
		} else {
			logs = append(logs, *item.log)
		}
	}
	if len(selected) > count && count > 0 {
		last := selected[count-1]
		cursor.Expires = s.now().Add(5 * time.Minute).Unix()
		cursor.BatchSequence, cursor.EntrySequence = last.batch, last.entry
		next := s.cursor(cursor)
		info.NextCursor = &next
		info.HasMore = true
	}
	if kind == "events" {
		out = models.AgentEventsPage{SchemaVersion: "kubeorch.agent.events-page.v1", Source: c.source, ReceivedAt: c.received, Items: events, PageInfo: info}
	} else {
		out = models.AgentLogsPage{SchemaVersion: "kubeorch.agent.logs-page.v1", DataPolicy: "kubeorch.workload-log.v1", Source: c.source, ReceivedAt: c.received, Items: logs, PageInfo: info}
	}
	raw, encodeErr := json.Marshal(out)
	if encodeErr != nil || len(raw) > models.AgentEvidenceMaxBytes {
		return nil, models.ErrAgentEvidenceUnavailable
	}
	if err = s.validateFinal(c, kind); err != nil {
		return nil, err
	}
	return out, nil
}
func (s *AgentEventService) Events(ctx context.Context, a AgentEvidenceAccess, token *models.APIToken, reg primitive.ObjectID, q AgentEvidenceQuery) (any, error) {
	return s.read(ctx, a, token, reg, q, "events", nil)
}
func (s *AgentEventService) Logs(ctx context.Context, a AgentEvidenceAccess, token *models.APIToken, reg primitive.ObjectID, q AgentEvidenceQuery) (any, error) {
	return s.read(ctx, a, token, reg, q, "logs", nil)
}

// ReadHeld lets the HTTP audit boundary hold current authority until its
// completion audit and buffered response have been written. Call release once.
func (s *AgentEventService) ReadHeld(ctx context.Context, a AgentEvidenceAccess, token *models.APIToken, reg primitive.ObjectID, q AgentEvidenceQuery, logs bool) (any, *AgentEvidenceReadLease, error) {
	lease := &AgentEvidenceReadLease{}
	kind := "events"
	if logs {
		kind = "logs"
	}
	page, err := s.read(ctx, a, token, reg, q, kind, lease)
	return page, lease, err
}
