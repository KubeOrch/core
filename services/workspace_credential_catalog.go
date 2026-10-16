package services

import (
	"context"
	"errors"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/utils/config"
	"github.com/golang-jwt/jwt/v5"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/bsontype"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type credentialCursor struct {
	Purpose string `json:"purpose"`
	Binding string `json:"binding"`
	After   string `json:"after"`
	jwt.RegisteredClaims
}

func (s *WorkspaceCredentialService) cursorBinding(a ImportAccess, m models.Membership, limit int, legacy bool) string {
	return importHash(struct {
		Kind, Workspace, Actor, Membership, Role string
		ScopeRevision                            int64
		Limit                                    int
		Legacy                                   bool
	}{s.Kind, a.WorkspaceID().Hex(), a.UserID().Hex(), m.ID.Hex(), string(m.Role), m.AccessScopeRevision, limit, legacy})
}

func (s *WorkspaceCredentialService) pageAfter(a ImportAccess, m models.Membership, limit int, legacy bool, cursor string) (primitive.ObjectID, error) {
	if limit < 1 || limit > 50 || len(cursor) > 2048 {
		return primitive.NilObjectID, ErrCredentialInvalid
	}
	if cursor == "" {
		return primitive.NilObjectID, nil
	}
	if config.GetJWTSecret() == "" {
		return primitive.NilObjectID, ErrCredentialUnavailable
	}
	claims := &credentialCursor{}
	token, err := jwt.ParseWithClaims(cursor, claims, func(*jwt.Token) (any, error) { return []byte(config.GetJWTSecret()), nil }, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithExpirationRequired())
	if err != nil || !token.Valid || claims.Purpose != "workspace-credential-page-v2" || claims.Binding != s.cursorBinding(a, m, limit, legacy) {
		return primitive.NilObjectID, ErrCredentialInvalid
	}
	id, err := primitive.ObjectIDFromHex(claims.After)
	if err != nil || id.IsZero() || id.Hex() != claims.After {
		return primitive.NilObjectID, ErrCredentialInvalid
	}
	return id, nil
}

func (s *WorkspaceCredentialService) nextCursor(a ImportAccess, m models.Membership, limit int, legacy bool, last primitive.ObjectID) (string, error) {
	if config.GetJWTSecret() == "" {
		return "", ErrCredentialUnavailable
	}
	now := time.Now().UTC()
	claims := credentialCursor{Purpose: "workspace-credential-page-v2", Binding: s.cursorBinding(a, m, limit, legacy), After: last.Hex(), RegisteredClaims: jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute))}}
	next, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(config.GetJWTSecret()))
	if err != nil {
		return "", ErrCredentialUnavailable
	}
	return next, nil
}

func (s *WorkspaceCredentialService) legacyFilter(a ImportAccess, id primitive.ObjectID) bson.M {
	owner := "created_by"
	if s.Kind == CredentialNotification {
		owner = "user_id"
	}
	// Query equality alone also matches an array containing the ID. Original
	// ownership and assignment require scalar BSON types before any projection.
	filter := bson.M{owner: a.UserID(), "schema_version": bson.M{"$ne": 2}, "$expr": bson.M{"$and": bson.A{
		bson.M{"$eq": bson.A{bson.M{"$type": "$" + owner}, "objectId"}},
		bson.M{"$eq": bson.A{"$" + owner, a.UserID()}},
		bson.M{"$or": bson.A{
			bson.M{"$and": bson.A{bson.M{"$eq": bson.A{bson.M{"$type": "$workspace_id"}, "objectId"}}, bson.M{"$in": bson.A{"$workspace_id", bson.A{a.WorkspaceID(), primitive.NilObjectID}}}}},
			bson.M{"$in": bson.A{bson.M{"$type": "$workspace_id"}, bson.A{"missing", "null"}}},
		}},
	}}}
	if !id.IsZero() {
		filter["_id"] = id
	}
	return filter
}

func (s *WorkspaceCredentialService) legacyAttribution(raw bson.Raw, a ImportAccess) bool {
	owner := "created_by"
	if s.Kind == CredentialNotification {
		owner = "user_id"
	}
	id, valid := raw.Lookup(owner).ObjectIDOK()
	if !valid || id != a.UserID() {
		return false
	}
	assigned, err := raw.LookupErr("workspace_id")
	if err != nil || assigned.Type == bsontype.Null {
		return true
	}
	workspace, valid := assigned.ObjectIDOK()
	return valid && (workspace.IsZero() || workspace == a.WorkspaceID())
}

func (s *WorkspaceCredentialService) List(ctx context.Context, a ImportAccess, limit int, cursor string, legacy bool) (out map[string]any, outcome error) {
	ctx, member, finish, err := s.begin(ctx, a, !legacy)
	if err != nil {
		return nil, err
	}
	defer func() { finish(outcome) }()
	after, err := s.pageAfter(a, member, limit, legacy, cursor)
	if err != nil {
		return nil, err
	}
	filter := bson.M{"workspace_id": a.WorkspaceID(), "schema_version": 2}
	if legacy {
		filter = s.legacyFilter(a, primitive.NilObjectID)
	}
	if !after.IsZero() {
		filter["_id"] = bson.M{"$gt": after}
	}
	projection := bson.M{"_id": 1}
	if legacy {
		for _, field := range []string{"revision", "created_at", "updated_at", "credential_archived_at"} {
			projection[field] = 1
		}
	}
	page, err := s.Collection.Find(ctx, filter, options.Find().SetProjection(projection).SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(limit+1)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = page.Close(ctx) }()
	items := []any{}
	ids := []primitive.ObjectID{}
	for page.Next(ctx) {
		if legacy {
			metadata, id, decodeErr := legacyCredentialMetadata(page.Current)
			if decodeErr != nil {
				return nil, decodeErr
			}
			items, ids = append(items, metadata), append(ids, id)
		} else {
			var selected struct {
				ID primitive.ObjectID `bson:"_id"`
			}
			if page.Decode(&selected) != nil || selected.ID.IsZero() {
				return nil, ErrCredentialUnavailable
			}
			row, _, findErr := s.find(ctx, a.WorkspaceID(), selected.ID)
			if findErr != nil {
				return nil, findErr
			}
			items, ids = append(items, s.metadata(row)), append(ids, selected.ID)
		}
	}
	if err = page.Err(); err != nil {
		return nil, err
	}
	info := models.PageInfo{HasMore: len(items) > limit}
	if info.HasMore {
		next, nextErr := s.nextCursor(a, member, limit, legacy, ids[limit-1])
		err = nextErr
		if err != nil {
			return nil, err
		}
		info.NextCursor = &next
		items = items[:limit]
	}
	collection := "registries"
	if s.Kind == CredentialNotification {
		collection = "channels"
	}
	return map[string]any{collection: items, "pageInfo": info}, nil
}

func legacyCredentialMetadata(raw bson.Raw) (models.LegacyCredentialMetadata, primitive.ObjectID, error) {
	var row struct {
		ID         primitive.ObjectID `bson:"_id"`
		Revision   int64              `bson:"revision"`
		CreatedAt  time.Time          `bson:"created_at"`
		UpdatedAt  time.Time          `bson:"updated_at"`
		ArchivedAt *time.Time         `bson:"credential_archived_at"`
	}
	if bson.Unmarshal(raw, &row) != nil || row.ID.IsZero() || row.Revision < 0 || row.Revision >= 1<<53-1 || !validDirectDate(row.CreatedAt) {
		return models.LegacyCredentialMetadata{}, primitive.NilObjectID, ErrCredentialUnavailable
	}
	if row.UpdatedAt.IsZero() {
		row.UpdatedAt = row.CreatedAt
	}
	if !validDirectDate(row.UpdatedAt) || row.UpdatedAt.Before(row.CreatedAt) {
		return models.LegacyCredentialMetadata{}, primitive.NilObjectID, ErrCredentialUnavailable
	}
	status := "needsReplacement"
	if row.ArchivedAt != nil {
		status = "archived"
	}
	return models.LegacyCredentialMetadata{ID: row.ID.Hex(), Revision: row.Revision, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, Status: status}, row.ID, nil
}

func (s *WorkspaceCredentialService) LegacyReplace(ctx context.Context, a ImportAccess, id primitive.ObjectID, expected int64, key string, payload any) (out map[string]any, replayed bool, outcome error) {
	ctx, _, finish, err := s.begin(ctx, a, true)
	if err != nil {
		return nil, false, err
	}
	defer func() { finish(outcome) }()
	payload, err = s.normalize(payload)
	if err != nil {
		return nil, false, err
	}
	r, digest, err := credentialRequest(a, key, "fresh", id, expected, payload)
	if err != nil {
		return nil, false, err
	}
	if expected > (1<<53-1)-models.WorkspaceCredentialReceiptLimit {
		return nil, false, ErrCredentialLimit
	}
	if canonical, _, lookupErr := s.find(ctx, a.WorkspaceID(), id); lookupErr == nil {
		return s.replay(canonical, r, digest)
	} else if !errors.Is(lookupErr, mongo.ErrNoDocuments) {
		return nil, false, lookupErr
	}
	raw, err := repositories.FindWorkspaceCredentialRaw(ctx, s.Collection, s.legacyFilter(a, id))
	if err != nil {
		return nil, false, err
	}
	if !s.legacyAttribution(raw, a) {
		return nil, false, mongo.ErrNoDocuments
	}
	metadata, _, err := legacyCredentialMetadata(raw)
	if err != nil {
		return nil, false, err
	}
	if metadata.Revision != expected || metadata.Status == "archived" {
		return nil, false, ErrCredentialConflict
	}
	if !credentialNoClaims(raw) {
		return nil, false, ErrCredentialQuarantined
	}
	var oldScope struct {
		WorkspaceID primitive.ObjectID `bson:"workspace_id"`
	}
	if bson.Unmarshal(raw, &oldScope) != nil {
		return nil, false, ErrCredentialUnavailable
	}
	if err = s.quota(ctx, a.WorkspaceID(), oldScope.WorkspaceID.IsZero()); err != nil {
		return nil, false, err
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	row := models.WorkspaceCredentialDocument{ID: id, WorkspaceID: a.WorkspaceID(), SchemaVersion: 2, Revision: expected + 1, BaseRevision: expected, CreatedAt: now, UpdatedAt: now}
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
	if err = repositories.SwapWorkspaceCredentialRaw(ctx, s.Collection, id, raw, row); errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, ErrCredentialConflict
	}
	return out, false, err
}

func (s *WorkspaceCredentialService) LegacyArchive(ctx context.Context, a ImportAccess, id primitive.ObjectID, expected int64, key string) (out map[string]any, replayed bool, outcome error) {
	ctx, _, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return nil, false, err
	}
	defer func() { finish(outcome) }()
	r, digest, err := credentialRequest(a, key, "archive", id, expected, nil)
	if err != nil {
		return nil, false, err
	}
	raw, err := repositories.FindWorkspaceCredentialRaw(ctx, s.Collection, s.legacyFilter(a, id))
	if err != nil {
		return nil, false, err
	}
	if !s.legacyAttribution(raw, a) {
		return nil, false, mongo.ErrNoDocuments
	}
	metadata, _, err := legacyCredentialMetadata(raw)
	if err != nil {
		return nil, false, err
	}
	var old struct {
		Receipt     *models.WorkspaceCredentialReceipt `bson:"credential_archive_receipt"`
		WorkspaceID primitive.ObjectID                 `bson:"credential_archive_workspace"`
	}
	if bson.Unmarshal(raw, &old) != nil {
		return nil, false, ErrCredentialUnavailable
	}
	ownerField, resultField := "created_by", "registry"
	if s.Kind == CredentialNotification {
		ownerField, resultField = "user_id", "channel"
	}
	if metadata.Status == "archived" {
		if s.Decryptor == nil {
			return nil, false, ErrCredentialUnavailable
		}
		if old.Receipt == nil || old.WorkspaceID != a.WorkspaceID() {
			return nil, false, ErrCredentialConflict
		}
		original := *old.Receipt
		binding := models.WorkspaceCredentialDocument{ID: id, WorkspaceID: a.WorkspaceID()}
		values, decErr := s.Decryptor.Decrypt(original.EncryptedResult)
		if decErr != nil || values["binding"] != credentialReceiptBinding(binding, s.Kind, original) {
			return nil, false, ErrCredentialUnavailable
		}
		if original.Key != r.Key || original.ActorID != r.ActorID || original.ExpectedRevision != r.ExpectedRevision || values["digest"] != digest {
			return nil, false, ErrCredentialConflict
		}
		return map[string]any{resultField: metadata}, true, nil
	}
	if metadata.Revision != expected {
		return nil, false, ErrCredentialConflict
	}
	if !credentialNoClaims(raw) {
		return nil, false, ErrCredentialQuarantined
	}
	if s.Cipher == nil || s.Decryptor == nil {
		return nil, false, ErrCredentialUnavailable
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	metadata.Revision, metadata.UpdatedAt, metadata.Status = expected+1, now, "archived"
	binding := models.WorkspaceCredentialDocument{ID: id, WorkspaceID: a.WorkspaceID()}
	r.EncryptedResult, err = s.Cipher.Encrypt(map[string]string{"binding": credentialReceiptBinding(binding, s.Kind, r), "digest": digest})
	if err != nil || r.EncryptedResult == "" {
		return nil, false, ErrCredentialUnavailable
	}
	var source struct {
		WorkspaceID primitive.ObjectID `bson:"workspace_id"`
	}
	if bson.Unmarshal(raw, &source) != nil {
		return nil, false, ErrCredentialUnavailable
	}
	// A minimal tombstone erases the old credential, URL, name, default and old
	// receipts. The original assignment is retained solely for scope and quota.
	tombstone := bson.M{"_id": id, ownerField: a.UserID(), "workspace_id": source.WorkspaceID, "revision": metadata.Revision, "created_at": metadata.CreatedAt, "updated_at": now, "credential_archived_at": now, "credential_archive_workspace": a.WorkspaceID(), "credential_archive_receipt": r}
	if err = repositories.SwapWorkspaceCredentialRaw(ctx, s.Collection, id, raw, tombstone); errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, ErrCredentialConflict
	}
	return map[string]any{resultField: metadata}, false, err
}
