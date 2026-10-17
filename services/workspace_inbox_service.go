package services

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/apimachinery/pkg/util/validation"
)

var (
	ErrWorkspaceInboxAuthorization = errors.New("current personal inbox access required")
	ErrWorkspaceInboxInvalid       = errors.New("invalid personal inbox request")
)

const WorkspaceInboxOperationTimeout = 15 * time.Second

type InboxMemberships interface {
	AcquireInboxPolicy(context.Context, models.Membership, primitive.ObjectID) (time.Time, error)
	ReleaseBuildPublicationPolicy(context.Context, primitive.ObjectID, primitive.ObjectID) error
}

type WorkspaceInboxService struct {
	State    *repositories.WorkspaceInboxRepository
	Alerts   *WorkspaceAlertService
	Policies InboxMemberships
}

type WorkspaceInboxSelection struct {
	EnvironmentID primitive.ObjectID
	Namespace     string
	Cursor        string
	Limit         int
}

func (s *WorkspaceInboxService) available() error {
	if s == nil || !s.State.Ready() || s.Alerts == nil || s.Alerts.available() != nil {
		return models.ErrWorkspaceInboxUnavailable
	}
	return nil
}
func (s *WorkspaceInboxService) authorize(ctx context.Context, a AlertAccess) (models.Membership, error) {
	if err := s.available(); err != nil {
		return models.Membership{}, err
	}
	m, err := s.Alerts.authorize(ctx, a, false)
	if errors.Is(err, ErrWorkspaceAlertAuthorization) {
		return m, ErrWorkspaceInboxAuthorization
	}
	return m, err
}
func validInboxHash(text string) bool {
	if len(text) != 64 {
		return false
	}
	_, err := hex.DecodeString(text)
	if err != nil {
		return false
	}
	for _, r := range text {
		if r >= 'A' && r <= 'F' {
			return false
		}
	}
	return true
}
func validWorkspaceInboxState(row models.WorkspaceInboxState) bool {
	expected := repositories.EmptyWorkspaceInboxState(row.WorkspaceID, row.UserID)
	if row.ID != expected.ID || row.WorkspaceID.IsZero() || row.UserID.IsZero() || row.SchemaVersion != 1 || row.Revision < 0 || row.Revision != int64(len(row.Receipts)) || row.Follows == nil || row.ReadEventIDs == nil || row.Receipts == nil || len(row.Follows) > models.WorkspaceInboxFollowLimit || len(row.ReadEventIDs) > models.WorkspaceInboxReadLimit || len(row.Receipts) > models.WorkspaceInboxReceiptLimit {
		return false
	}
	if row.Revision == 0 {
		return !row.Paused && len(row.Follows) == 0 && len(row.ReadEventIDs) == 0 && row.CreatedAt.IsZero() && row.UpdatedAt.IsZero()
	}
	if row.CreatedAt.IsZero() || row.UpdatedAt.Before(row.CreatedAt) {
		return false
	}
	follows := map[primitive.ObjectID]bool{}
	for _, f := range row.Follows {
		if f.RuleID.IsZero() || f.EnvironmentID.IsZero() || f.RegistrationID.IsZero() || follows[f.RuleID] || f.StartedAt.Before(row.CreatedAt) || f.StartedAt.After(row.UpdatedAt) || len(validation.IsDNS1123Label(f.Namespace)) > 0 || f.Condition != "pod_failed" && f.Condition != "job_failed" || row.Paused && f.Enabled {
			return false
		}
		follows[f.RuleID] = true
	}
	reads := map[primitive.ObjectID]bool{}
	for _, id := range row.ReadEventIDs {
		if id.IsZero() || reads[id] {
			return false
		}
		reads[id] = true
	}
	keys := map[string]bool{}
	for i, r := range row.Receipts {
		if !validInboxHash(r.Key) || !validInboxHash(r.Digest) || r.ActorID != row.UserID || keys[r.Key] || r.Revision != int64(i+1) {
			return false
		}
		switch r.Operation {
		case "follow", "read", "mark_all", "pause":
		default:
			return false
		}
		if r.Operation == "pause" && (!row.Paused || i != len(row.Receipts)-1) {
			return false
		}
		keys[r.Key] = true
	}
	if row.Paused && row.Receipts[len(row.Receipts)-1].Operation != "pause" {
		return false
	}
	return len(row.Receipts) < models.WorkspaceInboxReceiptLimit || row.Paused
}

func inboxDefinitive(err error) bool {
	var quota *models.WorkspaceQuotaExceeded
	if errors.As(err, &quota) || errors.Is(err, models.ErrWorkspaceQuotaConflict) {
		return true
	}
	return err == nil || errors.Is(err, models.ErrWorkspaceInboxNotFound) || errors.Is(err, models.ErrWorkspaceInboxConflict) || errors.Is(err, models.ErrWorkspaceInboxUnavailable) || errors.Is(err, models.ErrWorkspaceInboxLimit) || errors.Is(err, ErrWorkspaceInboxAuthorization) || errors.Is(err, ErrWorkspaceInboxInvalid) || errors.Is(err, models.ErrWorkspaceAlertNotFound) || errors.Is(err, models.ErrWorkspaceAlertConflict) || errors.Is(err, ErrWorkspaceAlertAuthorization)
}

func (s *WorkspaceInboxService) begin(ctx context.Context, a AlertAccess) (context.Context, models.Membership, time.Time, func(error), error) {
	ctx, cancel := context.WithTimeout(ctx, WorkspaceInboxOperationTimeout)
	m, err := s.authorize(ctx, a)
	if err != nil || s.Policies == nil {
		cancel()
		if err == nil {
			err = models.ErrWorkspaceInboxUnavailable
		}
		return ctx, m, time.Time{}, nil, err
	}
	claim := primitive.NewObjectID()
	now, err := s.Policies.AcquireInboxPolicy(ctx, m, claim)
	if err != nil {
		cancel()
		return ctx, m, time.Time{}, nil, err
	}
	release := func(outcome error) {
		defer cancel()
		if ctx.Err() != nil || !inboxDefinitive(outcome) {
			return
		}
		clean, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		_ = s.Policies.ReleaseBuildPublicationPolicy(clean, m.WorkspaceID, claim)
	}
	return ctx, m, now, release, nil
}
