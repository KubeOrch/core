package services

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type WorkspaceInboxLimits struct {
	Follows              int `json:"follows"`
	ReadEvents           int `json:"readEvents"`
	MutationReceipts     int `json:"mutationReceipts"`
	UsedMutationReceipts int `json:"usedMutationReceipts"`
}
type WorkspaceInboxFollowsResponse struct {
	WorkspaceID   primitive.ObjectID            `json:"workspaceId"`
	RecipientID   primitive.ObjectID            `json:"recipientId"`
	StateRevision int64                         `json:"stateRevision"`
	Paused        bool                          `json:"paused"`
	Follows       []models.WorkspaceInboxFollow `json:"follows"`
	Limits        WorkspaceInboxLimits          `json:"limits"`
}

func inboxMutationDTO(row models.WorkspaceInboxState) models.WorkspaceInboxMutationResponse {
	return models.WorkspaceInboxMutationResponse{WorkspaceID: row.WorkspaceID, RecipientID: row.UserID, StateRevision: row.Revision, Paused: row.Paused}
}
func (s *WorkspaceInboxService) Follows(ctx context.Context, a AlertAccess) (WorkspaceInboxFollowsResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, WorkspaceInboxOperationTimeout)
	defer cancel()
	m, err := s.authorize(ctx, a)
	if err != nil {
		return WorkspaceInboxFollowsResponse{}, err
	}
	row, err := s.State.GetState(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return WorkspaceInboxFollowsResponse{}, err
	}
	if !validWorkspaceInboxState(row) {
		return WorkspaceInboxFollowsResponse{}, models.ErrWorkspaceInboxUnavailable
	}
	follows := []models.WorkspaceInboxFollow{}
	for _, f := range row.Follows {
		if m.AccessScope.AllowsNamespace(f.EnvironmentID, f.Namespace) && a.AllowsNamespace(f.EnvironmentID, f.Namespace) {
			follows = append(follows, f)
		}
	}
	err = s.currentRead(ctx, a, row)
	return WorkspaceInboxFollowsResponse{WorkspaceID: row.WorkspaceID, RecipientID: row.UserID, StateRevision: row.Revision, Paused: row.Paused, Follows: follows, Limits: WorkspaceInboxLimits{Follows: models.WorkspaceInboxFollowLimit, ReadEvents: models.WorkspaceInboxReadLimit, MutationReceipts: models.WorkspaceInboxReceiptLimit, UsedMutationReceipts: len(row.Receipts)}}, err
}
func inboxOperation(key string, a AlertAccess, operation string, id primitive.ObjectID, expected int64, payload any) (models.WorkspaceInboxReceipt, error) {
	if a == nil || expected < 0 || expected >= models.WorkspaceInboxReceiptLimit {
		return models.WorkspaceInboxReceipt{}, ErrWorkspaceInboxInvalid
	}
	hash, err := importKey(key)
	if err != nil {
		return models.WorkspaceInboxReceipt{}, ErrWorkspaceInboxInvalid
	}
	digest := importHash(struct {
		Workspace, User, Operation, ID string
		Expected                       int64
		Payload                        any
	}{a.WorkspaceID().Hex(), a.UserID().Hex(), operation, id.Hex(), expected, payload})
	return models.WorkspaceInboxReceipt{Key: hash, Digest: digest, ActorID: a.UserID(), Operation: operation}, nil
}
func inboxReplay(row models.WorkspaceInboxState, want models.WorkspaceInboxReceipt) (bool, error) {
	for _, old := range row.Receipts {
		if old.Key != want.Key {
			continue
		}
		if old.Digest != want.Digest || old.ActorID != want.ActorID || old.Operation != want.Operation {
			return false, models.ErrWorkspaceInboxConflict
		}
		return true, nil
	}
	return false, nil
}

type inboxEdit func(context.Context, *models.WorkspaceInboxState, time.Time) error

func (s *WorkspaceInboxService) mutate(ctx context.Context, a AlertAccess, key, op string, id primitive.ObjectID, expected int64, payload any, edit inboxEdit) (result models.WorkspaceInboxMutationResponse, replayed bool, outcome error) {
	if err := s.available(); err != nil {
		return result, false, err
	}
	receipt, err := inboxOperation(key, a, op, id, expected, payload)
	if err != nil {
		return result, false, err
	}
	ctx, _, now, release, err := s.begin(ctx, a)
	if err != nil {
		return result, false, err
	}
	defer func() { release(outcome) }()
	row, err := s.State.GetState(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return result, false, err
	}
	if !validWorkspaceInboxState(row) {
		return result, false, models.ErrWorkspaceInboxUnavailable
	}
	if replay, e := inboxReplay(row, receipt); e != nil || replay {
		return inboxMutationDTO(row), replay, e
	}
	if row.Paused || row.Revision != expected {
		return result, false, models.ErrWorkspaceInboxConflict
	}
	limit := models.WorkspaceInboxReceiptLimit - 1
	if op == "pause" {
		limit++
	}
	if len(row.Receipts) >= limit {
		return result, false, models.ErrWorkspaceInboxLimit
	}
	if err = edit(ctx, &row, now); err != nil {
		return result, false, err
	}
	row.Revision++
	receipt.Revision = row.Revision
	row.Receipts = append(row.Receipts, receipt)
	if row.CreatedAt.IsZero() {
		row.CreatedAt = now
	}
	row.UpdatedAt = now
	if !validWorkspaceInboxState(row) {
		return result, false, models.ErrWorkspaceInboxUnavailable
	}
	if _, err = s.authorize(ctx, a); err != nil {
		return result, false, err
	}
	err = s.State.SaveState(ctx, row, expected)
	return inboxMutationDTO(row), false, err
}
func (s *WorkspaceInboxService) SetFollow(ctx context.Context, a AlertAccess, ruleID primitive.ObjectID, enabled bool, key string, expected int64) (models.WorkspaceInboxMutationResponse, bool, error) {
	if ruleID.IsZero() {
		return models.WorkspaceInboxMutationResponse{}, false, ErrWorkspaceInboxInvalid
	}
	return s.mutate(ctx, a, key, "follow", ruleID, expected, enabled, func(ctx context.Context, row *models.WorkspaceInboxState, now time.Time) error {
		for i, follow := range row.Follows {
			if follow.RuleID != ruleID {
				continue
			}
			if !a.AllowsNamespace(follow.EnvironmentID, follow.Namespace) {
				return models.ErrWorkspaceInboxNotFound
			}
			// Disabling an existing follow needs no live Agent or rule; it is an
			// explicit personal stop. Re-enabling validates the current identity.
			if !enabled {
				row.Follows[i].Enabled = false
				return nil
			}
			rule, err := s.Alerts.Get(ctx, a, ruleID)
			if err != nil {
				return inboxSourceError(err)
			}
			if rule.ArchivedAt != nil {
				return models.ErrWorkspaceInboxNotFound
			}
			identity := models.WorkspaceInboxFollow{RuleID: rule.ID, EnvironmentID: rule.EnvironmentID, RegistrationID: rule.RegistrationID, Namespace: rule.Namespace, Condition: rule.Condition, Enabled: follow.Enabled, StartedAt: follow.StartedAt}
			if !reflect.DeepEqual(identity, follow) {
				return models.ErrWorkspaceInboxUnavailable
			}
			if !follow.Enabled {
				row.Follows[i].Enabled = true
				row.Follows[i].StartedAt = now
			}
			return nil
		}
		if len(row.Follows) >= models.WorkspaceInboxFollowLimit {
			return models.ErrWorkspaceInboxLimit
		}
		rule, err := s.Alerts.Get(ctx, a, ruleID)
		if err != nil {
			return inboxSourceError(err)
		}
		if rule.ArchivedAt != nil {
			return models.ErrWorkspaceInboxNotFound
		}
		row.Follows = append(row.Follows, models.WorkspaceInboxFollow{RuleID: rule.ID, EnvironmentID: rule.EnvironmentID, RegistrationID: rule.RegistrationID, Namespace: rule.Namespace, Condition: rule.Condition, Enabled: enabled, StartedAt: now})
		return nil
	})
}
func inboxSourceError(err error) error {
	if errors.Is(err, models.ErrWorkspaceAlertNotFound) {
		return models.ErrWorkspaceInboxNotFound
	}
	if errors.Is(err, ErrWorkspaceAlertAuthorization) {
		return ErrWorkspaceInboxAuthorization
	}
	if errors.Is(err, models.ErrWorkspaceAlertUnavailable) {
		return models.ErrWorkspaceInboxUnavailable
	}
	return err
}
func (s *WorkspaceInboxService) MarkRead(ctx context.Context, a AlertAccess, id primitive.ObjectID, key string, expected int64) (models.WorkspaceInboxMutationResponse, bool, error) {
	if id.IsZero() {
		return models.WorkspaceInboxMutationResponse{}, false, ErrWorkspaceInboxInvalid
	}
	return s.mutate(ctx, a, key, "read", id, expected, nil, func(ctx context.Context, row *models.WorkspaceInboxState, _ time.Time) error {
		if _, err := s.Item(ctx, a, id); err != nil {
			return err
		}
		for _, old := range row.ReadEventIDs {
			if old == id {
				return nil
			}
		}
		if len(row.ReadEventIDs) >= models.WorkspaceInboxReadLimit {
			return models.ErrWorkspaceInboxLimit
		}
		row.ReadEventIDs = append(row.ReadEventIDs, id)
		return nil
	})
}
func (s *WorkspaceInboxService) MarkAllRead(ctx context.Context, a AlertAccess, token, key string, expected int64) (models.WorkspaceInboxMutationResponse, bool, error) {
	if token == "" || len(token) > 1024 {
		return models.WorkspaceInboxMutationResponse{}, false, ErrWorkspaceInboxInvalid
	}
	return s.mutate(ctx, a, key, "mark_all", primitive.NilObjectID, expected, token, func(ctx context.Context, row *models.WorkspaceInboxState, _ time.Time) error {
		ids, err := s.MarkAllIDs(ctx, a, *row, token)
		if err != nil {
			return err
		}
		seen := map[primitive.ObjectID]bool{}
		for _, id := range row.ReadEventIDs {
			seen[id] = true
		}
		for _, id := range ids {
			if !seen[id] {
				row.ReadEventIDs = append(row.ReadEventIDs, id)
				seen[id] = true
			}
		}
		if len(row.ReadEventIDs) > models.WorkspaceInboxReadLimit {
			return models.ErrWorkspaceInboxLimit
		}
		return nil
	})
}
func (s *WorkspaceInboxService) Pause(ctx context.Context, a AlertAccess, key string, expected int64) (models.WorkspaceInboxMutationResponse, bool, error) {
	return s.mutate(ctx, a, key, "pause", primitive.NilObjectID, expected, nil, func(_ context.Context, row *models.WorkspaceInboxState, _ time.Time) error {
		row.Paused = true
		for i := range row.Follows {
			row.Follows[i].Enabled = false
		}
		return nil
	})
}
