package services

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/utils/config"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/apimachinery/pkg/util/validation"
)

var ErrDirectClusterAuthorization = errors.New("current direct connection access required")
var ErrDirectClusterInvalid = errors.New("invalid direct connection request")

func WorkspaceDirectClustersAvailable() bool {
	mode, err := config.GetDeploymentMode()
	return err == nil && mode == config.DeploymentCommunity && config.GetEncryptionKey() != "" && DirectClusterTransportConfigured()
}

type DirectClusterMemberships interface {
	FindMembership(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error)
	AcquireInboxPolicy(context.Context, models.Membership, primitive.ObjectID) (time.Time, error)
	ReleaseBuildPublicationPolicy(context.Context, primitive.ObjectID, primitive.ObjectID) error
}
type DirectInventoryReader interface {
	Read(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, string, string, string, string) ([]models.ObservedResource, error)
}
type WorkspaceDirectClusterService struct {
	Store        *repositories.WorkspaceDirectClusterRepository
	Memberships  DirectClusterMemberships
	Environments ImportEnvironmentStore
	Cipher       CredentialCipher
	Decryptor    CredentialDecryptor
	Reader       DirectInventoryReader
	Enabled      func() bool
}

func (s *WorkspaceDirectClusterService) available() error {
	if s == nil || !s.Store.Ready() || s.Memberships == nil || s.Environments == nil || s.Cipher == nil || s.Decryptor == nil || s.Reader == nil || s.Enabled == nil || !s.Enabled() {
		return models.ErrDirectClusterUnavailable
	}
	return nil
}
func (s *WorkspaceDirectClusterService) authorize(ctx context.Context, a ImportAccess, manage bool) (models.Membership, error) {
	if a == nil || a.WorkspaceID().IsZero() || a.UserID().IsZero() {
		return models.Membership{}, ErrDirectClusterAuthorization
	}
	m, found, err := s.Memberships.FindMembership(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return m, err
	}
	if !found || m.ID.IsZero() || m.WorkspaceID != a.WorkspaceID() || m.UserID != a.UserID() || m.Status != models.MembershipStatusActive || !m.Role.IsValid() || m.AccessScope.Validate() != nil || m.Role != a.Role() || m.AccessScopeRevision != a.AccessScopeRevision() || manage && (!m.Role.CanManageMembers() || m.AccessScope != nil || a.Restricted()) {
		return m, ErrDirectClusterAuthorization
	}
	return m, nil
}

// AcquireInboxPolicy is the existing exact-current-membership fence honored by
// all membership writes. Its name grants no inbox rights here; this protects
// only a bounded direct operation and permits an authorized viewer to read.
func (s *WorkspaceDirectClusterService) begin(ctx context.Context, a ImportAccess, manage bool) (context.Context, models.Membership, func(error), error) {
	if err := s.available(); err != nil {
		return ctx, models.Membership{}, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	m, err := s.authorize(ctx, a, manage)
	if err != nil {
		cancel()
		return ctx, m, nil, err
	}
	claim := primitive.NewObjectID()
	_, err = s.Memberships.AcquireInboxPolicy(ctx, m, claim)
	if err != nil {
		cancel()
		return ctx, m, nil, models.ErrDirectClusterConflict
	}
	return ctx, m, func(outcome error) {
		defer cancel()
		// An uncertain DB result keeps its lease until Mongo-time expiry.
		if ctx.Err() != nil || !directDefinitive(outcome) {
			return
		}
		clean, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		_ = s.Memberships.ReleaseBuildPublicationPolicy(clean, a.WorkspaceID(), claim)
	}, nil
}
func directDefinitive(err error) bool {
	return err == nil || errors.Is(err, ErrDirectClusterAuthorization) || errors.Is(err, ErrDirectClusterInvalid) || errors.Is(err, models.ErrDirectClusterConflict) || errors.Is(err, models.ErrDirectClusterLimit) || errors.Is(err, models.ErrDirectClusterNotFound) || errors.Is(err, models.ErrDirectClusterUnavailable) || errors.Is(err, ErrDirectClusterTransportInvalid) || errors.Is(err, ErrDirectClusterTransportUnavailable) || errors.Is(err, ErrDirectClusterOriginDenied)
}
func validDirectDate(at time.Time) bool {
	return at.UnixMilli() > 0 && at.UnixMilli() <= 253402300799999
}
func validDirectName(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && len(name) <= 120 && utf8.ValidString(name) && !strings.ContainsAny(name, "\x00\r\n\t")
}
func validDirectReceipt(r models.DirectClusterReceipt, revision int64) bool {
	return len(r.Key) == 64 && buildCommit.MatchString(r.Key) && len(r.Digest) == 64 && buildCommit.MatchString(r.Digest) && !r.ActorID.IsZero() && r.Revision >= 1 && r.Revision <= revision && (r.Operation == "create" || r.Operation == "migrate" || r.Operation == "update" || r.Operation == "rotate" || r.Operation == "revoke" || r.Operation == "archive")
}
func validDirectRow(row models.WorkspaceDirectCluster) bool {
	if row.ID.IsZero() || row.WorkspaceID.IsZero() || row.EnvironmentID.IsZero() || row.CreatedBy.IsZero() || row.SchemaVersion != 1 || len(validation.IsDNS1123Label(row.Namespace)) != 0 || !validDirectName(row.Name) || row.Revision < 1 || row.Revision > models.DirectClusterReceiptLimit || len(row.Receipts) != int(row.Revision) || !validDirectDate(row.CreatedAt) || !validDirectDate(row.UpdatedAt) || row.UpdatedAt.Before(row.CreatedAt) || (row.RevokedAt == nil && row.EncryptedConfig == "") || (row.RevokedAt != nil && (row.EncryptedConfig != "" || !validDirectDate(*row.RevokedAt) || !row.RevokedAt.Equal(row.UpdatedAt))) {
		return false
	}
	seen := map[string]bool{}
	for i, r := range row.Receipts {
		if !validDirectReceipt(r, row.Revision) || seen[r.Key] || r.Revision != int64(i+1) {
			return false
		}
		if i == 0 && ((r.Operation != "create" && r.Operation != "migrate") || r.ActorID != row.CreatedBy) {
			return false
		}
		if i > 0 && r.Operation != "update" && r.Operation != "rotate" && r.Operation != "revoke" {
			return false
		}
		if r.Operation == "revoke" && (i != len(row.Receipts)-1 || row.RevokedAt == nil) {
			return false
		}
		seen[r.Key] = true
	}
	last := row.Receipts[len(row.Receipts)-1]
	if _, err := directClusterOrigin(row.Origin); err != nil {
		return false
	}
	return (row.RevokedAt == nil && last.Operation != "revoke") || (row.RevokedAt != nil && last.Operation == "revoke")
}
func directDTO(row models.WorkspaceDirectCluster) models.DirectClusterResponse {
	status := "active"
	if row.RevokedAt != nil {
		status = "revoked"
	}
	return models.DirectClusterResponse{ID: row.ID.Hex(), WorkspaceID: row.WorkspaceID.Hex(), EnvironmentID: row.EnvironmentID.Hex(), Namespace: row.Namespace, Name: row.Name, Origin: row.Origin, Revision: row.Revision, Status: status, CredentialsConfigured: row.RevokedAt == nil, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, RevokedAt: row.RevokedAt}
}
func directBinding(row models.WorkspaceDirectCluster) string {
	return "direct:v1:" + row.ID.Hex() + ":" + row.WorkspaceID.Hex() + ":" + row.EnvironmentID.Hex() + ":" + row.CreatedBy.Hex() + ":" + row.Namespace + ":" + row.Origin + ":" + strconv.FormatInt(row.Revision, 10)
}
func (s *WorkspaceDirectClusterService) seal(row models.WorkspaceDirectCluster, c models.DirectClusterCredentials) (string, error) {
	value, err := s.Cipher.Encrypt(map[string]string{"binding": directBinding(row), "token": c.Token, "caData": c.CAData})
	if err != nil || value == "" {
		return "", models.ErrDirectClusterUnavailable
	}
	return value, nil
}
func (s *WorkspaceDirectClusterService) open(row models.WorkspaceDirectCluster) (models.DirectClusterCredentials, error) {
	v, err := s.Decryptor.Decrypt(row.EncryptedConfig)
	if err != nil || len(v) != 3 || v["binding"] != directBinding(row) || v["token"] == "" || v["caData"] == "" {
		return models.DirectClusterCredentials{}, models.ErrDirectClusterUnavailable
	}
	return models.DirectClusterCredentials{Token: v["token"], CAData: v["caData"]}, nil
}
func directOperation(key string, a ImportAccess, operation string, id primitive.ObjectID, expected int64, payload any) (models.DirectClusterReceipt, error) {
	parsed, err := uuid.Parse(key)
	if err != nil || parsed.String() != key {
		return models.DirectClusterReceipt{}, ErrDirectClusterInvalid
	}
	return models.DirectClusterReceipt{Key: importHash(key), Digest: importHash(struct {
		Workspace, Actor, Operation, ID string
		Expected                        int64
		Payload                         any
	}{a.WorkspaceID().Hex(), a.UserID().Hex(), operation, id.Hex(), expected, payload}), ActorID: a.UserID(), Operation: operation}, nil
}
func directReplay(row models.WorkspaceDirectCluster, r models.DirectClusterReceipt) (bool, error) {
	for _, old := range row.Receipts {
		if old.Key == r.Key {
			if old.ActorID == r.ActorID && old.Operation == r.Operation && old.Digest == r.Digest {
				return true, nil
			}
			return false, models.ErrDirectClusterConflict
		}
	}
	return false, nil
}
func (s *WorkspaceDirectClusterService) permitted(ctx context.Context, a ImportAccess, m models.Membership, row models.WorkspaceDirectCluster) error {
	if row.WorkspaceID != a.WorkspaceID() || !a.AllowsNamespace(row.EnvironmentID, row.Namespace) || !m.AccessScope.AllowsNamespace(row.EnvironmentID, row.Namespace) {
		return models.ErrDirectClusterNotFound
	}
	if !validDirectRow(row) {
		return models.ErrDirectClusterUnavailable
	}
	env, err := s.Environments.GetEnvironment(ctx, row.WorkspaceID, row.EnvironmentID)
	if errors.Is(err, repositories.ErrEnvironmentNotFound) {
		return models.ErrDirectClusterNotFound
	}
	if err != nil {
		return err
	}
	if env == nil || env.ID != row.EnvironmentID || env.WorkspaceID != row.WorkspaceID {
		return models.ErrDirectClusterNotFound
	}
	return nil
}
func (s *WorkspaceDirectClusterService) List(ctx context.Context, a ImportAccess) (out []models.DirectClusterResponse, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return nil, err
	}
	defer func() { finish(outcome) }()
	rows, err := s.Store.ListScoped(ctx, a.WorkspaceID(), m.AccessScope)
	if err != nil {
		return nil, err
	}
	out = []models.DirectClusterResponse{}
	for _, row := range rows {
		if !a.AllowsNamespace(row.EnvironmentID, row.Namespace) || !m.AccessScope.AllowsNamespace(row.EnvironmentID, row.Namespace) {
			continue
		}
		if err = s.permitted(ctx, a, m, row); err != nil {
			return nil, err
		}
		out = append(out, directDTO(row))
	}
	_, err = s.authorize(ctx, a, false)
	return out, err
}
func (s *WorkspaceDirectClusterService) Get(ctx context.Context, a ImportAccess, id primitive.ObjectID) (out models.DirectClusterResponse, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return out, err
	}
	defer func() { finish(outcome) }()
	row, err := s.Store.FindScoped(ctx, a.WorkspaceID(), id, m.AccessScope)
	if err != nil {
		return out, err
	}
	if err = s.permitted(ctx, a, m, row); err != nil {
		return out, err
	}
	_, err = s.authorize(ctx, a, false)
	return directDTO(row), err
}
func (s *WorkspaceDirectClusterService) Create(ctx context.Context, a ImportAccess, req models.CreateDirectClusterRequest, key string, legacy primitive.ObjectID) (out models.DirectClusterResponse, replayed bool, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return out, false, err
	}
	defer func() { finish(outcome) }()
	e, err := primitive.ObjectIDFromHex(req.EnvironmentID)
	if err != nil || e.IsZero() || e.Hex() != req.EnvironmentID || !validDirectName(req.Name) || len(validation.IsDNS1123Label(req.Namespace)) != 0 || !a.AllowsNamespace(e, req.Namespace) || !m.AccessScope.AllowsNamespace(e, req.Namespace) {
		return out, false, ErrDirectClusterInvalid
	}
	operation := "create"
	id := legacy
	if id.IsZero() {
		digest := sha256.Sum256([]byte(a.WorkspaceID().Hex() + ":" + a.UserID().Hex() + ":" + key))
		copy(id[:], digest[:12])
	} else {
		operation = "migrate"
	}
	r, err := directOperation(key, a, operation, id, 0, req)
	if err != nil {
		return out, false, err
	}
	old, err := s.Store.Find(ctx, a.WorkspaceID(), id)
	if err == nil {
		if !validDirectRow(old) {
			return out, false, models.ErrDirectClusterUnavailable
		}
		replay, er := directReplay(old, r)
		if er != nil || !replay {
			if er == nil {
				er = models.ErrDirectClusterConflict
			}
			return out, false, er
		}
		return directDTO(old), true, nil
	}
	if !errors.Is(err, models.ErrDirectClusterNotFound) {
		return out, false, err
	}
	origin, err := ValidateDirectClusterCredentials(req.Origin, req.Credentials.Token, req.Credentials.CAData)
	if err != nil {
		return out, false, err
	}
	if origin != req.Origin {
		return out, false, ErrDirectClusterInvalid
	}
	env, err := s.Environments.GetEnvironment(ctx, a.WorkspaceID(), e)
	if err != nil {
		return out, false, err
	}
	if env == nil || env.WorkspaceID != a.WorkspaceID() || env.ID != e {
		return out, false, models.ErrDirectClusterNotFound
	}
	rows, err := s.Store.List(ctx, a.WorkspaceID())
	if err != nil {
		return out, false, err
	}
	for _, existing := range rows {
		if !validDirectRow(existing) {
			return out, false, models.ErrDirectClusterUnavailable
		}
	}
	if len(rows) >= models.DirectClusterLifetimeLimit {
		return out, false, models.ErrDirectClusterLimit
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	r.Revision = 1
	row := models.WorkspaceDirectCluster{ID: id, WorkspaceID: a.WorkspaceID(), EnvironmentID: e, CreatedBy: a.UserID(), SchemaVersion: 1, Namespace: req.Namespace, Name: req.Name, Origin: origin, Revision: 1, CreatedAt: now, UpdatedAt: now, Receipts: []models.DirectClusterReceipt{r}}
	row.EncryptedConfig, err = s.seal(row, req.Credentials)
	if err != nil {
		return out, false, err
	}
	if operation == "migrate" {
		old, er := s.Store.OriginalLegacy(ctx, "clusters", a.UserID(), id)
		if er != nil {
			return out, false, er
		}
		if !validDirectLegacy(old) || old.Revision != 0 || old.ArchivedAt != nil || old.Receipt != nil {
			return out, false, models.ErrDirectClusterConflict
		}
		err = s.Store.Migrate(ctx, old, row)
	} else {
		err = s.Store.Insert(ctx, row)
	}
	if err != nil {
		return out, false, err
	}
	return directDTO(row), false, err
}
func (s *WorkspaceDirectClusterService) Mutate(ctx context.Context, a ImportAccess, id primitive.ObjectID, operation, key string, expected int64, name string, creds models.DirectClusterCredentials) (out models.DirectClusterResponse, replayed bool, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return out, false, err
	}
	defer func() { finish(outcome) }()
	if operation != "update" && operation != "rotate" && operation != "revoke" {
		return out, false, ErrDirectClusterInvalid
	}
	payload := any(nil)
	if operation == "update" {
		payload = name
	}
	if operation == "rotate" {
		payload = creds
	}
	r, err := directOperation(key, a, operation, id, expected, payload)
	if err != nil {
		return out, false, err
	}
	row, err := s.Store.FindScoped(ctx, a.WorkspaceID(), id, m.AccessScope)
	if err != nil {
		return out, false, err
	}
	if err = s.permitted(ctx, a, m, row); err != nil {
		return out, false, err
	}
	replay, err := directReplay(row, r)
	if err != nil || replay {
		return directDTO(row), replay, err
	}
	if row.RevokedAt != nil || row.Revision != expected {
		return out, false, models.ErrDirectClusterConflict
	}
	if len(row.Receipts) >= models.DirectClusterReceiptLimit || operation != "revoke" && len(row.Receipts) >= models.DirectClusterReceiptLimit-1 {
		return out, false, models.ErrDirectClusterLimit
	}
	if operation == "update" && !validDirectName(name) {
		return out, false, ErrDirectClusterInvalid
	}
	if operation == "rotate" {
		if _, err = ValidateDirectClusterCredentials(row.Origin, creds.Token, creds.CAData); err != nil {
			return out, false, err
		}
	}
	token := uuid.NewString()
	row, err = s.Store.Claim(ctx, row.WorkspaceID, row.ID, row.Revision, token)
	if err != nil {
		return out, false, err
	}
	defer func() {
		if ctx.Err() == nil && directDefinitive(outcome) {
			clean, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = s.Store.Release(clean, row.WorkspaceID, row.ID, token)
		}
	}()
	if err = s.permitted(ctx, a, m, row); err != nil {
		return out, false, err
	}
	next := row
	next.Revision++
	next.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	r.Revision = next.Revision
	next.Receipts = append(append([]models.DirectClusterReceipt{}, row.Receipts...), r)
	if operation == "revoke" {
		next.EncryptedConfig = ""
		next.RevokedAt = &next.UpdatedAt
	} else {
		if operation == "update" {
			next.Name = name
			if _, err = ValidateDirectClusterOrigin(row.Origin); err != nil {
				return out, false, err
			}
			creds, err = s.open(row)
			if err != nil {
				return out, false, err
			}
		}
		next.EncryptedConfig, err = s.seal(next, creds)
		if err != nil {
			return out, false, err
		}
	}
	if _, err = s.authorize(ctx, a, true); err != nil {
		return out, false, err
	}
	if err = s.Store.Swap(ctx, row, next, token); err != nil {
		return out, false, err
	}
	return directDTO(next), false, nil
}
func (s *WorkspaceDirectClusterService) Resources(ctx context.Context, a ImportAccess, id primitive.ObjectID) (out models.DirectClusterInventory, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return out, err
	}
	defer func() { finish(outcome) }()
	row, err := s.Store.FindScoped(ctx, a.WorkspaceID(), id, m.AccessScope)
	if err != nil {
		return out, err
	}
	if err = s.permitted(ctx, a, m, row); err != nil {
		return out, err
	}
	if row.RevokedAt != nil {
		return out, models.ErrDirectClusterNotFound
	}
	token := uuid.NewString()
	row, err = s.Store.Claim(ctx, row.WorkspaceID, row.ID, row.Revision, token)
	if err != nil {
		return out, err
	}
	defer func() {
		if ctx.Err() == nil && directDefinitive(outcome) {
			clean, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = s.Store.Release(clean, row.WorkspaceID, row.ID, token)
		}
	}()
	if _, err = s.authorize(ctx, a, false); err != nil {
		return out, err
	}
	if err = s.permitted(ctx, a, m, row); err != nil {
		return out, err
	}
	if err = s.Store.Owns(ctx, row, token); err != nil {
		return out, err
	}
	if _, err = ValidateDirectClusterOrigin(row.Origin); err != nil {
		return out, err
	}
	creds, err := s.open(row)
	if err != nil {
		return out, err
	}
	items, err := s.Reader.Read(ctx, row.WorkspaceID, row.EnvironmentID, row.ID, row.Namespace, row.Origin, creds.Token, creds.CAData)
	if err != nil {
		return out, err
	}
	if err = s.Store.Owns(ctx, row, token); err != nil {
		return out, err
	}
	if _, err = s.authorize(ctx, a, false); err != nil {
		return out, err
	}
	if err = s.permitted(ctx, a, m, row); err != nil {
		return out, err
	}
	if _, err = ValidateDirectClusterOrigin(row.Origin); err != nil {
		return out, err
	}
	return models.DirectClusterInventory{Cluster: directDTO(row), ObservedAt: time.Now().UTC().Truncate(time.Millisecond), Items: items}, nil
}
func validDirectLegacy(row models.LegacyDirectMetadata) bool {
	return !row.ID.IsZero() && !row.UserID.IsZero() && validDirectDate(row.CreatedAt) && validDirectDate(row.UpdatedAt) && !row.UpdatedAt.Before(row.CreatedAt) && row.Revision >= 0 && row.Revision <= 1 && (row.ArchivedAt == nil || validDirectDate(*row.ArchivedAt) && row.ArchivedAt.Equal(row.UpdatedAt))
}
func (s *WorkspaceDirectClusterService) Legacy(ctx context.Context, a ImportAccess, kind string, limit int, cursor string) (rows []models.LegacyDirectMetadata, page models.PageInfo, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return nil, page, err
	}
	defer func() { finish(outcome) }()
	if m.AccessScope != nil || a.Restricted() {
		return nil, page, ErrDirectClusterAuthorization
	}
	if (kind != "clusters" && kind != "resources") || limit < 1 || limit > 100 || len(cursor) > 192 {
		return nil, page, ErrDirectClusterInvalid
	}
	binding := importHash(struct {
		W, U, Kind, Role string
		Revision         int64
		Limit            int
	}{a.WorkspaceID().Hex(), a.UserID().Hex(), kind, string(a.Role()), a.AccessScopeRevision(), limit})
	var after primitive.ObjectID
	if cursor != "" {
		raw, er := base64.RawURLEncoding.DecodeString(cursor)
		parts := strings.Split(string(raw), ":")
		if er != nil || len(parts) != 2 || parts[0] != binding {
			return nil, page, ErrDirectClusterInvalid
		}
		after, er = primitive.ObjectIDFromHex(parts[1])
		if er != nil || after.IsZero() || after.Hex() != parts[1] {
			return nil, page, ErrDirectClusterInvalid
		}
	}
	rows, err = s.Store.Legacy(ctx, kind, a.UserID(), after, limit)
	if err != nil {
		return nil, page, err
	}
	for _, row := range rows {
		if !validDirectLegacy(row) || row.UserID != a.UserID() || row.Revision != 0 || row.ArchivedAt != nil || row.Receipt != nil {
			return nil, page, models.ErrDirectClusterUnavailable
		}
	}
	if len(rows) > limit {
		next := base64.RawURLEncoding.EncodeToString([]byte(binding + ":" + rows[limit-1].ID.Hex()))
		page = models.PageInfo{HasMore: true, NextCursor: &next}
		rows = rows[:limit]
	}
	return rows, page, nil
}
func (s *WorkspaceDirectClusterService) ArchiveLegacy(ctx context.Context, a ImportAccess, kind string, id primitive.ObjectID, key string, expected int64) (out models.LegacyDirectMetadata, replayed bool, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return out, false, err
	}
	defer func() { finish(outcome) }()
	if m.AccessScope != nil || a.Restricted() {
		return out, false, ErrDirectClusterAuthorization
	}
	if (kind != "clusters" && kind != "resources") || id.IsZero() || expected != 0 {
		return out, false, ErrDirectClusterInvalid
	}
	r, err := directOperation(key, a, "archive", id, expected, kind)
	if err != nil {
		return out, false, err
	}
	row, err := s.Store.OriginalLegacy(ctx, kind, a.UserID(), id)
	if err != nil {
		return out, false, err
	}
	if !validDirectLegacy(row) || row.UserID != a.UserID() {
		return out, false, models.ErrDirectClusterUnavailable
	}
	if row.Receipt != nil {
		old := row.Receipt
		if old.WorkspaceID != a.WorkspaceID() || old.ActorID != r.ActorID || old.Key != r.Key || old.Digest != r.Digest || old.Operation != "archive" || old.Revision != 1 || row.Revision != 1 || row.ArchivedAt == nil {
			return out, false, models.ErrDirectClusterConflict
		}
		return row, true, nil
	}
	if row.Revision != 0 || row.ArchivedAt != nil {
		return out, false, models.ErrDirectClusterConflict
	}
	r.Revision = 1
	row, err = s.Store.ArchiveLegacy(ctx, kind, row, models.LegacyDirectReceipt{WorkspaceID: a.WorkspaceID(), DirectClusterReceipt: r}, time.Now().UTC().Truncate(time.Millisecond))
	if err != nil {
		return out, false, err
	}
	return row, false, nil
}
