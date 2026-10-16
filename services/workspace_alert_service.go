package services

import (
	"context"
	"encoding/base64"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/apimachinery/pkg/util/validation"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrWorkspaceAlertAuthorization = errors.New("current alert workspace access required")
var ErrWorkspaceAlertInvalid = errors.New("invalid workspace alert request")

type AlertAccess = ImportAccess
type WorkspaceAlertService struct {
	Jobs         *repositories.WorkspaceAlertRepository
	Memberships  ExtensionMemberships
	Environments ImportEnvironmentStore
	Agents       *repositories.AgentRegistrationRepository
	Observations *AgentObservationService
	Channels     *NotificationChannelService
	Audit        AuditRecorder
}

func (s *WorkspaceAlertService) available() error {
	if s == nil || !s.Jobs.Ready() || s.Memberships == nil || s.Environments == nil || s.Agents == nil {
		return models.ErrWorkspaceAlertUnavailable
	}
	return nil
}
func (s *WorkspaceAlertService) membership(ctx context.Context, w, u primitive.ObjectID) (models.Membership, error) {
	if w.IsZero() || u.IsZero() || s.Memberships == nil {
		return models.Membership{}, ErrWorkspaceAlertAuthorization
	}
	m, found, err := s.Memberships.FindMembership(ctx, w, u)
	if err != nil {
		return m, err
	}
	if !found || m.ID.IsZero() || m.WorkspaceID != w || m.UserID != u || m.Status != models.MembershipStatusActive || !m.Role.IsValid() || m.AccessScope.Validate() != nil {
		return m, ErrWorkspaceAlertAuthorization
	}
	return m, nil
}
func (s *WorkspaceAlertService) authorize(ctx context.Context, a AlertAccess, manage bool) (models.Membership, error) {
	if a == nil {
		return models.Membership{}, ErrWorkspaceAlertAuthorization
	}
	m, err := s.membership(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return m, err
	}
	if m.Role != a.Role() || m.AccessScopeRevision != a.AccessScopeRevision() || manage && (!m.Role.CanManageMembers() || m.AccessScope != nil || a.Restricted()) {
		return m, ErrWorkspaceAlertAuthorization
	}
	return m, nil
}
func (s *WorkspaceAlertService) environment(ctx context.Context, w, e primitive.ObjectID) error {
	env, err := s.Environments.GetEnvironment(ctx, w, e)
	if errors.Is(err, repositories.ErrEnvironmentNotFound) {
		return models.ErrWorkspaceAlertNotFound
	}
	if err != nil {
		return err
	}
	if env == nil || env.ID != e || env.WorkspaceID != w {
		return models.ErrWorkspaceAlertNotFound
	}
	return nil
}
func alertDefinitive(err error) bool {
	return err == nil || errors.Is(err, models.ErrWorkspaceAlertConflict) || errors.Is(err, models.ErrWorkspaceAlertNotFound) || errors.Is(err, models.ErrWorkspaceAlertUnavailable) || errors.Is(err, models.ErrWorkspaceAlertLimit) || errors.Is(err, ErrWorkspaceAlertInvalid) || errors.Is(err, ErrWorkspaceAlertAuthorization)
}
func (s *WorkspaceAlertService) beginActor(ctx context.Context, w, u primitive.ObjectID) (context.Context, func(error), error) {
	ctx, cancel := context.WithTimeout(ctx, repositories.WorkspaceAlertOperationTimeout)
	m, err := s.membership(ctx, w, u)
	if err != nil || !m.Role.CanManageMembers() || m.AccessScope != nil {
		cancel()
		if err == nil {
			err = ErrWorkspaceAlertAuthorization
		}
		return ctx, nil, err
	}
	claim := primitive.NewObjectID()
	if err = s.Memberships.AcquireBuildPublicationPolicy(ctx, w, u, claim); err != nil {
		cancel()
		if errors.Is(err, repositories.ErrBuildPublicationConflict) {
			err = models.ErrWorkspaceAlertConflict
		}
		return ctx, nil, err
	}
	ctx, retireProof := withCredentialConsumerPolicy(ctx, m)
	return ctx, func(outcome error) {
		retireProof()
		defer cancel()
		if ctx.Err() != nil || !alertDefinitive(outcome) {
			return
		}
		clean, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		_ = s.Memberships.ReleaseBuildPublicationPolicy(clean, w, claim)
	}, nil
}
func validAlertMetadata(name, description string, severity models.AlertSeverity, channels []models.WorkspaceAlertChannelRef) bool {
	if name == "" || name != strings.TrimSpace(name) || len(name) > 128 || len(description) > 1024 || !utf8.ValidString(name) || !utf8.ValidString(description) || strings.ContainsAny(name+description, "\x00\r\n") || len(channels) > 2 {
		return false
	}
	if severity != models.AlertSeverityCritical && severity != models.AlertSeverityWarning && severity != models.AlertSeverityInfo {
		return false
	}
	seen := map[primitive.ObjectID]bool{}
	for _, ch := range channels {
		if ch.ID.IsZero() || ch.Revision < 1 || ch.Revision > 1<<53-1 || seen[ch.ID] {
			return false
		}
		seen[ch.ID] = true
	}
	return true
}
func (s *WorkspaceAlertService) validRule(row models.WorkspaceAlertRule) bool {
	if row.ID.IsZero() || row.WorkspaceID.IsZero() || row.EnvironmentID.IsZero() || row.RegistrationID.IsZero() || row.UserID.IsZero() || row.SchemaVersion != 1 || row.Revision < 1 || row.Revision > 1<<53-1 || row.MembershipRevision < 0 || len(validation.IsDNS1123Label(row.Namespace)) > 0 || (row.Condition != "pod_failed" && row.Condition != "job_failed") || !validAlertMetadata(row.Name, row.Description, row.Severity, row.Channels) || len(row.Receipts) < 1 || len(row.Receipts) > 128 || row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() {
		return false
	}
	if !validAlertEvaluationReason(row.EvaluationReason) {
		return false
	}
	if row.ArchivedAt != nil && (row.Enabled || row.EvaluationStatus != "disabled") {
		return false
	}
	if row.EvaluationStatus != "pending" && row.EvaluationStatus != "disabled" && row.EvaluationStatus != "not_firing" && row.EvaluationStatus != "firing" && row.EvaluationStatus != "unavailable" {
		return false
	}
	seen := map[string]bool{}
	for _, r := range row.Receipts {
		if !validAlertReceipt(r, row.Revision) || seen[r.Key] {
			return false
		}
		seen[r.Key] = true
	}
	return true
}
func validAlertReceipt(r models.WorkspaceAlertReceipt, revision int64) bool {
	return len(r.Key) == 64 && buildCommit.MatchString(r.Key) && len(r.Digest) == 64 && buildCommit.MatchString(r.Digest) && !r.ActorID.IsZero() && r.Revision >= 1 && r.Revision <= revision && (r.Operation == "create" || r.Operation == "migrate" || r.Operation == "update" || r.Operation == "archive" || r.Operation == "acknowledge" || r.Operation == "resolve")
}
func (s *WorkspaceAlertService) source(ctx context.Context, row models.WorkspaceAlertRule) error {
	if err := s.environment(ctx, row.WorkspaceID, row.EnvironmentID); err != nil {
		return err
	}
	reg, found, err := s.Agents.LookupRegistrationContext(ctx, row.RegistrationID)
	if err != nil {
		return err
	}
	if !found || reg.ID != row.RegistrationID || reg.WorkspaceID != row.WorkspaceID || reg.EnvironmentID != row.EnvironmentID || reg.Namespace != row.Namespace || reg.Status != models.AgentActive || reg.RevokedAt != nil || !observationContains(reg.Capabilities, "observe") {
		return models.ErrWorkspaceAlertNotFound
	}
	resources := reg.Resources
	if resources == nil {
		resources = models.Stage1AgentResources()
	}
	gv, res := "v1", "pods"
	if row.Condition == "job_failed" {
		gv, res = "batch/v1", "jobs"
	}
	if !sessionObservationResourceAllowed(resources, gv, res) {
		return models.ErrWorkspaceAlertNotFound
	}
	return nil
}
func (s *WorkspaceAlertService) channels(ctx context.Context, row models.WorkspaceAlertRule) error {
	if len(row.Channels) == 0 {
		return nil
	}
	if s.Channels == nil {
		return models.ErrWorkspaceAlertUnavailable
	}
	for _, ref := range row.Channels {
		ch, err := s.Channels.getForAlert(ctx, NotificationChannelScope{WorkspaceID: row.WorkspaceID, UserID: row.UserID}, ref.ID)
		if err != nil {
			return models.ErrWorkspaceAlertNotFound
		}
		if ch.WorkspaceID != row.WorkspaceID.Hex() || ch.Revision != ref.Revision || !ch.Enabled || !ch.CredentialsConfigured || ch.RequiresCredentialReplacement {
			return models.ErrWorkspaceAlertConflict
		}
	}
	return nil
}
func alertRequest(req models.CreateWorkspaceAlertRequest, w, u primitive.ObjectID) (models.WorkspaceAlertRule, error) {
	e, ee := primitive.ObjectIDFromHex(req.EnvironmentID)
	r, re := primitive.ObjectIDFromHex(req.RegistrationID)
	row := models.WorkspaceAlertRule{WorkspaceID: w, UserID: u, EnvironmentID: e, RegistrationID: r, Namespace: req.Namespace, Condition: req.Condition, Name: req.Name, Description: req.Description, Severity: req.Severity, Enabled: req.Enabled, Channels: req.Channels}
	if ee != nil || re != nil || e.IsZero() || r.IsZero() || e.Hex() != req.EnvironmentID || r.Hex() != req.RegistrationID || len(validation.IsDNS1123Label(req.Namespace)) > 0 || (req.Condition != "pod_failed" && req.Condition != "job_failed") || !validAlertMetadata(req.Name, req.Description, req.Severity, req.Channels) {
		return row, ErrWorkspaceAlertInvalid
	}
	if row.Channels == nil {
		row.Channels = []models.WorkspaceAlertChannelRef{}
	}
	return row, nil
}
func alertOperation(key string, a AlertAccess, operation string, id primitive.ObjectID, expected int64, request any) (models.WorkspaceAlertReceipt, error) {
	kh, err := importKey(key)
	if err != nil || expected < 0 || expected > 1<<53-2 {
		return models.WorkspaceAlertReceipt{}, ErrWorkspaceAlertInvalid
	}
	return models.WorkspaceAlertReceipt{Key: kh, Digest: importHash(struct {
		Workspace, Actor, Operation, ID string
		Expected                        int64
		Request                         any
	}{a.WorkspaceID().Hex(), a.UserID().Hex(), operation, id.Hex(), expected, request}), ActorID: a.UserID(), Operation: operation, Revision: expected + 1}, nil
}
func alertReplay(receipts []models.WorkspaceAlertReceipt, receipt models.WorkspaceAlertReceipt) (bool, error) {
	for _, r := range receipts {
		if r.Key == receipt.Key {
			if r.Digest != receipt.Digest || r.ActorID != receipt.ActorID || r.Operation != receipt.Operation {
				return false, models.ErrWorkspaceAlertConflict
			}
			return true, nil
		}
	}
	return false, nil
}
func (s *WorkspaceAlertService) Create(ctx context.Context, a AlertAccess, req models.CreateWorkspaceAlertRequest, key string) (models.WorkspaceAlertRule, bool, error) {
	return s.create(ctx, a, req, key, primitive.NilObjectID, 0)
}
func (s *WorkspaceAlertService) Migrate(ctx context.Context, a AlertAccess, req models.MigrateWorkspaceAlertRequest, key string, expected int64) (models.WorkspaceAlertRule, bool, error) {
	id, err := primitive.ObjectIDFromHex(req.LegacyID)
	if err != nil || id.IsZero() || id.Hex() != req.LegacyID {
		return models.WorkspaceAlertRule{}, false, ErrWorkspaceAlertInvalid
	}
	return s.create(ctx, a, req.CreateWorkspaceAlertRequest, key, id, expected)
}
func (s *WorkspaceAlertService) create(ctx context.Context, a AlertAccess, req models.CreateWorkspaceAlertRequest, key string, legacy primitive.ObjectID, expected int64) (result models.WorkspaceAlertRule, replayed bool, outcome error) {
	if err := s.available(); err != nil {
		return result, false, err
	}
	m, err := s.authorize(ctx, a, true)
	if err != nil {
		return result, false, err
	}
	row, err := alertRequest(req, a.WorkspaceID(), a.UserID())
	if err != nil {
		return result, false, err
	}
	op := "create"
	if !legacy.IsZero() {
		op = "migrate"
	}
	receipt, err := alertOperation(key, a, op, legacy, expected, req)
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
	if old, e := s.Jobs.Existing(ctx, a.WorkspaceID(), receipt.Key); e == nil {
		if !s.validRule(old) {
			return result, false, models.ErrWorkspaceAlertUnavailable
		}
		replay, e := alertReplay(old.Receipts, receipt)
		return old, replay, e
	} else if !errors.Is(e, models.ErrWorkspaceAlertNotFound) {
		return result, false, e
	}
	if err = s.source(ctx, row); err != nil {
		return result, false, err
	}
	if err = s.channels(ctx, row); err != nil {
		return result, false, err
	}
	n, err := s.Jobs.CountRules(ctx, a.WorkspaceID())
	if err != nil {
		return result, false, err
	}
	if n >= 32 {
		return result, false, models.ErrWorkspaceAlertLimit
	}
	now := time.Now().UTC()
	row.ID = primitive.NewObjectID()
	row.Revision = 1
	row.SchemaVersion = 1
	row.MembershipRevision = m.AccessScopeRevision
	row.CreatedAt = now
	row.UpdatedAt = now
	row.EvaluationStatus = "disabled"
	if row.Enabled {
		row.EvaluationStatus = "pending"
	}
	receipt.Revision = 1
	if !legacy.IsZero() {
		old, e := s.Jobs.Original(ctx, a.UserID(), legacy)
		if e != nil {
			return result, false, e
		}
		if old.UserID != a.UserID() || !old.WorkspaceID.IsZero() || old.SchemaVersion == 1 || old.Revision != expected {
			return result, false, models.ErrWorkspaceAlertConflict
		}
		row.ID = legacy
		row.Revision = expected + 1
		receipt.Revision = row.Revision
	}
	row.Receipts = []models.WorkspaceAlertReceipt{receipt}
	if legacy.IsZero() {
		err = s.Jobs.Insert(ctx, row)
	} else {
		err = s.Jobs.Migrate(ctx, row, expected)
	}
	return row, false, err
}
func (s *WorkspaceAlertService) Get(ctx context.Context, a AlertAccess, id primitive.ObjectID) (models.WorkspaceAlertRule, error) {
	ctx, cancel := context.WithTimeout(ctx, repositories.WorkspaceAlertOperationTimeout)
	defer cancel()
	if err := s.available(); err != nil {
		return models.WorkspaceAlertRule{}, err
	}
	if _, err := s.authorize(ctx, a, false); err != nil {
		return models.WorkspaceAlertRule{}, err
	}
	row, err := s.Jobs.GetRule(ctx, a.WorkspaceID(), id)
	if err != nil {
		return row, err
	}
	if !s.validRule(row) {
		return models.WorkspaceAlertRule{}, models.ErrWorkspaceAlertUnavailable
	}
	if !a.AllowsNamespace(row.EnvironmentID, row.Namespace) {
		return models.WorkspaceAlertRule{}, models.ErrWorkspaceAlertNotFound
	}
	if err = s.environment(ctx, row.WorkspaceID, row.EnvironmentID); err != nil {
		return models.WorkspaceAlertRule{}, err
	}
	_, err = s.authorize(ctx, a, false)
	return row, err
}
func (s *WorkspaceAlertService) Update(ctx context.Context, a AlertAccess, id primitive.ObjectID, req models.UpdateWorkspaceAlertRequest, key string, expected int64, archive bool) (result models.WorkspaceAlertRule, replayed bool, outcome error) {
	if err := s.available(); err != nil {
		return result, false, err
	}
	if _, err := s.authorize(ctx, a, true); err != nil {
		return result, false, err
	}
	op := "update"
	if archive {
		op = "archive"
	} else if !validAlertMetadata(req.Name, req.Description, req.Severity, req.Channels) {
		return result, false, ErrWorkspaceAlertInvalid
	}
	receipt, err := alertOperation(key, a, op, id, expected, req)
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
	row, err := s.Jobs.GetRule(ctx, a.WorkspaceID(), id)
	if err != nil {
		return result, false, err
	}
	if !s.validRule(row) {
		return result, false, models.ErrWorkspaceAlertUnavailable
	}
	if replay, e := alertReplay(row.Receipts, receipt); e != nil || replay {
		return row, replay, e
	}
	if row.Revision != expected || row.ArchivedAt != nil {
		return result, false, models.ErrWorkspaceAlertConflict
	}
	if len(row.Receipts) >= 128 || len(row.Receipts) >= 127 && !archive && req.Enabled {
		return result, false, models.ErrWorkspaceAlertLimit
	}
	now := time.Now().UTC()
	if archive {
		row.Enabled = false
		row.ArchivedAt = &now
		row.Channels = []models.WorkspaceAlertChannelRef{}
	} else {
		previousChannels := row.Channels
		row.Name = req.Name
		row.Description = req.Description
		row.Severity = req.Severity
		row.Enabled = req.Enabled
		row.Channels = req.Channels
		if row.Channels == nil {
			row.Channels = []models.WorkspaceAlertChannelRef{}
		}
		// Disabling remains available after source or channel revocation. A
		// paused rule may retain existing immutable refs but cannot add foreign
		// or stale channel refs without current validation.
		if row.Enabled {
			if err = s.source(ctx, row); err != nil {
				return result, false, err
			}
		}
		if row.Enabled || !reflect.DeepEqual(previousChannels, row.Channels) {
			if err = s.channels(ctx, row); err != nil {
				return result, false, err
			}
		}
	}
	row.Revision++
	row.UpdatedAt = now
	row.EvaluationStatus = "disabled"
	if row.Enabled {
		row.EvaluationStatus = "pending"
	}
	receipt.Revision = row.Revision
	err = s.Jobs.Update(ctx, row, expected, receipt)
	row.Receipts = append(row.Receipts, receipt)
	return row, false, err
}

type WorkspaceAlertSelection struct {
	EnvironmentID, RuleID primitive.ObjectID
	Namespace, Cursor     string
	Limit                 int
	Legacy                bool
}
type LegacyWorkspaceAlert struct {
	ID        primitive.ObjectID `json:"id"`
	CreatedBy primitive.ObjectID `json:"createdBy"`
	Revision  int64              `json:"revision"`
	CreatedAt time.Time          `json:"createdAt"`
	UpdatedAt time.Time          `json:"updatedAt"`
}

func (s *WorkspaceAlertService) listQuery(ctx context.Context, a AlertAccess, sel WorkspaceAlertSelection, event bool) (repositories.WorkspaceAlertListQuery, string, error) {
	m, err := s.authorize(ctx, a, sel.Legacy)
	if err != nil {
		return repositories.WorkspaceAlertListQuery{}, "", err
	}
	if sel.Limit < 1 || sel.Limit > 100 || sel.Namespace != "" && len(validation.IsDNS1123Label(sel.Namespace)) > 0 || sel.Legacy && (event || !sel.EnvironmentID.IsZero() || sel.Namespace != "" || !sel.RuleID.IsZero()) {
		return repositories.WorkspaceAlertListQuery{}, "", ErrWorkspaceAlertInvalid
	}
	if !sel.EnvironmentID.IsZero() {
		if !m.AccessScope.AllowsEnvironment(sel.EnvironmentID) {
			return repositories.WorkspaceAlertListQuery{}, "", models.ErrWorkspaceAlertNotFound
		}
		if err = s.environment(ctx, a.WorkspaceID(), sel.EnvironmentID); err != nil {
			return repositories.WorkspaceAlertListQuery{}, "", err
		}
	}
	if sel.Namespace != "" && (!sel.EnvironmentID.IsZero() && !m.AccessScope.AllowsNamespace(sel.EnvironmentID, sel.Namespace)) {
		return repositories.WorkspaceAlertListQuery{}, "", models.ErrWorkspaceAlertNotFound
	}
	q := repositories.WorkspaceAlertListQuery{WorkspaceID: a.WorkspaceID(), UserID: a.UserID(), EnvironmentID: sel.EnvironmentID, Namespace: sel.Namespace, RuleID: sel.RuleID, Scope: m.AccessScope, Limit: sel.Limit, Legacy: sel.Legacy}
	binding := importHash(struct {
		Workspace, User, Role        string
		Revision                     int64
		Scope                        *models.ResourceAccessScope
		Environment, Namespace, Rule string
		Event, Legacy                bool
		Limit                        int
	}{a.WorkspaceID().Hex(), a.UserID().Hex(), string(m.Role), m.AccessScopeRevision, m.AccessScope, sel.EnvironmentID.Hex(), sel.Namespace, sel.RuleID.Hex(), event, sel.Legacy, sel.Limit})
	q.Events = event
	if sel.Cursor != "" {
		raw, e := base64.RawURLEncoding.DecodeString(sel.Cursor)
		parts := strings.Split(string(raw), ":")
		count := 2
		if event {
			count = 3
		}
		if e != nil || len(parts) != count || parts[0] != binding {
			return q, "", ErrWorkspaceAlertInvalid
		}
		idText := parts[len(parts)-1]
		q.After, e = primitive.ObjectIDFromHex(idText)
		if e != nil || q.After.IsZero() || q.After.Hex() != idText {
			return q, "", ErrWorkspaceAlertInvalid
		}
		if event {
			millis, err := strconv.ParseInt(parts[1], 10, 64)
			if err != nil || millis <= 0 || millis > 253402300799999 || strconv.FormatInt(millis, 10) != parts[1] {
				return q, "", ErrWorkspaceAlertInvalid
			}
			q.AfterFiredAt = time.UnixMilli(millis).UTC()
		}
	}
	return q, binding, nil
}
func alertPage(length, limit int, id primitive.ObjectID, binding string) models.PageInfo {
	p := models.PageInfo{}
	if length > limit {
		next := base64.RawURLEncoding.EncodeToString([]byte(binding + ":" + id.Hex()))
		p.HasMore = true
		p.NextCursor = &next
	}
	return p
}
func (s *WorkspaceAlertService) List(ctx context.Context, a AlertAccess, sel WorkspaceAlertSelection) ([]models.WorkspaceAlertRule, models.PageInfo, error) {
	ctx, c := context.WithTimeout(ctx, repositories.WorkspaceAlertOperationTimeout)
	defer c()
	if err := s.available(); err != nil {
		return nil, models.PageInfo{}, err
	}
	q, b, err := s.listQuery(ctx, a, sel, false)
	if err != nil {
		return nil, models.PageInfo{}, err
	}
	rows, err := s.Jobs.ListRules(ctx, q)
	if err != nil {
		return nil, models.PageInfo{}, err
	}
	for _, r := range rows {
		if !s.validRule(r) || r.WorkspaceID != a.WorkspaceID() || !a.AllowsNamespace(r.EnvironmentID, r.Namespace) {
			return nil, models.PageInfo{}, models.ErrWorkspaceAlertUnavailable
		}
	}
	p := models.PageInfo{}
	if len(rows) > sel.Limit {
		p = alertPage(len(rows), sel.Limit, rows[sel.Limit-1].ID, b)
		rows = rows[:sel.Limit]
	}
	_, err = s.authorize(ctx, a, false)
	return rows, p, err
}
func (s *WorkspaceAlertService) Legacy(ctx context.Context, a AlertAccess, sel WorkspaceAlertSelection) ([]LegacyWorkspaceAlert, models.PageInfo, error) {
	ctx, c := context.WithTimeout(ctx, repositories.WorkspaceAlertOperationTimeout)
	defer c()
	sel.Legacy = true
	if err := s.available(); err != nil {
		return nil, models.PageInfo{}, err
	}
	q, b, err := s.listQuery(ctx, a, sel, false)
	if err != nil {
		return nil, models.PageInfo{}, err
	}
	rows, err := s.Jobs.ListRules(ctx, q)
	if err != nil {
		return nil, models.PageInfo{}, err
	}
	out := []LegacyWorkspaceAlert{}
	for _, r := range rows {
		if r.ID.IsZero() || r.UserID != a.UserID() || !r.WorkspaceID.IsZero() || r.Revision < 0 || r.Revision > 1<<53-2 {
			return nil, models.PageInfo{}, models.ErrWorkspaceAlertUnavailable
		}
		out = append(out, LegacyWorkspaceAlert{r.ID, r.UserID, r.Revision, r.CreatedAt, r.UpdatedAt})
	}
	p := models.PageInfo{}
	if len(out) > sel.Limit {
		p = alertPage(len(out), sel.Limit, out[sel.Limit-1].ID, b)
		out = out[:sel.Limit]
	}
	_, err = s.authorize(ctx, a, true)
	return out, p, err
}

func validAlertEvaluationReason(reason string) bool {
	switch reason {
	case "", "invalid_rule", "access_changed", "policy_busy", "source_unavailable", "observations_unavailable", "invalid_observation", "history_limit", "persistence_unavailable", "audit_unavailable":
		return true
	}
	return false
}
func validAlertDeliveryReason(reason string) bool {
	switch reason {
	case "", "rule_changed", "rule_unavailable", "access_changed", "policy_busy", "source_unavailable", "observations_unavailable", "condition_not_observed", "invalid_event", "channel_unavailable", "channel_revision_changed", "credentials_unavailable", "event_status_changed", "audit_unavailable", "transport_outcome_unknown", "attempt_outcome_unknown":
		return true
	}
	return false
}
