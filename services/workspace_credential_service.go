package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/utils/config"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const CredentialRegistry = "registry"
const CredentialNotification = "notification"

var ErrCredentialAuthorization = errors.New("current unrestricted credential authority required")
var ErrCredentialInvalid = errors.New("invalid credential request")
var ErrCredentialConflict = errors.New("credential changed")
var ErrCredentialBusy = errors.New("credential policy busy")
var ErrCredentialLimit = errors.New("permanent credential quota reached")
var ErrCredentialQuarantined = errors.New("credential requires operator reconciliation")
var ErrCredentialUnavailable = repositories.ErrWorkspaceCredentialUnavailable

var initializedCredentialDatabases sync.Map

// SetupRouter invokes this explicit upgrade before constructing new management
// handlers. A failed upgrade leaves this database unavailable to that family.
func InitializeWorkspaceCredentialManagement(ctx context.Context) error {
	db := database.GetDB()
	if db == nil {
		return ErrCredentialUnavailable
	}
	initializedCredentialDatabases.Delete(db)
	if err := repositories.EnsureWorkspaceCredentialIndexes(ctx, db); err != nil {
		return err
	}
	initializedCredentialDatabases.Store(db, true)
	return nil
}

type WorkspaceCredentialService struct {
	Collection  *mongo.Collection
	Memberships DirectClusterMemberships
	Cipher      CredentialCipher
	Decryptor   CredentialDecryptor
	Kind        string
	// Tests may substitute only the already validated finite outbound operation.
	ProbeRegistry func(context.Context, models.WorkspaceRegistry, map[string]string) error
	SendChannel   func(context.Context, *models.NotificationChannel, *models.AlertEvent) error
}

func NewWorkspaceCredentialService(kind string) *WorkspaceCredentialService {
	s := &WorkspaceCredentialService{Kind: kind, ProbeRegistry: probeWorkspaceRegistry, SendChannel: (&AlertService{}).dispatchToChannel}
	if _, ready := initializedCredentialDatabases.Load(database.GetDB()); ready {
		name := "registries"
		if kind == CredentialNotification {
			name = "notification_channels"
		}
		s.Collection = database.GetDB().Collection(name)
		s.Memberships = repositories.NewWorkspaceRepository()
	}
	s.Cipher = UnconfiguredCredentialCipher{}
	if key := config.GetEncryptionKey(); key != "" {
		digest := sha256.Sum256([]byte(key))
		s.Cipher, _ = NewAESCredentialCipher(digest[:])
	}
	s.Decryptor, _ = s.Cipher.(CredentialDecryptor)
	return s
}

func (s *WorkspaceCredentialService) membership(ctx context.Context, a ImportAccess, manage bool) (models.Membership, error) {
	if s == nil || s.Collection == nil || s.Memberships == nil || s.Kind != CredentialRegistry && s.Kind != CredentialNotification {
		return models.Membership{}, ErrCredentialUnavailable
	}
	if a == nil || a.WorkspaceID().IsZero() || a.UserID().IsZero() {
		return models.Membership{}, ErrCredentialAuthorization
	}
	m, found, err := s.Memberships.FindMembership(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return m, err
	}
	if !found || m.ID.IsZero() || m.WorkspaceID != a.WorkspaceID() || m.UserID != a.UserID() || m.Status != models.MembershipStatusActive || !m.Role.IsValid() || m.Role != a.Role() || m.AccessScopeRevision != a.AccessScopeRevision() || m.AccessScope != nil || a.Restricted() || manage && !m.Role.CanManageMembers() {
		return m, ErrCredentialAuthorization
	}
	if identity, ok := a.(interface{ MembershipID() primitive.ObjectID }); ok && identity.MembershipID() != m.ID {
		return m, ErrCredentialAuthorization
	}
	return m, nil
}

func credentialDefinitive(err error) bool {
	return err == nil || errors.Is(err, mongo.ErrNoDocuments) || errors.Is(err, ErrCredentialAuthorization) || errors.Is(err, ErrCredentialInvalid) || errors.Is(err, ErrCredentialConflict) || errors.Is(err, ErrCredentialBusy) || errors.Is(err, ErrCredentialLimit) || errors.Is(err, ErrCredentialQuarantined) || errors.Is(err, ErrCredentialUnavailable) || errors.Is(err, ErrRegistryInvalid) || errors.Is(err, ErrChannelInvalid) || errors.Is(err, ErrRegistryEncryption) || errors.Is(err, ErrChannelEncryption)
}

func (s *WorkspaceCredentialService) begin(ctx context.Context, a ImportAccess, manage bool) (context.Context, models.Membership, func(error), error) {
	operation, cancel := context.WithTimeout(ctx, 15*time.Second)
	m, err := s.membership(operation, a, manage)
	if err != nil {
		cancel()
		return operation, m, nil, err
	}
	claim := primitive.NewObjectID()
	if _, err = s.Memberships.AcquireInboxPolicy(operation, m, claim); err != nil {
		cancel()
		return operation, m, nil, ErrCredentialBusy
	}
	return operation, m, func(outcome error) {
		defer cancel()
		if operation.Err() != nil || !credentialDefinitive(outcome) {
			return
		}
		cleanup, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		_ = s.Memberships.ReleaseBuildPublicationPolicy(cleanup, a.WorkspaceID(), claim)
	}, nil
}

func credentialOwner(row models.WorkspaceCredentialDocument, kind string) primitive.ObjectID {
	if kind == CredentialRegistry {
		return row.CreatedBy
	}
	return row.UserID
}

func credentialBinding(row models.WorkspaceCredentialDocument, kind string) string {
	base := "notification:v1:" + row.ID.Hex() + ":" + row.UserID.Hex() + ":" + row.WorkspaceID.Hex() + ":" + string(row.Type)
	if kind == CredentialRegistry {
		base = "registry:v1:" + row.ID.Hex() + ":" + row.CreatedBy.Hex() + ":" + row.WorkspaceID.Hex() + ":" + string(row.RegistryType) + ":" + row.RegistryURL
	}
	return base + ":credential-v2:" + strconv.FormatInt(row.CredentialRevision, 10)
}

func (s *WorkspaceCredentialService) metadata(row models.WorkspaceCredentialDocument) any {
	configured := row.RevokedAt == nil && row.EncryptedConfig != ""
	if s.Kind == CredentialRegistry {
		out := models.RegistryCredentialResponse{ID: row.ID.Hex(), WorkspaceID: row.WorkspaceID.Hex(), SchemaVersion: 2, Name: row.Name, RegistryType: row.RegistryType, RegistryURL: row.RegistryURL, Status: row.Status, Revision: row.Revision, CredentialsConfigured: configured, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, RevokedAt: row.RevokedAt}
		if !row.LastCheck.IsZero() {
			at := row.LastCheck
			out.LastCheck = &at
		}
		return out
	}
	return models.NotificationDestinationResponse{ID: row.ID.Hex(), WorkspaceID: row.WorkspaceID.Hex(), SchemaVersion: 2, Name: row.Name, Type: row.Type, Enabled: row.Enabled, Revision: row.Revision, CredentialsConfigured: configured, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, RevokedAt: row.RevokedAt}
}

func (s *WorkspaceCredentialService) result(row models.WorkspaceCredentialDocument, attempt *models.CredentialAttempt) map[string]any {
	key := "registry"
	if s.Kind == CredentialNotification {
		key = "channel"
	}
	out := map[string]any{key: s.metadata(row)}
	if attempt != nil {
		out["attempt"] = *attempt
	}
	return out
}

func credentialRequest(a ImportAccess, key, operation string, id primitive.ObjectID, revision int64, payload any) (models.WorkspaceCredentialReceipt, string, error) {
	parsed, err := uuid.Parse(key)
	if err != nil || parsed == uuid.Nil || parsed.String() != key || revision < 0 || revision >= 1<<53-1 {
		return models.WorkspaceCredentialReceipt{}, "", ErrCredentialInvalid
	}
	digest := importHash(struct {
		Workspace, Actor, Operation, ID string
		Revision                        int64
		Payload                         any
	}{a.WorkspaceID().Hex(), a.UserID().Hex(), operation, id.Hex(), revision, payload})
	return models.WorkspaceCredentialReceipt{Key: importHash(key), ActorID: a.UserID(), Operation: operation, ExpectedRevision: revision, Revision: revision + 1}, digest, nil
}

func credentialReceiptBinding(row models.WorkspaceCredentialDocument, kind string, receipt models.WorkspaceCredentialReceipt) string {
	return fmt.Sprintf("credential-receipt:v2:%s:%s:%s:%s:%s:%s:%d:%d", kind, row.ID.Hex(), row.WorkspaceID.Hex(), receipt.ActorID.Hex(), receipt.Key, receipt.Operation, receipt.ExpectedRevision, receipt.Revision)
}

func (s *WorkspaceCredentialService) sealReceipt(row models.WorkspaceCredentialDocument, receipt *models.WorkspaceCredentialReceipt, digest string, result map[string]any) error {
	if s.Cipher == nil || s.Decryptor == nil {
		return ErrCredentialUnavailable
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > 8192 {
		return ErrCredentialUnavailable
	}
	receipt.EncryptedResult, err = s.Cipher.Encrypt(map[string]string{"binding": credentialReceiptBinding(row, s.Kind, *receipt), "digest": digest, "response": string(encoded)})
	if err != nil || receipt.EncryptedResult == "" {
		return ErrCredentialUnavailable
	}
	return nil
}

func (s *WorkspaceCredentialService) receipt(row models.WorkspaceCredentialDocument, r models.WorkspaceCredentialReceipt) (string, map[string]any, error) {
	if s.Decryptor == nil || len(r.EncryptedResult) == 0 || len(r.EncryptedResult) > 16<<10 {
		return "", nil, ErrCredentialUnavailable
	}
	values, err := s.Decryptor.Decrypt(r.EncryptedResult)
	if err != nil || values["binding"] != credentialReceiptBinding(row, s.Kind, r) || len(values["digest"]) != 64 {
		return "", nil, ErrCredentialUnavailable
	}
	var response map[string]any
	if json.Unmarshal([]byte(values["response"]), &response) != nil {
		return "", nil, ErrCredentialUnavailable
	}
	key := "registry"
	if s.Kind == CredentialNotification {
		key = "channel"
	}
	metadata, ok := response[key].(map[string]any)
	if !ok || metadata["id"] != row.ID.Hex() || metadata["workspaceId"] != row.WorkspaceID.Hex() || metadata["revision"] != float64(r.Revision) || metadata["schemaVersion"] != float64(2) {
		return "", nil, ErrCredentialUnavailable
	}
	// The encrypted snapshot has a closed positive metadata shape too. A damaged
	// receipt must never become an alternate response channel for secret values.
	allowed := map[string]bool{"id": true, "workspaceId": true, "schemaVersion": true, "name": true, "revision": true, "credentialsConfigured": true, "requiresCredentialReplacement": true, "createdAt": true, "updatedAt": true, "revokedAt": true}
	if s.Kind == CredentialRegistry {
		for _, field := range []string{"registryType", "registryUrl", "status", "isDefault", "lastCheck"} {
			allowed[field] = true
		}
	} else {
		allowed["type"], allowed["enabled"] = true, true
	}
	for field := range metadata {
		if !allowed[field] {
			return "", nil, ErrCredentialUnavailable
		}
	}
	if len(response) != 1 && !(len(response) == 2 && r.Operation == "test") {
		return "", nil, ErrCredentialUnavailable
	}
	if r.Operation == "test" {
		attempt, ok := response["attempt"].(map[string]any)
		if !ok || len(attempt) != 2 || attempt["status"] != "succeeded" && attempt["status"] != "failed" && attempt["status"] != "unknown" {
			return "", nil, ErrCredentialUnavailable
		}
		code, ok := attempt["code"].(string)
		if !ok || code != "credential_attempt_"+map[string]string{"succeeded": "succeeded", "failed": "failed", "unknown": "unknown"}[attempt["status"].(string)] {
			return "", nil, ErrCredentialUnavailable
		}
	}
	return values["digest"], response, nil
}

func (s *WorkspaceCredentialService) validate(row models.WorkspaceCredentialDocument) error {
	if row.BaseRevision > (1<<53-1)-models.WorkspaceCredentialReceiptLimit {
		return ErrCredentialUnavailable
	}
	if row.ID.IsZero() || row.WorkspaceID.IsZero() || credentialOwner(row, s.Kind).IsZero() || row.SchemaVersion != 2 || row.BaseRevision < 0 || row.Revision < 1 || row.Revision >= 1<<53 || row.CredentialRevision < row.BaseRevision+1 || row.CredentialRevision > row.Revision || row.Revision != row.BaseRevision+int64(len(row.Receipts)) || len(row.Receipts) < 1 || len(row.Receipts) > models.WorkspaceCredentialReceiptLimit || row.Name != strings.TrimSpace(row.Name) || row.Name == "" || len(row.Name) > 120 || !utf8.ValidString(row.Name) || strings.ContainsAny(row.Name, "\x00\r\n") || !validDirectDate(row.CreatedAt) || !validDirectDate(row.UpdatedAt) || row.UpdatedAt.Before(row.CreatedAt) || row.IsDefault {
		return ErrCredentialUnavailable
	}
	if row.RevokedAt == nil && (row.EncryptedConfig == "" || len(row.EncryptedConfig) > 64<<10) || row.RevokedAt != nil && (row.EncryptedConfig != "" || !row.RevokedAt.Equal(row.UpdatedAt)) {
		return ErrCredentialUnavailable
	}
	if s.Kind == CredentialRegistry {
		if !row.UserID.IsZero() || row.Type != "" || row.Enabled {
			return ErrCredentialUnavailable
		}
		if row.RegistryType != models.RegistryTypeDockerHub && row.RegistryType != models.RegistryTypeGHCR && row.RegistryType != models.RegistryTypeCustom {
			return ErrCredentialUnavailable
		}
		if safeLegacyRegistryOrigin(row.RegistryType, row.RegistryURL) != row.RegistryURL {
			return ErrCredentialUnavailable
		}
		if row.RegistryType == models.RegistryTypeCustom {
			if _, _, err := registryOriginPolicy(row.RegistryURL); err != nil {
				return ErrCredentialUnavailable
			}
		}
		if row.Status != models.RegistryStatusUnknown && row.Status != models.RegistryStatusConnected && row.Status != models.RegistryStatusError && row.Status != models.RegistryStatusDisconnected {
			return ErrCredentialUnavailable
		}
	} else {
		if !row.CreatedBy.IsZero() || row.RegistryType != "" || row.RegistryURL != "" || row.Status != "" || validateChannel(NotificationChannelRequest{Name: row.Name, Type: row.Type}) != nil || row.RevokedAt != nil && row.Enabled {
			return ErrCredentialUnavailable
		}
	}
	seen := map[string]bool{}
	for index, r := range row.Receipts {
		if len(r.Key) != 64 || !buildCommit.MatchString(r.Key) || seen[r.Key] || r.ActorID.IsZero() || r.ExpectedRevision != row.BaseRevision+int64(index) || r.Revision != r.ExpectedRevision+1 {
			return ErrCredentialUnavailable
		}
		seen[r.Key] = true
		if index == 0 && (r.Operation != "create" && r.Operation != "fresh" || r.ActorID != credentialOwner(row, s.Kind)) || index > 0 && r.Operation != "replace" && r.Operation != "test" && r.Operation != "revoke" {
			return ErrCredentialUnavailable
		}
		if r.Operation == "revoke" && (index != len(row.Receipts)-1 || row.RevokedAt == nil) {
			return ErrCredentialUnavailable
		}
		if _, _, err := s.receipt(row, r); err != nil {
			return err
		}
	}
	if (row.RevokedAt != nil) != (row.Receipts[len(row.Receipts)-1].Operation == "revoke") {
		return ErrCredentialUnavailable
	}
	encoded, err := bson.Marshal(row)
	budget := repositories.WorkspaceCredentialBSONLimit
	if row.RevokedAt == nil {
		budget -= repositories.WorkspaceCredentialTerminalReserve
	}
	if err != nil || len(encoded) > budget {
		return ErrCredentialLimit
	}
	return nil
}

func (s *WorkspaceCredentialService) find(ctx context.Context, workspace, id primitive.ObjectID) (models.WorkspaceCredentialDocument, bson.Raw, error) {
	var row models.WorkspaceCredentialDocument
	raw, err := repositories.FindWorkspaceCredentialRaw(ctx, s.Collection, bson.M{"_id": id, "workspace_id": workspace, "schema_version": 2})
	if err != nil {
		return row, raw, err
	}
	if err = bson.Unmarshal(raw, &row); err != nil {
		return row, raw, ErrCredentialUnavailable
	}
	// Unrecognized stored fields cannot silently reintroduce legacy plaintext or
	// another authority mechanism alongside the positive schema.
	allowed := map[string]bool{}
	encoded, _ := bson.Marshal(row)
	var known bson.M
	_ = bson.Unmarshal(encoded, &known)
	for key := range known {
		allowed[key] = true
	}
	for _, field := range []string{"use_token", "use_until", "delivery_token", "delivery_until"} {
		allowed[field] = true
	}
	elements, err := raw.Elements()
	if err != nil {
		return row, raw, ErrCredentialUnavailable
	}
	for _, element := range elements {
		if !allowed[element.Key()] {
			return row, raw, ErrCredentialUnavailable
		}
	}
	return row, raw, s.validate(row)
}

func (s *WorkspaceCredentialService) replay(row models.WorkspaceCredentialDocument, requested models.WorkspaceCredentialReceipt, digest string) (map[string]any, bool, error) {
	for _, old := range row.Receipts {
		if old.Key != requested.Key {
			continue
		}
		stored, response, err := s.receipt(row, old)
		if err != nil {
			return nil, false, err
		}
		if old.ActorID != requested.ActorID || old.Operation != requested.Operation || old.ExpectedRevision != requested.ExpectedRevision || stored != digest {
			return nil, false, ErrCredentialConflict
		}
		return response, true, nil
	}
	return nil, false, nil
}

func credentialNoClaims(raw bson.Raw) bool {
	for _, name := range []string{"use_token", "use_until", "delivery_token", "delivery_until", "migration_pending", "legacy_operation_id", "legacy_read_leases"} {
		if _, err := raw.LookupErr(name); err == nil {
			return false
		}
	}
	return true
}

func (s *WorkspaceCredentialService) quota(ctx context.Context, workspace primitive.ObjectID, extra bool) error {
	count, err := s.Collection.CountDocuments(ctx, bson.M{"workspace_id": workspace}, options.Count().SetLimit(models.WorkspaceCredentialLifetimeLimit+1))
	if err != nil {
		return err
	}
	if count > models.WorkspaceCredentialLifetimeLimit || extra && count >= models.WorkspaceCredentialLifetimeLimit {
		return ErrCredentialLimit
	}
	return nil
}

func (s *WorkspaceCredentialService) normalize(payload any) (any, error) {
	if s.Kind == CredentialRegistry {
		req, ok := payload.(WorkspaceRegistryRequest)
		if !ok {
			return nil, ErrCredentialInvalid
		}
		if len(req.RegistryURL) > 2048 || !utf8.ValidString(req.Name+req.RegistryURL+req.Credentials.Username+req.Credentials.Password) || strings.ContainsAny(req.Name+req.RegistryURL+req.Credentials.Username+req.Credentials.Password, "\x00") {
			return nil, ErrCredentialInvalid
		}
		return normalizeRegistryRequest(req)
	}
	req, ok := payload.(NotificationChannelRequest)
	if !ok || req.Config == nil || validateChannel(req) != nil || validateNotificationConfig(req.Type, req.Config) != nil {
		return nil, ErrCredentialInvalid
	}
	req.Name = strings.TrimSpace(req.Name)
	if strings.ContainsAny(req.Name, "\x00\r\n") || !utf8.ValidString(req.Name) {
		return nil, ErrCredentialInvalid
	}
	if req.Enabled == nil {
		enabled := true
		req.Enabled = &enabled
	}
	return req, nil
}

func (s *WorkspaceCredentialService) configure(row *models.WorkspaceCredentialDocument, payload any) error {
	if s.Cipher == nil || s.Decryptor == nil {
		return ErrCredentialUnavailable
	}
	values := map[string]string{}
	if s.Kind == CredentialRegistry {
		req := payload.(WorkspaceRegistryRequest)
		row.Name, row.RegistryType, row.RegistryURL, row.Status = req.Name, req.RegistryType, req.RegistryURL, models.RegistryStatusUnknown
		values["registryUrl"], values["username"], values["password"] = req.RegistryURL, req.Credentials.Username, req.Credentials.Password
	} else {
		req := payload.(NotificationChannelRequest)
		row.Name, row.Type, row.Enabled = req.Name, req.Type, *req.Enabled
		encoded, err := json.Marshal(req.Config)
		if err != nil || len(encoded) > 32<<10 {
			return ErrCredentialInvalid
		}
		values["config"] = string(encoded)
	}
	row.CredentialRevision = row.Revision
	values["binding"] = credentialBinding(*row, s.Kind)
	sealed, err := s.Cipher.Encrypt(values)
	if err != nil || sealed == "" {
		return ErrCredentialUnavailable
	}
	row.EncryptedConfig, row.LastCheck = sealed, time.Time{}
	return nil
}

func (s *WorkspaceCredentialService) Get(ctx context.Context, a ImportAccess, id primitive.ObjectID) (out any, outcome error) {
	ctx, _, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return nil, err
	}
	defer func() { finish(outcome) }()
	row, _, err := s.find(ctx, a.WorkspaceID(), id)
	if err != nil {
		return nil, err
	}
	return s.metadata(row), nil
}

func (s *WorkspaceCredentialService) Create(ctx context.Context, a ImportAccess, key string, expected int64, payload any) (out map[string]any, replayed bool, outcome error) {
	ctx, _, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return nil, false, err
	}
	defer func() { finish(outcome) }()
	payload, err = s.normalize(payload)
	if err != nil || expected != 0 {
		return nil, false, ErrCredentialInvalid
	}
	hash := sha256.Sum256([]byte("credential:v2:" + s.Kind + ":" + a.WorkspaceID().Hex() + ":" + a.UserID().Hex() + ":" + key))
	var id primitive.ObjectID
	copy(id[:], hash[:12])
	r, digest, err := credentialRequest(a, key, "create", id, expected, payload)
	if err != nil {
		return nil, false, err
	}
	if existing, _, findErr := s.find(ctx, a.WorkspaceID(), id); findErr == nil {
		return s.replay(existing, r, digest)
	} else if !errors.Is(findErr, mongo.ErrNoDocuments) {
		return nil, false, findErr
	}
	if err = s.quota(ctx, a.WorkspaceID(), true); err != nil {
		return nil, false, err
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	row := models.WorkspaceCredentialDocument{ID: id, WorkspaceID: a.WorkspaceID(), SchemaVersion: 2, Revision: 1, CreatedAt: now, UpdatedAt: now}
	if s.Kind == CredentialRegistry {
		row.CreatedBy = a.UserID()
	} else {
		row.UserID = a.UserID()
	}
	if err = s.configure(&row, payload); err != nil {
		return nil, false, err
	}
	out = s.result(row, nil)
	if err = s.sealReceipt(row, &r, digest, out); err != nil {
		return nil, false, err
	}
	row.Receipts = []models.WorkspaceCredentialReceipt{r}
	if err = s.validate(row); err != nil {
		return nil, false, err
	}
	if _, err = s.Collection.InsertOne(ctx, row); mongo.IsDuplicateKeyError(err) {
		return nil, false, ErrCredentialConflict
	}
	return out, false, err
}

func (s *WorkspaceCredentialService) Mutate(ctx context.Context, a ImportAccess, id primitive.ObjectID, expected int64, key, operation string, payload any) (out map[string]any, replayed bool, outcome error) {
	ctx, _, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return nil, false, err
	}
	defer func() { finish(outcome) }()
	if operation != "replace" && operation != "revoke" && operation != "test" {
		return nil, false, ErrCredentialInvalid
	}
	if operation == "replace" {
		payload, err = s.normalize(payload)
		if err != nil {
			return nil, false, err
		}
	} else {
		payload = nil
	}
	r, digest, err := credentialRequest(a, key, operation, id, expected, payload)
	if err != nil {
		return nil, false, err
	}
	row, raw, err := s.find(ctx, a.WorkspaceID(), id)
	if err != nil {
		return nil, false, err
	}
	if out, replayed, err = s.replay(row, r, digest); err != nil || replayed {
		return out, replayed, err
	}
	if row.Revision != expected || row.RevokedAt != nil {
		return nil, false, ErrCredentialConflict
	}
	if !credentialNoClaims(raw) {
		return nil, false, ErrCredentialQuarantined
	}
	if len(row.Receipts) >= models.WorkspaceCredentialReceiptLimit || operation != "revoke" && len(row.Receipts) >= models.WorkspaceCredentialReceiptLimit-1 {
		return nil, false, ErrCredentialLimit
	}
	row.Revision++
	row.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	var attempt *models.CredentialAttempt
	switch operation {
	case "replace":
		if err = s.configure(&row, payload); err != nil {
			return nil, false, err
		}
	case "revoke":
		at := row.UpdatedAt
		row.RevokedAt, row.EncryptedConfig, row.Enabled, row.IsDefault = &at, "", false, false
		if s.Kind == CredentialRegistry {
			row.Status = models.RegistryStatusDisconnected
		}
	case "test":
		if s.Kind == CredentialNotification && !row.Enabled {
			return nil, false, ErrCredentialConflict
		}
		attempt = &models.CredentialAttempt{Status: "unknown", Code: "credential_attempt_unknown"}
		// Manual attempt claims cannot be cleared through the separate build or
		// automatic-alert cleanup helpers, even if a caller knows their token.
		token, until := "manual:"+uuid.NewString(), row.UpdatedAt.Add(90*time.Second)
		if s.Kind == CredentialRegistry {
			row.UseToken, row.UseUntil = token, until
		} else {
			row.DeliveryToken, row.DeliveryUntil = token, until
		}
	}
	out = s.result(row, attempt)
	if err = s.sealReceipt(row, &r, digest, out); err != nil {
		return nil, false, err
	}
	row.Receipts = append(row.Receipts, r)
	if err = s.validate(row); err != nil {
		return nil, false, err
	}
	if operation == "test" {
		encoded, encodeErr := bson.Marshal(row)
		if encodeErr != nil || len(encoded) > repositories.WorkspaceCredentialBSONLimit-repositories.WorkspaceCredentialTerminalReserve-repositories.WorkspaceCredentialTestResultReserve {
			return nil, false, ErrCredentialLimit
		}
	}
	if err = repositories.SwapWorkspaceCredentialRaw(ctx, s.Collection, row.ID, raw, row); errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, ErrCredentialConflict
	} else if err != nil {
		return nil, false, err
	}
	if operation == "test" {
		return s.completeTest(ctx, row, digest)
	}
	return out, false, nil
}

// One permanently consumed attempt precedes decrypt and network. A crash,
// cancellation or ambiguous provider failure retains both unknown and its claim.
func (s *WorkspaceCredentialService) completeTest(ctx context.Context, row models.WorkspaceCredentialDocument, digest string) (map[string]any, bool, error) {
	attempt := models.CredentialAttempt{Status: "failed", Code: "credential_attempt_failed"}
	values, err := s.Decryptor.Decrypt(row.EncryptedConfig)
	if err == nil && values["binding"] == credentialBinding(row, s.Kind) {
		if s.Kind == CredentialRegistry {
			if values["registryUrl"] == row.RegistryURL && values["username"] != "" && values["password"] != "" {
				fixture := models.WorkspaceRegistry{ID: row.ID, WorkspaceID: row.WorkspaceID, CreatedBy: row.CreatedBy, RegistryType: row.RegistryType, RegistryURL: row.RegistryURL, Revision: row.Revision}
				err = s.ProbeRegistry(ctx, fixture, values)
				attempt = models.CredentialAttempt{Status: "unknown", Code: "credential_attempt_unknown"}
				if err == nil {
					attempt = models.CredentialAttempt{Status: "succeeded", Code: "credential_attempt_succeeded"}
				}
			}
		} else {
			var configValues map[string]interface{}
			if json.Unmarshal([]byte(values["config"]), &configValues) == nil && validateNotificationConfig(row.Type, configValues) == nil {
				channel := models.NotificationChannel{ID: row.ID, WorkspaceID: row.WorkspaceID, UserID: row.UserID, Type: row.Type, Config: configValues}
				event := models.AlertEvent{RuleName: "Test Alert", RuleType: models.AlertRuleTypeCluster, Severity: models.AlertSeverityInfo, Message: "This is a test notification from KubeOrch", FiredAt: time.Now().UTC()}
				err = s.SendChannel(ctx, &channel, &event)
				attempt = models.CredentialAttempt{Status: "unknown", Code: "credential_attempt_unknown"}
				if err == nil {
					attempt = models.CredentialAttempt{Status: "succeeded", Code: "credential_attempt_succeeded"}
				}
			}
		}
	}
	if ctx.Err() != nil || attempt.Status == "unknown" {
		return s.result(row, &models.CredentialAttempt{Status: "unknown", Code: "credential_attempt_unknown"}), false, nil
	}
	raw, err := repositories.FindWorkspaceCredentialRaw(ctx, s.Collection, bson.M{"_id": row.ID, "workspace_id": row.WorkspaceID, "revision": row.Revision, "schema_version": 2})
	if err != nil {
		return nil, false, err
	}
	row.UseToken, row.UseUntil, row.DeliveryToken, row.DeliveryUntil = "", time.Time{}, "", time.Time{}
	if s.Kind == CredentialRegistry {
		row.Status = models.RegistryStatusError
		if attempt.Status == "succeeded" {
			row.Status = models.RegistryStatusConnected
		}
		row.LastCheck = time.Now().UTC().Truncate(time.Millisecond)
	}
	out := s.result(row, &attempt)
	last := len(row.Receipts) - 1
	if err = s.sealReceipt(row, &row.Receipts[last], digest, out); err != nil {
		return nil, false, err
	}
	if err = s.validate(row); err != nil {
		return nil, false, err
	}
	if err = repositories.SwapWorkspaceCredentialRaw(ctx, s.Collection, row.ID, raw, row); errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, ErrCredentialConflict
	}
	return out, false, err
}

// Kept local rather than exposing credential material through generic hashing.
func credentialHash(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}
