package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/utils/config"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"reflect"
	"sort"
	"sync"
	"time"
)

type admissionCount struct {
	Baseline  int64 `bson:"baseline"`
	Committed int64 `bson:"committed"`
	Pending   int64 `bson:"pending"`
}
type admissionReservation struct {
	Key        string             `bson:"key"`
	Digest     string             `bson:"digest"`
	Family     string             `bson:"family"`
	ResourceID primitive.ObjectID `bson:"resource_id"`
	State      string             `bson:"state"`
}
type admissionReadClaim struct {
	ID        primitive.ObjectID `bson:"id"`
	ExpiresAt time.Time          `bson:"expires_at"`
}
type WorkspaceAdmissionLedger struct {
	ID           string                      `bson:"_id"`
	ScopeID      primitive.ObjectID          `bson:"scope_id"`
	Scope        string                      `bson:"scope"`
	Profile      string                      `bson:"profile"`
	ProfileHash  string                      `bson:"profile_hash"`
	Limits       models.WorkspaceQuotaLimits `bson:"limits"`
	State        string                      `bson:"state"`
	InitClaim    primitive.ObjectID          `bson:"init_claim,omitempty"`
	Revision     int64                       `bson:"revision"`
	ActivatedAt  time.Time                   `bson:"activated_at"`
	Counts       map[string]admissionCount   `bson:"counts"`
	Reservations []admissionReservation      `bson:"reservations"`
	ReadClaim    *admissionReadClaim         `bson:"read_claim,omitempty"`
}
type WorkspaceAdmissionRepository struct {
	db     *mongo.Database
	limits models.WorkspaceQuotaLimits
	hash   string
	err    error
}

var admissionStores sync.Map

func WorkspaceAdmissionStore(db *mongo.Database) *WorkspaceAdmissionRepository {
	if db == nil {
		return &WorkspaceAdmissionRepository{err: models.ErrWorkspaceQuotaUnavailable}
	}
	if existing, ok := admissionStores.Load(db); ok {
		return existing.(*WorkspaceAdmissionRepository)
	}
	limits, hash, err := config.WorkspaceQuotaLimits()
	r := &WorkspaceAdmissionRepository{db: db, limits: limits, hash: hash, err: err}
	actual, _ := admissionStores.LoadOrStore(db, r)
	return actual.(*WorkspaceAdmissionRepository)
}
func InitializeWorkspaceAdmission(db *mongo.Database) error {
	if db == nil {
		_, _, err := config.WorkspaceQuotaLimits()
		return err
	}
	r := WorkspaceAdmissionStore(db)
	return r.err
}
func quotaHash(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}
func (r *WorkspaceAdmissionRepository) scopeLimits(scope string) models.WorkspaceQuotaLimits {
	if scope == "creator" {
		return models.WorkspaceQuotaLimits{"workspaces": 16}
	}
	return r.limits
}
func (r *WorkspaceAdmissionRepository) scopeHash(scope string) string {
	if scope == "creator" {
		return quotaHash(models.WorkspaceUsageProfile + ":creator:16")
	}
	return r.hash
}
func admissionID(scope string, id primitive.ObjectID) string { return scope + ":" + id.Hex() }

var admissionCollections = map[string]string{"environments": "environments", "applications": "applications", "api_tokens": "api_tokens", "agent_registrations": "agent_registrations", "integrations": "integration_connections", "artifacts": "artifacts", "releases": "releases", "plans": "plans", "build_jobs": "workspace_build_jobs", "import_jobs": "import_sessions", "build_publications": "build_publications", "desired_revisions": "build_desired_revisions", "inbox_recipients": "workspace_inbox_states"}

func (r *WorkspaceAdmissionRepository) baseline(ctx context.Context, scope string, id primitive.ObjectID) (map[string]admissionCount, error) {
	counts := map[string]admissionCount{}
	for family := range r.scopeLimits(scope) {
		var n int64
		var err error
		if scope == "creator" {
			n, err = r.db.Collection("workspaces").CountDocuments(ctx, bson.M{"created_by": id})
		} else if family == "members" {
			var row struct {
				Memberships []models.Membership `bson:"memberships"`
			}
			err = r.db.Collection("workspaces").FindOne(ctx, bson.M{"_id": id}, options.FindOne().SetProjection(bson.M{"memberships": 1})).Decode(&row)
			if errors.Is(err, mongo.ErrNoDocuments) {
				err = nil
			}
			n = int64(len(row.Memberships))
		} else {
			key := "workspace_id"
			if family == "build_publications" {
				key = "publication.workspace_id"
			}
			n, err = r.db.Collection(admissionCollections[family]).CountDocuments(ctx, bson.M{key: id})
		}
		if err != nil || n < 0 || n > 1000000 {
			return nil, models.ErrWorkspaceQuotaUnavailable
		}
		counts[family] = admissionCount{Baseline: n, Committed: n}
	}
	return counts, nil
}
func (r *WorkspaceAdmissionRepository) load(ctx context.Context, scope string, id primitive.ObjectID) (WorkspaceAdmissionLedger, error) {
	var row WorkspaceAdmissionLedger
	if r == nil || r.db == nil || r.err != nil || id.IsZero() {
		return row, models.ErrWorkspaceQuotaUnavailable
	}
	coll := r.db.Collection("workspace_admission_v1")
	filter := bson.M{"_id": admissionID(scope, id)}
	safe := bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, models.WorkspaceUsageMaxBytes}}
	cur, err := coll.Aggregate(ctx, mongo.Pipeline{{{Key: "$match", Value: filter}}, {{Key: "$project", Value: bson.M{"_id": 0, "safe": safe, "document": bson.M{"$cond": bson.A{safe, "$$ROOT", nil}}}}}})
	if err != nil {
		return row, err
	}
	defer func() { _ = cur.Close(ctx) }()
	if !cur.Next(ctx) {
		if cur.Err() != nil {
			return row, cur.Err()
		}
		return row, mongo.ErrNoDocuments
	}
	var wrapped struct {
		Safe     bool     `bson:"safe"`
		Document bson.Raw `bson:"document"`
	}
	if cur.Decode(&wrapped) != nil || !wrapped.Safe || bson.Unmarshal(wrapped.Document, &row) != nil {
		return row, models.ErrWorkspaceQuotaUnavailable
	}
	encoded, _ := bson.Marshal(row)
	if !sameRolloutBSONKeys(wrapped.Document, encoded) || !r.valid(row, scope, id) {
		return row, models.ErrWorkspaceQuotaUnavailable
	}
	return row, nil
}
func (r *WorkspaceAdmissionRepository) valid(row WorkspaceAdmissionLedger, scope string, id primitive.ObjectID) bool {
	limits := r.scopeLimits(scope)
	if row.ID != admissionID(scope, id) || row.ScopeID != id || row.Scope != scope || row.Profile != models.WorkspaceUsageProfile || row.ProfileHash != r.scopeHash(scope) || row.State != "ready" || row.Revision < 1 || row.Revision > 9000000000000000 || row.ActivatedAt.IsZero() || row.ActivatedAt.After(time.Now().Add(time.Minute)) || len(row.Reservations) > models.WorkspaceUsageMaxReservations || row.Reservations == nil || !reflect.DeepEqual(row.Limits, limits) || len(row.Counts) != len(limits) {
		return false
	}
	if row.ReadClaim != nil && (row.ReadClaim.ID.IsZero() || row.ReadClaim.ExpiresAt.IsZero() || row.ReadClaim.ExpiresAt.After(time.Now().Add(time.Minute))) {
		return false
	}
	pending := map[string]int64{}
	committed := map[string]int64{}
	keys := map[string]bool{}
	for _, item := range row.Reservations {
		if !validAdmissionHash(item.Key) || !validAdmissionHash(item.Digest) || item.ResourceID.IsZero() || keys[item.Key] {
			return false
		}
		if _, ok := limits[item.Family]; !ok {
			return false
		}
		keys[item.Key] = true
		switch item.State {
		case "pending":
			pending[item.Family]++
		case "committed":
			committed[item.Family]++
		default:
			return false
		}
	}
	for family := range limits {
		n, ok := row.Counts[family]
		if !ok || n.Baseline < 0 || n.Baseline > 1000000 || n.Committed != n.Baseline+committed[family] || n.Pending != pending[family] || n.Committed+n.Pending > 1000000 {
			return false
		}
	}
	return true
}
func validAdmissionHash(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == 32 && hex.EncodeToString(raw) == value
}
func (r *WorkspaceAdmissionRepository) ensure(ctx context.Context, scope string, id primitive.ObjectID) (WorkspaceAdmissionLedger, error) {
	row, err := r.load(ctx, scope, id)
	if errors.Is(err, models.ErrWorkspaceQuotaUnavailable) {
		return r.waitForInitialization(ctx, scope, id)
	}
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return row, err
	}
	if r.err != nil {
		return row, models.ErrWorkspaceQuotaUnavailable
	}
	claim := primitive.NewObjectID()
	initial := WorkspaceAdmissionLedger{ID: admissionID(scope, id), ScopeID: id, Scope: scope, Profile: models.WorkspaceUsageProfile, ProfileHash: r.scopeHash(scope), Limits: r.scopeLimits(scope), State: "initializing", InitClaim: claim, Revision: 0, Counts: map[string]admissionCount{}, Reservations: []admissionReservation{}}
	_, err = r.db.Collection("workspace_admission_v1").InsertOne(ctx, initial)
	if mongo.IsDuplicateKeyError(err) {
		return r.waitForInitialization(ctx, scope, id)
	}
	if err != nil {
		return row, err
	}
	counts, err := r.baseline(ctx, scope, id)
	if err != nil {
		return row, err
	}
	initial.State = "ready"
	initial.InitClaim = primitive.NilObjectID
	initial.Revision = 1
	initial.ActivatedAt = time.Now().UTC().Truncate(time.Millisecond)
	initial.Counts = counts
	result, err := r.db.Collection("workspace_admission_v1").ReplaceOne(ctx, bson.M{"_id": initial.ID, "state": "initializing", "init_claim": claim}, initial)
	if err != nil {
		return row, err
	}
	if result.MatchedCount != 1 {
		return row, models.ErrWorkspaceQuotaUnavailable
	}
	return initial, nil
}

// A concurrent first writer can still be counting the activation baseline.
// Wait briefly for its matching claim; never reclaim, reset or recount it.
func (r *WorkspaceAdmissionRepository) waitForInitialization(ctx context.Context, scope string, id primitive.ObjectID) (WorkspaceAdmissionLedger, error) {
	if r == nil || r.db == nil || r.err != nil || id.IsZero() {
		return WorkspaceAdmissionLedger{}, models.ErrWorkspaceQuotaUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	filter := bson.M{"_id": admissionID(scope, id), "scope": scope, "scope_id": id, "profile": models.WorkspaceUsageProfile, "profile_hash": r.scopeHash(scope), "state": "initializing", "init_claim": bson.M{"$type": "objectId", "$ne": primitive.NilObjectID}}
	for attempt := 0; attempt < 50; attempt++ {
		n, err := r.db.Collection("workspace_admission_v1").CountDocuments(ctx, filter, options.Count().SetLimit(1))
		if err != nil {
			return WorkspaceAdmissionLedger{}, err
		}
		if n != 1 {
			return r.load(ctx, scope, id)
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return WorkspaceAdmissionLedger{}, ctx.Err()
		case <-timer.C:
		}
	}
	return r.load(ctx, scope, id)
}

func (r *WorkspaceAdmissionRepository) reserve(ctx context.Context, scope string, id primitive.ObjectID, family, key, digest string, resource primitive.ObjectID) (canonicalID primitive.ObjectID, finishCallback func(error), outcome error) {
	defer func() { outcome = admissionError(outcome) }()
	if key == "" || digest == "" || resource.IsZero() {
		return resource, nil, models.ErrWorkspaceQuotaUnavailable
	}
	hashedKey := quotaHash(family + ":" + key)
	hashedDigest := quotaHash(digest)
	for attempt := 0; attempt < 12; attempt++ {
		row, err := r.ensure(ctx, scope, id)
		if err != nil {
			return resource, nil, err
		}
		limit, known := row.Limits[family]
		if !known {
			return resource, nil, models.ErrWorkspaceQuotaUnavailable
		}
		for _, old := range row.Reservations {
			if old.Key == hashedKey {
				if old.Digest != hashedDigest || old.Family != family {
					return resource, nil, models.ErrWorkspaceQuotaConflict
				}
				canonical := old.ResourceID
				return canonical, func(outcome error) {
					if outcome == nil {
						_ = r.commit(ctx, scope, id, hashedKey, hashedDigest)
					}
				}, nil
			}
		}
		used := row.Counts[family]
		if used.Committed+used.Pending >= limit {
			return resource, nil, &models.WorkspaceQuotaExceeded{Family: family, Limit: limit}
		}
		if len(row.Reservations) >= models.WorkspaceUsageMaxReservations || row.Revision >= 9000000000000000 {
			return resource, nil, models.ErrWorkspaceQuotaUnavailable
		}
		oldRevision := row.Revision
		row.Reservations = append(row.Reservations, admissionReservation{Key: hashedKey, Digest: hashedDigest, Family: family, ResourceID: resource, State: "pending"})
		used.Pending++
		row.Counts[family] = used
		row.Revision++
		encoded, err := bson.Marshal(row)
		if err != nil || len(encoded) > models.WorkspaceUsageMaxBytes {
			return resource, nil, models.ErrWorkspaceQuotaUnavailable
		}
		result, err := r.db.Collection("workspace_admission_v1").ReplaceOne(ctx, bson.M{"_id": row.ID, "revision": oldRevision, "profile_hash": row.ProfileHash, "state": "ready", "$expr": admissionReadAvailable()}, row)
		if err != nil {
			return resource, nil, err
		}
		if result.MatchedCount == 1 {
			return resource, func(outcome error) {
				if outcome == nil {
					_ = r.commit(ctx, scope, id, hashedKey, hashedDigest)
				}
			}, nil
		}
	}
	return resource, nil, models.ErrWorkspaceQuotaUnavailable
}
func (r *WorkspaceAdmissionRepository) commit(ctx context.Context, scope string, id primitive.ObjectID, key, digest string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for attempt := 0; attempt < 12; attempt++ {
		row, err := r.load(ctx, scope, id)
		if err != nil {
			return err
		}
		found := false
		oldRevision := row.Revision
		for i, item := range row.Reservations {
			if item.Key != key {
				continue
			}
			if item.Digest != digest {
				return models.ErrWorkspaceQuotaConflict
			}
			if item.State == "committed" {
				return nil
			}
			item.State = "committed"
			row.Reservations[i] = item
			c := row.Counts[item.Family]
			c.Pending--
			c.Committed++
			row.Counts[item.Family] = c
			found = true
			break
		}
		if !found {
			return models.ErrWorkspaceQuotaUnavailable
		}
		if row.Revision >= 9000000000000000 {
			return models.ErrWorkspaceQuotaUnavailable
		}
		row.Revision++
		result, err := r.db.Collection("workspace_admission_v1").ReplaceOne(ctx, bson.M{"_id": row.ID, "revision": oldRevision, "profile_hash": row.ProfileHash, "$expr": admissionReadAvailable()}, row)
		if err != nil {
			return err
		}
		if result.MatchedCount == 1 {
			return nil
		}
	}
	return models.ErrWorkspaceQuotaUnavailable
}
func admissionReadAvailable() bson.M {
	return bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$read_claim.expires_at", time.Unix(0, 0)}}, "$$NOW"}}
}
func (r *WorkspaceAdmissionRepository) AcquireUsage(ctx context.Context, w, claim primitive.ObjectID) (models.WorkspaceUsageResponse, error) {
	row, err := r.ensure(ctx, "workspace", w)
	if err != nil {
		return models.WorkspaceUsageResponse{}, err
	}
	result, err := r.db.Collection("workspace_admission_v1").UpdateOne(ctx, bson.M{"_id": row.ID, "revision": row.Revision, "profile_hash": r.hash, "$expr": admissionReadAvailable()}, mongo.Pipeline{{{Key: "$set", Value: bson.M{"read_claim": bson.M{"id": claim, "expires_at": bson.M{"$add": bson.A{"$$NOW", 15000}}}}}}})
	if err != nil {
		return models.WorkspaceUsageResponse{}, err
	}
	if result.MatchedCount != 1 {
		return models.WorkspaceUsageResponse{}, models.ErrWorkspaceQuotaUnavailable
	}
	return r.Usage(ctx, w)
}
func (r *WorkspaceAdmissionRepository) ReleaseUsage(ctx context.Context, w, claim primitive.ObjectID) error {
	_, err := r.db.Collection("workspace_admission_v1").UpdateOne(ctx, bson.M{"_id": admissionID("workspace", w), "read_claim.id": claim}, bson.M{"$unset": bson.M{"read_claim": ""}})
	return err
}
func (r *WorkspaceAdmissionRepository) CheckUsage(ctx context.Context, w, claim primitive.ObjectID, revision int64) error {
	row, err := r.load(ctx, "workspace", w)
	if err != nil {
		return err
	}
	if row.Revision != revision || row.ReadClaim == nil || row.ReadClaim.ID != claim {
		return models.ErrWorkspaceQuotaUnavailable
	}
	n, err := r.db.Collection("workspace_admission_v1").CountDocuments(ctx, bson.M{"_id": row.ID, "read_claim.id": claim, "$expr": bson.M{"$gt": bson.A{"$read_claim.expires_at", "$$NOW"}}}, options.Count().SetLimit(1))
	if err != nil {
		return err
	}
	if n != 1 {
		return models.ErrWorkspaceQuotaUnavailable
	}
	return nil
}
func (r *WorkspaceRepository) CheckUsagePolicy(ctx context.Context, w, actor, claim primitive.ObjectID) error {
	n, err := r.collection.CountDocuments(ctx, bson.M{"_id": w, "build_publication.claim_id": claim, "build_publication.actor_id": actor, "$expr": bson.M{"$gt": bson.A{"$build_publication.expires_at", "$$NOW"}}}, options.Count().SetLimit(1))
	if err != nil {
		return err
	}
	if n != 1 {
		return models.ErrWorkspaceQuotaUnavailable
	}
	return nil
}
func (r *WorkspaceAdmissionRepository) Usage(ctx context.Context, w primitive.ObjectID) (response models.WorkspaceUsageResponse, outcome error) {
	defer func() { outcome = admissionError(outcome) }()
	row, err := r.ensure(ctx, "workspace", w)
	if err != nil {
		return models.WorkspaceUsageResponse{}, err
	}
	out := models.WorkspaceUsageResponse{SchemaVersion: "kubeorch.workspace-usage.v1", WorkspaceID: w, Profile: row.Profile, ProfileHash: row.ProfileHash, Revision: row.Revision, CapturedAt: time.Now().UTC().Truncate(time.Millisecond), ActivatedAt: row.ActivatedAt, Families: []models.WorkspaceQuotaFamily{}, Boundaries: []string{"metadata_admission_only", "activation_baseline_excludes_previously_deleted_history", "no_eviction_or_pending_expiry", "execution_rate_audit_storage_budgets_remaining"}}
	for family, limit := range row.Limits {
		n := row.Counts[family]
		remaining := limit - n.Committed - n.Pending
		if remaining < 0 {
			remaining = 0
		}
		out.Families = append(out.Families, models.WorkspaceQuotaFamily{Family: family, Limit: limit, Committed: n.Committed, Pending: n.Pending, Remaining: remaining, OverLimit: n.Committed+n.Pending > limit})
	}
	sort.Slice(out.Families, func(i, j int) bool { return out.Families[i].Family < out.Families[j].Family })
	return out, nil
}

// AdmitMetadata is the concrete repository boundary. It never takes the
// workspace policy again, so existing service/internal publication fences nest
// safely. Unknown write outcomes retain pending capacity permanently.
func AdmitMetadata(ctx context.Context, coll *mongo.Collection, w primitive.ObjectID, family string, document any, existing bson.M) (finishCallback func(error), outcome error) {
	defer func() { outcome = admissionError(outcome) }()
	if coll == nil || w.IsZero() {
		return nil, models.ErrWorkspaceQuotaUnavailable
	}
	raw, err := bson.Marshal(document)
	if err != nil {
		return nil, err
	}
	var fields bson.M
	if bson.Unmarshal(raw, &fields) != nil {
		return nil, models.ErrWorkspaceQuotaUnavailable
	}
	id, ok := fields["_id"].(primitive.ObjectID)
	if !ok || id.IsZero() {
		return nil, models.ErrWorkspaceQuotaUnavailable
	}
	scope := "workspace"
	if family == "workspaces" {
		scope = "creator"
	}
	store := WorkspaceAdmissionStore(coll.Database())
	if _, err = store.ensure(ctx, scope, w); err != nil {
		return nil, err
	}
	if existing == nil {
		existing = bson.M{"_id": id, "workspace_id": w}
		if scope == "creator" {
			existing = bson.M{"_id": id, "created_by": w}
		}
	}
	if err = coll.FindOne(ctx, existing, options.FindOne().SetProjection(bson.M{"_id": 1})).Err(); err == nil {
		ledger, lookupErr := store.load(ctx, scope, w)
		if lookupErr != nil {
			return nil, lookupErr
		}
		for _, reservation := range ledger.Reservations {
			if reservation.Family == family && reservation.ResourceID == id {
				return func(outcome error) {
					if outcome == nil || mongo.IsDuplicateKeyError(outcome) {
						_ = store.commit(ctx, scope, w, reservation.Key, reservation.Digest)
					}
				}, nil
			}
		}
		return func(error) {}, nil
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, err
	}
	key := id.Hex()
	digest := key
	for _, field := range []string{"creation_key", "idempotency_key"} {
		if value, ok := fields[field].(string); ok && value != "" {
			actor := ""
			for _, name := range []string{"created_by", "actor_id", "user_id"} {
				if v, ok := fields[name].(primitive.ObjectID); ok && !v.IsZero() {
					actor = v.Hex()
					break
				}
			}
			key = actor + ":" + value
			break
		}
	}
	for _, field := range []string{"creation_hash", "request_hash", "input_hash"} {
		if value, ok := fields[field].(string); ok && value != "" {
			digest = value
			break
		}
	}
	if digest == id.Hex() {
		copy := bson.M{}
		for k, v := range fields {
			if k != "_id" && k != "created_at" && k != "updated_at" {
				copy[k] = v
			}
		}
		encoded, _ := json.Marshal(copy)
		digest = string(encoded)
	}
	canonical, finish, err := store.reserve(ctx, scope, w, family, key, digest, id)
	if err != nil {
		return nil, err
	}
	if canonical != id {
		value := reflect.ValueOf(document)
		if value.Kind() != reflect.Pointer || value.Elem().Kind() != reflect.Struct {
			return nil, models.ErrWorkspaceQuotaUnavailable
		}
		field := value.Elem().FieldByName("ID")
		if !field.IsValid() || !field.CanSet() || field.Type() != reflect.TypeOf(canonical) {
			return nil, models.ErrWorkspaceQuotaUnavailable
		}
		field.Set(reflect.ValueOf(canonical))
		if workspace, ok := document.(*models.Workspace); ok {
			for i := range workspace.Memberships {
				workspace.Memberships[i].WorkspaceID = canonical
			}
		}
	}
	return func(outcome error) {
		if mongo.IsDuplicateKeyError(outcome) {
			filter := bson.M{"_id": canonical, "workspace_id": w}
			if scope == "creator" {
				filter = bson.M{"_id": canonical, "created_by": w}
			}
			if family == "build_publications" {
				filter = bson.M{"_id": canonical, "publication.workspace_id": w}
			}
			if coll.FindOne(ctx, filter).Err() == nil {
				outcome = nil
			}
		}
		finish(outcome)
	}, nil
}
func admissionError(err error) error {
	var exceeded *models.WorkspaceQuotaExceeded
	if err == nil || errors.As(err, &exceeded) || errors.Is(err, models.ErrWorkspaceQuotaConflict) {
		return err
	}
	return models.ErrWorkspaceQuotaUnavailable
}
func AdmissionWriteError(err error) error {
	if err == nil || mongo.IsDuplicateKeyError(err) || errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	return models.ErrWorkspaceQuotaUnavailable
}
