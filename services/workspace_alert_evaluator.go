package services

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

const workspaceAlertWorkerTimeout = 10 * time.Second

// This registry owns shutdown handles only. Observations, scheduling, rule
// claims, source authorization and delivery receipts always live in MongoDB.
var workspaceAlertWorkers sync.Map

type workspaceAlertWorker struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *WorkspaceAlertService) StartWorker() {
	if s.available() != nil || s.Observations == nil || s.Audit == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &workspaceAlertWorker{cancel: cancel, done: make(chan struct{})}
	if _, loaded := workspaceAlertWorkers.LoadOrStore(s, w); loaded {
		cancel()
		return
	}
	go func() {
		defer close(w.done)
		defer workspaceAlertWorkers.CompareAndDelete(s, w)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				// One bounded operation at a time per Core process. Mongo claims
				// provide concurrency and restart safety across all instances.
				_ = s.EvaluateNext(ctx)
				if ctx.Err() == nil {
					_ = s.DeliverNext(ctx)
				}
			}
		}
	}()
}

func (s *WorkspaceAlertService) StopWorker() {
	if value, ok := workspaceAlertWorkers.Load(s); ok {
		value.(*workspaceAlertWorker).cancel()
	}
}

func ShutdownWorkspaceAlertWorkers(ctx context.Context) error {
	var workers []*workspaceAlertWorker
	workspaceAlertWorkers.Range(func(_, value any) bool {
		w := value.(*workspaceAlertWorker)
		workers = append(workers, w)
		w.cancel()
		return true
	})
	for _, w := range workers {
		select {
		case <-w.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

type workspaceAlertEvaluationFence struct {
	service *WorkspaceAlertService
	rule    *models.WorkspaceAlertRule
	state   models.AgentObservedState
	token   string
	release func(error)
}

func (s *WorkspaceAlertService) alertFence(parent context.Context, rule *models.WorkspaceAlertRule) (context.Context, *workspaceAlertEvaluationFence, string, error) {
	ctx, release, err := s.beginActor(parent, rule.WorkspaceID, rule.UserID)
	if err != nil {
		reason := "access_changed"
		if errors.Is(err, models.ErrWorkspaceAlertConflict) {
			reason = "policy_busy"
		}
		return parent, nil, reason, err
	}
	fence := &workspaceAlertEvaluationFence{service: s, rule: rule, token: uuid.NewString(), release: release}
	if err = s.source(ctx, *rule); err != nil {
		release(err)
		return parent, nil, "source_unavailable", err
	}
	state, err := s.Observations.Get(ctx, rule.WorkspaceID, rule.EnvironmentID, rule.RegistrationID)
	if err != nil || !workspaceAlertCurrentState(rule, state) {
		if err == nil || errors.Is(err, mongo.ErrNoDocuments) {
			err = models.ErrWorkspaceAlertUnavailable
		}
		release(err)
		return parent, nil, "observations_unavailable", err
	}
	fence.state = state
	if err = s.Agents.AcquireAlertSource(ctx, rule, state.SessionID, fence.token, state.ReceivedAt); err != nil {
		release(err)
		return parent, nil, "source_unavailable", err
	}
	if err = fence.check(ctx); err != nil {
		fence.close(ctx, err)
		return parent, nil, "source_unavailable", err
	}
	return ctx, fence, "", nil
}

func workspaceAlertCurrentState(rule *models.WorkspaceAlertRule, state models.AgentObservedState) bool {
	return rule != nil && state.WorkspaceID == rule.WorkspaceID && state.EnvironmentID == rule.EnvironmentID && state.RegistrationID == rule.RegistrationID && !state.SessionID.IsZero() && !state.ReceivedAt.IsZero() && state.Connected && !state.Stale && len(state.Objects) <= models.MaxObservedObjects
}

func (f *workspaceAlertEvaluationFence) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s, rule := f.service, f.rule
	if err := s.Jobs.CheckEvaluation(ctx, rule); err != nil {
		return err
	}
	m, err := s.membership(ctx, rule.WorkspaceID, rule.UserID)
	if err != nil {
		return err
	}
	if !m.Role.CanManageMembers() || m.AccessScope != nil {
		return ErrWorkspaceAlertAuthorization
	}
	if err := s.environment(ctx, rule.WorkspaceID, rule.EnvironmentID); err != nil {
		return err
	}
	return s.Agents.CheckAlertSource(ctx, rule, f.state.SessionID, f.token, f.state.ReceivedAt)
}

func (f *workspaceAlertEvaluationFence) close(ctx context.Context, outcome error) {
	// Timed-out/ambiguous writes keep their policy and source fences through
	// expiry. A late database operation cannot overlap a membership/source edit.
	if ctx.Err() == nil && alertDefinitive(outcome) {
		cleanup, done := context.WithTimeout(context.Background(), 3*time.Second)
		_ = f.service.Agents.ReleaseAlertSource(cleanup, f.rule.RegistrationID, f.token)
		done()
	}
	f.release(outcome)
}

func (s *WorkspaceAlertService) alertAudit(ctx context.Context, rule *models.WorkspaceAlertRule, event primitive.ObjectID, action, outcome string) error {
	if s.Audit == nil {
		return models.ErrWorkspaceAlertUnavailable
	}
	return s.Audit.Record(ctx, models.AuditEvent{WorkspaceID: rule.WorkspaceID, ActorID: rule.UserID, OperationID: event, ResourceID: event, Action: action, Outcome: outcome, RequestID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("workspace-alert/"+event.Hex())).String()})
}

// EvaluateNext evaluates one Mongo-clock due rule. It never resolves or
// rearms a terminal UID, including after a healthy, empty or stale snapshot.
func (s *WorkspaceAlertService) EvaluateNext(parent context.Context) (outcome error) {
	ctx, cancel := context.WithTimeout(parent, workspaceAlertWorkerTimeout)
	defer cancel()
	if err := s.available(); err != nil {
		return err
	}
	if s.Observations == nil || s.Audit == nil {
		return models.ErrWorkspaceAlertUnavailable
	}
	rule, err := s.Jobs.ClaimEvaluation(ctx, uuid.NewString())
	if errors.Is(err, models.ErrWorkspaceAlertNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { s.releaseAlertRule(ctx, rule, outcome) }()
	finish := func(status, reason string) error { return s.Jobs.FinishEvaluation(ctx, rule, status, reason) }
	if !s.validRule(*rule) {
		return finish("unavailable", "invalid_rule")
	}
	operation, fence, reason, err := s.alertFence(ctx, rule)
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		return finish("unavailable", reason)
	}
	defer func() { fence.close(operation, outcome) }()
	matched, incomplete, created := false, false, 0
	for _, object := range fence.state.Objects {
		if object.Namespace != rule.Namespace || !observationManagedScopeAllowed(object, rule.WorkspaceID, rule.EnvironmentID) {
			continue
		}
		event, positive, factErr := workspaceAlertFailureFact(*rule, object, fence.state.ReceivedAt)
		if factErr != nil {
			incomplete = true
			continue
		}
		if !positive {
			continue
		}
		matched = true
		if old, err := s.Jobs.GetEvent(operation, rule.WorkspaceID, event.ID); err == nil {
			if !validWorkspaceAlertEvent(old) || !workspaceAlertOccurrenceMatchesRule(old, *rule) || old.ID != event.ID || old.ObjectUID != event.ObjectUID {
				return finish("unavailable", "persistence_unavailable")
			}
			continue
		} else if !errors.Is(err, models.ErrWorkspaceAlertNotFound) {
			return err
		}
		if err := fence.check(operation); err != nil {
			return finish("unavailable", "source_unavailable")
		}
		// The issue time comes from the Mongo-generated evaluation lease.
		event.FiredAt = rule.EvaluationUntil.Add(-30 * time.Second)
		if err := s.alertAudit(operation, rule, event.ID, "alert_event.fired", "attempted"); err != nil {
			return finish("unavailable", "audit_unavailable")
		}
		_, inserted, err := s.Jobs.UpsertEvent(operation, rule, &event)
		if errors.Is(err, models.ErrWorkspaceAlertLimit) {
			return finish("unavailable", "history_limit")
		}
		if err != nil {
			return err
		}
		if inserted {
			created++
			if err := s.alertAudit(operation, rule, event.ID, "alert_event.fired", "succeeded"); err != nil {
				return finish("unavailable", "audit_unavailable")
			}
		}
		if created >= 16 {
			break
		}
	}
	if err := fence.check(operation); err != nil {
		return finish("unavailable", "source_unavailable")
	}
	if incomplete {
		return finish("unavailable", "invalid_observation")
	}
	if matched {
		return finish("firing", "")
	}
	return finish("not_firing", "")
}

func (s *WorkspaceAlertService) releaseAlertRule(ctx context.Context, rule *models.WorkspaceAlertRule, outcome error) {
	if ctx.Err() != nil || !alertDefinitive(outcome) {
		return
	}
	cleanup, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	_ = s.Jobs.ReleaseEvaluation(cleanup, rule)
}

// DeliverNext consumes one pending receipt permanently before any HTTP send.
// Unknown outcomes never re-enter this queue, even after a Core restart.
func (s *WorkspaceAlertService) DeliverNext(parent context.Context) (outcome error) {
	ctx, cancel := context.WithTimeout(parent, workspaceAlertWorkerTimeout)
	defer cancel()
	if err := s.available(); err != nil {
		return err
	}
	if s.Observations == nil || s.Audit == nil {
		return models.ErrWorkspaceAlertUnavailable
	}
	event, index, err := s.Jobs.NextDelivery(ctx)
	if errors.Is(err, models.ErrWorkspaceAlertNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	suppress := func(reason string) error { return s.Jobs.SuppressDelivery(ctx, event, index, reason) }
	if !validWorkspaceAlertEvent(event) || index < 0 || index >= len(event.Deliveries) {
		return suppress("invalid_event")
	}
	rule, err := s.Jobs.ClaimRule(ctx, event.WorkspaceID, event.RuleID, event.RuleRevision, uuid.NewString())
	if errors.Is(err, models.ErrWorkspaceAlertNotFound) {
		// A held lease is temporary. Only a missing/disabled/changed current
		// rule can suppress a still-unattempted receipt.
		current, lookupErr := s.Jobs.GetRule(ctx, event.WorkspaceID, event.RuleID)
		if errors.Is(lookupErr, models.ErrWorkspaceAlertNotFound) || lookupErr == nil && (!current.Enabled || current.ArchivedAt != nil) {
			return suppress("rule_unavailable")
		}
		if lookupErr == nil && current.Revision != event.RuleRevision {
			return suppress("rule_changed")
		}
		return lookupErr
	}
	if err != nil {
		return err
	}
	defer func() { s.releaseAlertRule(ctx, rule, outcome) }()
	if !s.validRule(*rule) || !workspaceAlertEventMatchesRule(event, *rule, index) {
		return suppress("rule_changed")
	}
	operation, fence, reason, err := s.alertFence(ctx, rule)
	if err != nil {
		if reason == "policy_busy" || ctx.Err() != nil {
			return err
		}
		return suppress(reason)
	}
	defer func() { fence.close(operation, outcome) }()
	// Reload immutable evidence/status after obtaining the membership fence.
	// A manual acknowledgement/resolution cannot turn into a firing send.
	latest, err := s.Jobs.GetEvent(operation, event.WorkspaceID, event.ID)
	if err != nil {
		return err
	}
	if !validWorkspaceAlertEvent(latest) || !workspaceAlertEventMatchesRule(latest, *rule, index) {
		return suppress("invalid_event")
	}
	if latest.Status != models.AlertEventFiring {
		return suppress("event_status_changed")
	}
	if !workspaceAlertCurrentlyMatches(*rule, latest, fence.state) {
		return suppress("condition_not_observed")
	}
	payload, err := workspaceAlertNotification(latest)
	if err != nil {
		return suppress("invalid_event")
	}
	if s.Channels == nil {
		return suppress("channel_unavailable")
	}
	if err := fence.check(operation); err != nil {
		return suppress("source_unavailable")
	}
	if err := s.alertAudit(operation, rule, event.ID, "alert_event.delivery_attempted", "attempted"); err != nil {
		// Nothing has been consumed or sent; a later pass may establish audit.
		return err
	}
	claimed, err := s.Jobs.ClaimDelivery(operation, rule, event.ID, index)
	if err != nil {
		return err
	}
	if !workspaceAlertClaimProvesAttempt(claimed, event, *rule, index) {
		// Never start HTTP unless the returned durable receipt proves that
		// this exact attempt was consumed before the channel claim.
		return models.ErrWorkspaceAlertUnavailable
	}
	delivery := claimed.Deliveries[index]
	status, code := "succeeded", ""
	if err := fence.check(operation); err != nil {
		status, code = "unavailable", "source_unavailable"
	} else if err := s.Channels.deliverAutomatic(operation, NotificationChannelScope{WorkspaceID: rule.WorkspaceID, UserID: rule.UserID}, delivery.ChannelID, delivery.ChannelRevision, payload); err != nil {
		status, code = workspaceAlertDeliveryError(err)
		if errors.Is(err, ErrChannelConflict) && operation.Err() == nil {
			current, lookupErr := s.Channels.getForAlert(operation, NotificationChannelScope{WorkspaceID: rule.WorkspaceID, UserID: rule.UserID}, delivery.ChannelID)
			if lookupErr == nil && current.Revision == delivery.ChannelRevision {
				code = "channel_unavailable"
			}
		}
	}
	// If this operation timed out, its already-unknown persisted attempt stays
	// unknown. A cleanup write must not manufacture a known delivery outcome.
	if operation.Err() != nil {
		return operation.Err()
	}
	if err := s.Jobs.FinishDelivery(operation, event.ID, index, rule.EvaluationToken, status, code); err != nil {
		return err
	}
	auditOutcome := "succeeded"
	if status != "succeeded" {
		auditOutcome = "failed"
	}
	return s.alertAudit(operation, rule, event.ID, "alert_event.delivery_completed", auditOutcome)
}

func workspaceAlertEventMatchesRule(event models.WorkspaceAlertEvent, rule models.WorkspaceAlertRule, index int) bool {
	if !workspaceAlertOccurrenceMatchesRule(event, rule) || event.RuleRevision != rule.Revision || index < 0 || index >= len(event.Deliveries) {
		return false
	}
	delivery := event.Deliveries[index]
	for _, ref := range rule.Channels {
		if ref.ID == delivery.ChannelID && ref.Revision == delivery.ChannelRevision {
			return true
		}
	}
	return false
}

func workspaceAlertOccurrenceMatchesRule(event models.WorkspaceAlertEvent, rule models.WorkspaceAlertRule) bool {
	return event.RuleID == rule.ID && event.WorkspaceID == rule.WorkspaceID && event.EnvironmentID == rule.EnvironmentID && event.RegistrationID == rule.RegistrationID && event.UserID == rule.UserID && event.Namespace == rule.Namespace && event.Condition == rule.Condition
}

func workspaceAlertClaimProvesAttempt(claimed, expected models.WorkspaceAlertEvent, rule models.WorkspaceAlertRule, index int) bool {
	if !validWorkspaceAlertEvent(claimed) || claimed.ID != expected.ID || !workspaceAlertEventMatchesRule(claimed, rule, index) {
		return false
	}
	delivery := claimed.Deliveries[index]
	return delivery.Status == "unknown" && delivery.AttemptToken == rule.EvaluationToken && delivery.AttemptedAt != nil && !delivery.AttemptedAt.IsZero()
}

func workspaceAlertCurrentlyMatches(rule models.WorkspaceAlertRule, event models.WorkspaceAlertEvent, state models.AgentObservedState) bool {
	for _, object := range state.Objects {
		if object.UID != event.ObjectUID || object.Namespace != rule.Namespace || !observationManagedScopeAllowed(object, rule.WorkspaceID, rule.EnvironmentID) {
			continue
		}
		_, match, err := workspaceAlertFailureFact(rule, object, state.ReceivedAt)
		if err == nil && match {
			return true
		}
	}
	return false
}

func workspaceAlertDeliveryError(err error) (string, string) {
	switch {
	case errors.Is(err, ErrChannelConflict):
		return "unavailable", "channel_revision_changed"
	case errors.Is(err, ErrChannelEncryption), errors.Is(err, ErrChannelLegacy), errors.Is(err, ErrChannelInvalid):
		return "unavailable", "credentials_unavailable"
	case errors.Is(err, ErrChannelNotFound):
		return "unavailable", "channel_unavailable"
	default:
		// A provider may have accepted a request before its response failed.
		// The generic existing transport deliberately has no retry signal.
		return "unknown", "transport_outcome_unknown"
	}
}
