package services

import (
	"context"
	"encoding/base64"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/apimachinery/pkg/util/validation"
	"math"
	"strconv"
	"time"
)

func validWorkspaceAlertEvent(row models.WorkspaceAlertEvent) bool {
	uid, err := uuid.Parse(row.ObjectUID)
	if err != nil || uid == uuid.Nil || uid.String() != row.ObjectUID || row.ID.IsZero() || row.RuleID.IsZero() || row.WorkspaceID.IsZero() || row.EnvironmentID.IsZero() || row.RegistrationID.IsZero() || row.UserID.IsZero() || row.Revision < 1 || row.Revision > 1<<53-1 || row.RuleRevision < 1 || row.RuleRevision > 1<<53-1 || len(validation.IsDNS1123Label(row.Namespace)) > 0 || len(validation.IsDNS1123Subdomain(row.ObjectName)) > 0 || row.ObservedAt.IsZero() || row.ReceivedAt.IsZero() || row.FiredAt.IsZero() || row.ObservedAt.After(row.ReceivedAt) || !validAlertMetadata(row.RuleName, "", row.Severity, nil) || len(row.Deliveries) > 2 || row.Receipts == nil || len(row.Receipts) > 128 {
		return false
	}
	if row.Condition == "pod_failed" {
		if row.GroupVersion != "v1" || row.Resource != "pods" || row.Phase != "Failed" || row.FailedCount != 0 {
			return false
		}
	} else if row.Condition == "job_failed" {
		if row.GroupVersion != "batch/v1" || row.Resource != "jobs" || row.Phase != "" || row.FailedCount <= 0 || row.FailedCount > math.MaxInt32 {
			return false
		}
	} else {
		return false
	}
	if row.Status != models.AlertEventFiring && row.Status != models.AlertEventAcknowledged && row.Status != models.AlertEventResolved {
		return false
	}
	seen := map[string]bool{}
	for _, r := range row.Receipts {
		if !validAlertReceipt(r, row.Revision) || seen[r.Key] {
			return false
		}
		seen[r.Key] = true
	}
	channels := map[primitive.ObjectID]bool{}
	for _, d := range row.Deliveries {
		if d.ChannelID.IsZero() || d.ChannelRevision < 1 || d.ChannelRevision > 1<<53-1 || channels[d.ChannelID] {
			return false
		}
		channels[d.ChannelID] = true
		switch d.Status {
		case "pending", "unknown", "succeeded", "failed", "unavailable":
		default:
			return false
		}
		if !validAlertDeliveryReason(d.Reason) {
			return false
		}
	}
	return true
}
func (s *WorkspaceAlertService) GetEvent(ctx context.Context, a AlertAccess, id primitive.ObjectID) (models.WorkspaceAlertEvent, error) {
	ctx, c := context.WithTimeout(ctx, repositories.WorkspaceAlertOperationTimeout)
	defer c()
	if err := s.available(); err != nil {
		return models.WorkspaceAlertEvent{}, err
	}
	if _, err := s.authorize(ctx, a, false); err != nil {
		return models.WorkspaceAlertEvent{}, err
	}
	row, err := s.Jobs.GetEvent(ctx, a.WorkspaceID(), id)
	if err != nil {
		return row, err
	}
	if !validWorkspaceAlertEvent(row) {
		return models.WorkspaceAlertEvent{}, models.ErrWorkspaceAlertUnavailable
	}
	if !a.AllowsNamespace(row.EnvironmentID, row.Namespace) {
		return models.WorkspaceAlertEvent{}, models.ErrWorkspaceAlertNotFound
	}
	if err = s.environment(ctx, row.WorkspaceID, row.EnvironmentID); err != nil {
		return models.WorkspaceAlertEvent{}, err
	}
	_, err = s.authorize(ctx, a, false)
	return row, err
}
func (s *WorkspaceAlertService) ListEvents(ctx context.Context, a AlertAccess, sel WorkspaceAlertSelection) ([]models.WorkspaceAlertEvent, models.PageInfo, error) {
	ctx, c := context.WithTimeout(ctx, repositories.WorkspaceAlertOperationTimeout)
	defer c()
	if err := s.available(); err != nil {
		return nil, models.PageInfo{}, err
	}
	q, b, err := s.listQuery(ctx, a, sel, true)
	if err != nil {
		return nil, models.PageInfo{}, err
	}
	rows, err := s.Jobs.ListEvents(ctx, q)
	if err != nil {
		return nil, models.PageInfo{}, err
	}
	for _, r := range rows {
		if !validWorkspaceAlertEvent(r) || r.WorkspaceID != a.WorkspaceID() || !a.AllowsNamespace(r.EnvironmentID, r.Namespace) {
			return nil, models.PageInfo{}, models.ErrWorkspaceAlertUnavailable
		}
	}
	p := models.PageInfo{}
	if len(rows) > sel.Limit {
		last := rows[sel.Limit-1]
		next := base64.RawURLEncoding.EncodeToString([]byte(b + ":" + strconv.FormatInt(last.FiredAt.UnixMilli(), 10) + ":" + last.ID.Hex()))
		p = models.PageInfo{HasMore: true, NextCursor: &next}
		rows = rows[:sel.Limit]
	}
	_, err = s.authorize(ctx, a, false)
	return rows, p, err
}
func (s *WorkspaceAlertService) EventStatus(ctx context.Context, a AlertAccess, id primitive.ObjectID, key string, expected int64, resolve bool) (result models.WorkspaceAlertEvent, replayed bool, outcome error) {
	if err := s.available(); err != nil {
		return result, false, err
	}
	if _, err := s.authorize(ctx, a, true); err != nil {
		return result, false, err
	}
	op := "acknowledge"
	if resolve {
		op = "resolve"
	}
	receipt, err := alertOperation(key, a, op, id, expected, nil)
	if err != nil {
		return result, false, err
	}
	ctx, release, err := s.beginActor(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return result, false, err
	}
	defer func() { release(outcome) }()
	if _, err = s.authorize(ctx, a, true); err != nil {
		return result, false, err
	}
	row, err := s.Jobs.GetEvent(ctx, a.WorkspaceID(), id)
	if err != nil {
		return result, false, err
	}
	if !validWorkspaceAlertEvent(row) {
		return result, false, models.ErrWorkspaceAlertUnavailable
	}
	if replay, e := alertReplay(row.Receipts, receipt); e != nil || replay {
		return row, replay, e
	}
	if row.Revision != expected || row.Status == models.AlertEventResolved || !resolve && row.Status != models.AlertEventFiring {
		return result, false, models.ErrWorkspaceAlertConflict
	}
	if len(row.Receipts) >= 128 {
		return result, false, models.ErrWorkspaceAlertLimit
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	if resolve {
		row.Status = models.AlertEventResolved
		row.ResolvedAt = &now
		// Closure is separate from acknowledgement. Preserve the original
		// acknowledgement actor/time, and never invent acknowledgement when
		// the first explicit decision is resolution.
	} else {
		row.Status = models.AlertEventAcknowledged
		row.AcknowledgedBy = a.UserID()
		row.AcknowledgedAt = &now
	}
	row.Revision++
	receipt.Revision = row.Revision
	err = s.Jobs.EventStatus(ctx, row, expected, receipt)
	row.Receipts = append(row.Receipts, receipt)
	return row, false, err
}
