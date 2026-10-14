package services

import (
	"context"
	"errors"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/apimachinery/pkg/util/validation"
)

func inboxSelectionValid(selection WorkspaceInboxSelection) bool {
	return selection.Limit >= 1 && selection.Limit <= 100 && len(selection.Cursor) <= 1024 && (selection.Namespace == "" || len(validation.IsDNS1123Label(selection.Namespace)) == 0)
}

func inboxFollowsMatchRule(follow models.WorkspaceInboxFollow, rule models.WorkspaceAlertRule) bool {
	return follow.RuleID == rule.ID && follow.EnvironmentID == rule.EnvironmentID && follow.RegistrationID == rule.RegistrationID && follow.Namespace == rule.Namespace && follow.Condition == rule.Condition
}

func inboxItem(event models.WorkspaceAlertEvent, rule models.WorkspaceAlertRule, read bool) (models.WorkspaceInboxItem, error) {
	if !workspaceAlertOccurrenceMatchesRule(event, rule) || event.RuleRevision < 1 || event.RuleRevision > rule.Revision || event.RuleRevision > 1<<53-1 || event.ObservedAt.IsZero() || event.ReceivedAt.IsZero() || event.FiredAt.IsZero() || event.ObservedAt.After(event.ReceivedAt) {
		return models.WorkspaceInboxItem{}, models.ErrWorkspaceInboxUnavailable
	}
	validation := event
	validation.RuleName, validation.Status, validation.Revision = rule.Name, models.AlertEventFiring, 1
	validation.Deliveries, validation.Receipts = []models.WorkspaceAlertDelivery{}, []models.WorkspaceAlertReceipt{}
	if !validWorkspaceAlertEvent(validation) {
		return models.WorkspaceInboxItem{}, models.ErrWorkspaceInboxUnavailable
	}
	if _, err := workspaceAlertNotification(event); err != nil {
		return models.WorkspaceInboxItem{}, models.ErrWorkspaceInboxUnavailable
	}
	return models.WorkspaceInboxItem{ID: event.ID, WorkspaceID: event.WorkspaceID, EnvironmentID: event.EnvironmentID, RegistrationID: event.RegistrationID, RuleID: event.RuleID, Namespace: event.Namespace, Condition: event.Condition, Severity: event.Severity, ObjectUID: event.ObjectUID, ObjectName: event.ObjectName, GroupVersion: event.GroupVersion, Resource: event.Resource, Phase: event.Phase, FailedCount: event.FailedCount, ObservedAt: event.ObservedAt, ReceivedAt: event.ReceivedAt, CreatedAt: event.FiredAt, Read: read}, nil
}

// eligibleItems keeps historical canonical facts after source revocation or rule
// archive. Current membership and namespace access are required on every read;
// historical transport availability is not a proxy for that authority.
func (s *WorkspaceInboxService) eligibleItems(ctx context.Context, access AlertAccess, state models.WorkspaceInboxState, cutoff time.Time, selection WorkspaceInboxSelection) ([]models.WorkspaceInboxItem, error) {
	membership, err := s.authorize(ctx, access)
	if err != nil {
		return nil, err
	}
	if !validWorkspaceInboxState(state) || state.WorkspaceID != access.WorkspaceID() || state.UserID != access.UserID() {
		return nil, models.ErrWorkspaceInboxUnavailable
	}
	if !selection.EnvironmentID.IsZero() {
		if !membership.AccessScope.AllowsEnvironment(selection.EnvironmentID) {
			return nil, models.ErrWorkspaceInboxNotFound
		}
		if err = s.Alerts.environment(ctx, state.WorkspaceID, selection.EnvironmentID); err != nil {
			return nil, err
		}
		if selection.Namespace != "" && !access.AllowsNamespace(selection.EnvironmentID, selection.Namespace) {
			return nil, models.ErrWorkspaceInboxNotFound
		}
	}
	follows := []models.WorkspaceInboxFollow{}
	for _, follow := range state.Follows {
		if follow.Enabled && !state.Paused && access.AllowsNamespace(follow.EnvironmentID, follow.Namespace) && membership.AccessScope.AllowsNamespace(follow.EnvironmentID, follow.Namespace) && (selection.EnvironmentID.IsZero() || follow.EnvironmentID == selection.EnvironmentID) && (selection.Namespace == "" || follow.Namespace == selection.Namespace) {
			follows = append(follows, follow)
		}
	}
	if len(follows) == 0 {
		return []models.WorkspaceInboxItem{}, nil
	}
	rules, err := s.Alerts.Jobs.ListRules(ctx, repositories.WorkspaceAlertListQuery{WorkspaceID: state.WorkspaceID, Scope: membership.AccessScope, Limit: models.WorkspaceInboxFollowLimit})
	if err != nil {
		return nil, err
	}
	if len(rules) > models.WorkspaceInboxFollowLimit {
		return nil, models.ErrWorkspaceInboxUnavailable
	}
	byRule := map[primitive.ObjectID]models.WorkspaceAlertRule{}
	for _, rule := range rules {
		if !s.Alerts.validRule(rule) || rule.WorkspaceID != state.WorkspaceID || !access.AllowsNamespace(rule.EnvironmentID, rule.Namespace) {
			return nil, models.ErrWorkspaceInboxUnavailable
		}
		byRule[rule.ID] = rule
	}
	environments := map[primitive.ObjectID]bool{}
	for _, follow := range follows {
		rule, found := byRule[follow.RuleID]
		if !found || !inboxFollowsMatchRule(follow, rule) {
			return nil, models.ErrWorkspaceInboxUnavailable
		}
		if !environments[follow.EnvironmentID] {
			if err = s.Alerts.environment(ctx, state.WorkspaceID, follow.EnvironmentID); err != nil {
				return nil, err
			}
			environments[follow.EnvironmentID] = true
		}
	}
	events, err := s.Alerts.Jobs.InboxEvents(ctx, state.WorkspaceID, follows, cutoff)
	if err != nil {
		return nil, err
	}
	reads := map[primitive.ObjectID]bool{}
	for _, id := range state.ReadEventIDs {
		reads[id] = true
	}
	items := make([]models.WorkspaceInboxItem, 0, len(events))
	counts := map[primitive.ObjectID]int{}
	seen := map[primitive.ObjectID]bool{}
	for _, event := range events {
		rule, found := byRule[event.RuleID]
		if !found || !access.AllowsNamespace(event.EnvironmentID, event.Namespace) || event.FiredAt.After(cutoff) || seen[event.ID] {
			return nil, models.ErrWorkspaceInboxUnavailable
		}
		counts[event.RuleID]++
		if counts[event.RuleID] > 128 {
			return nil, models.ErrWorkspaceInboxUnavailable
		}
		item, itemErr := inboxItem(event, rule, reads[event.ID])
		if itemErr != nil {
			return nil, itemErr
		}
		seen[event.ID] = true
		items = append(items, item)
	}
	return items, nil
}

func (s *WorkspaceInboxService) currentRead(ctx context.Context, access AlertAccess, state models.WorkspaceInboxState) error {
	if _, err := s.authorize(ctx, access); err != nil {
		return err
	}
	current, err := s.State.GetState(ctx, access.WorkspaceID(), access.UserID())
	if err != nil {
		return err
	}
	if !validWorkspaceInboxState(current) {
		return models.ErrWorkspaceInboxUnavailable
	}
	if current.Revision != state.Revision {
		return models.ErrWorkspaceInboxConflict
	}
	_, err = s.authorize(ctx, access)
	return err
}

func (s *WorkspaceInboxService) Item(ctx context.Context, access AlertAccess, id primitive.ObjectID) (models.WorkspaceInboxItem, error) {
	ctx, cancel := context.WithTimeout(ctx, WorkspaceInboxOperationTimeout)
	defer cancel()
	if id.IsZero() {
		return models.WorkspaceInboxItem{}, ErrWorkspaceInboxInvalid
	}
	if _, err := s.authorize(ctx, access); err != nil {
		return models.WorkspaceInboxItem{}, inboxProjectionError(err)
	}
	state, err := s.State.GetState(ctx, access.WorkspaceID(), access.UserID())
	if err != nil {
		return models.WorkspaceInboxItem{}, err
	}
	cutoff, err := s.State.ServerTime(ctx)
	if err != nil {
		return models.WorkspaceInboxItem{}, err
	}
	items, err := s.eligibleItems(ctx, access, state, cutoff, WorkspaceInboxSelection{})
	if err != nil {
		return models.WorkspaceInboxItem{}, inboxProjectionError(err)
	}
	if err = s.currentRead(ctx, access, state); err != nil {
		return models.WorkspaceInboxItem{}, err
	}
	for _, item := range items {
		if item.ID == id {
			return item, nil
		}
	}
	return models.WorkspaceInboxItem{}, models.ErrWorkspaceInboxNotFound
}

func inboxProjectionError(err error) error {
	if errors.Is(err, models.ErrWorkspaceAlertUnavailable) {
		return models.ErrWorkspaceInboxUnavailable
	}
	if errors.Is(err, models.ErrWorkspaceAlertNotFound) {
		return models.ErrWorkspaceInboxNotFound
	}
	return err
}
