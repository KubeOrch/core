package services

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func validLegacyInboxMetadata(row models.LegacyWorkspaceInbox) bool {
	validDate := func(at time.Time) bool { return at.UnixMilli() > 0 && at.UnixMilli() <= 253402300799999 }
	return !row.ID.IsZero() && !row.UserID.IsZero() && row.Revision >= 0 && row.Revision <= 1 && validDate(row.CreatedAt) && validDate(row.UpdatedAt) && !row.UpdatedAt.Before(row.CreatedAt) && (row.ArchivedAt == nil || validDate(*row.ArchivedAt) && row.ArchivedAt.Equal(row.UpdatedAt))
}

func (s *WorkspaceInboxService) authorizeLegacy(ctx context.Context, a AlertAccess) error {
	m, err := s.authorize(ctx, a)
	if err != nil {
		return err
	}
	if m.AccessScope != nil || a.Restricted() {
		return ErrWorkspaceInboxAuthorization
	}
	return nil
}
func (s *WorkspaceInboxService) Legacy(ctx context.Context, a AlertAccess, limit int, cursor string) ([]models.LegacyWorkspaceInbox, models.PageInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, WorkspaceInboxOperationTimeout)
	defer cancel()
	if err := s.authorizeLegacy(ctx, a); err != nil {
		return nil, models.PageInfo{}, err
	}
	if limit < 1 || limit > 100 || len(cursor) > 192 {
		return nil, models.PageInfo{}, ErrWorkspaceInboxInvalid
	}
	binding := importHash(struct {
		Workspace, User, Role string
		Revision              int64
		Limit                 int
	}{a.WorkspaceID().Hex(), a.UserID().Hex(), string(a.Role()), a.AccessScopeRevision(), limit})
	var after primitive.ObjectID
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		parts := strings.Split(string(raw), ":")
		if err != nil || len(parts) != 2 || parts[0] != binding {
			return nil, models.PageInfo{}, ErrWorkspaceInboxInvalid
		}
		after, err = primitive.ObjectIDFromHex(parts[1])
		if err != nil || after.IsZero() || after.Hex() != parts[1] {
			return nil, models.PageInfo{}, ErrWorkspaceInboxInvalid
		}
	}
	rows, err := s.State.Legacy(ctx, a.UserID(), after, limit)
	if err != nil {
		return nil, models.PageInfo{}, err
	}
	for _, row := range rows {
		if !validLegacyInboxMetadata(row) || row.UserID != a.UserID() || row.Revision != 0 || row.ArchivedAt != nil {
			return nil, models.PageInfo{}, models.ErrWorkspaceInboxUnavailable
		}
	}
	page := models.PageInfo{}
	if len(rows) > limit {
		next := base64.RawURLEncoding.EncodeToString([]byte(binding + ":" + rows[limit-1].ID.Hex()))
		page = models.PageInfo{HasMore: true, NextCursor: &next}
		rows = rows[:limit]
	}
	return rows, page, s.authorizeLegacy(ctx, a)
}
func (s *WorkspaceInboxService) ArchiveLegacy(ctx context.Context, a AlertAccess, id primitive.ObjectID, key string, expected int64) (result models.LegacyWorkspaceInbox, replayed bool, outcome error) {
	if id.IsZero() || expected != 0 {
		return result, false, ErrWorkspaceInboxInvalid
	}
	if err := s.authorizeLegacy(ctx, a); err != nil {
		return result, false, err
	}
	r, err := inboxOperation(key, a, "legacy_archive", id, expected, nil)
	if err != nil {
		return result, false, err
	}
	ctx, _, now, release, err := s.begin(ctx, a)
	if err != nil {
		return result, false, err
	}
	defer func() { release(outcome) }()
	if err = s.authorizeLegacy(ctx, a); err != nil {
		return result, false, err
	}
	row, err := s.State.OriginalLegacy(ctx, a.UserID(), id)
	if err != nil {
		return result, false, err
	}
	if !validLegacyInboxMetadata(row.LegacyWorkspaceInbox) || row.UserID != a.UserID() || row.ID != id {
		return result, false, models.ErrWorkspaceInboxUnavailable
	}
	if row.Receipt != nil {
		old := row.Receipt
		if old.WorkspaceID == a.WorkspaceID() && old.ActorID == a.UserID() && old.Key == r.Key && old.Digest == r.Digest && old.Operation == "legacy_archive" && old.Revision == 1 && row.Revision == 1 && row.ArchivedAt != nil {
			return row.LegacyWorkspaceInbox, true, nil
		}
		return result, false, models.ErrWorkspaceInboxConflict
	}
	if row.Revision != 0 || row.ArchivedAt != nil {
		return result, false, models.ErrWorkspaceInboxConflict
	}
	r.Revision = 1
	result, err = s.State.ArchiveLegacy(ctx, row.LegacyWorkspaceInbox, models.LegacyWorkspaceInboxReceipt{WorkspaceID: a.WorkspaceID(), WorkspaceInboxReceipt: r}, now)
	return result, false, err
}
