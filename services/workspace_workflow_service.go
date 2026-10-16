package services

import (
	"context"
	"crypto/sha256"
	"errors"
	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/bsonrw"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"strings"
	"time"
)

var ErrWorkflowConflict = errors.New("workflow changed or policy busy")
var ErrWorkflowBusy = errors.New("workflow policy in use")
var ErrWorkflowMigrationConflict = errors.New("legacy workflow requires operator reconciliation")
var ErrWorkflowSizeLimit = errors.New("workflow permanent history quota reached")
var ErrWorkflowInvalid = errors.New("unsupported workflow saved definition")
var ErrWorkflowAuthorization = errors.New("current workflow authority required")
var ErrWorkflowUnavailable = errors.New("workflow saved definition unavailable")

const workflowBSONBudget = 12 << 20

// A minimal terminal archive adds one fixed-size receipt, archived_at and a
// slightly longer status. Reserve considerably more than their encoded size.
const workflowArchiveHeadroom = 1024

// Existing persisted leases deliberately remain untouched. Retired adapters
// cannot acquire new leases or use elapsed time as proof a process has stopped.
func LegacyWorkflowFilter(filter bson.M) bson.M {
	filter["workspace_id"] = bson.M{"$in": bson.A{nil, primitive.NilObjectID}}
	return filter
}
func AcquireLegacyWorkflowOperation(context.Context, primitive.ObjectID, primitive.ObjectID) (func(), error) {
	return nil, ErrLegacyWorkflowRetired
}
func AcquireLegacyWorkflowRead(context.Context, primitive.ObjectID, primitive.ObjectID) (func(), error) {
	return nil, ErrLegacyWorkflowRetired
}

type WorkspaceWorkflowService struct {
	Workflows    *mongo.Collection
	Versions     *mongo.Collection
	Runs         *mongo.Collection
	Memberships  DirectClusterMemberships
	Environments ImportEnvironmentStore
}

func NewWorkspaceWorkflowService() *WorkspaceWorkflowService {
	s := &WorkspaceWorkflowService{Workflows: database.WorkflowColl, Versions: database.WorkflowVersionColl, Runs: database.WorkflowRunColl}
	if database.WorkspaceColl != nil {
		s.Memberships = repositories.NewWorkspaceRepository()
	}
	if database.EnvironmentColl != nil {
		s.Environments = repositories.NewEnvironmentApplicationRepository()
	}
	return s
}
func (s *WorkspaceWorkflowService) authorize(ctx context.Context, a ImportAccess, write bool) (models.Membership, error) {
	if s == nil || s.Workflows == nil || s.Versions == nil || s.Runs == nil || s.Memberships == nil || s.Environments == nil {
		return models.Membership{}, ErrWorkflowUnavailable
	}
	if a == nil || a.WorkspaceID().IsZero() || a.UserID().IsZero() {
		return models.Membership{}, ErrWorkflowAuthorization
	}
	m, found, err := s.Memberships.FindMembership(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return m, err
	}
	if !found || m.ID.IsZero() || m.WorkspaceID != a.WorkspaceID() || m.UserID != a.UserID() || m.Status != models.MembershipStatusActive || !m.Role.IsValid() || m.Role != a.Role() || m.AccessScopeRevision != a.AccessScopeRevision() || m.AccessScope.Validate() != nil || write && !m.Role.AllowsScope("workflows:write") {
		return m, ErrWorkflowAuthorization
	}
	if original, ok := a.(interface{ MembershipID() primitive.ObjectID }); ok && original.MembershipID() != m.ID {
		return m, ErrWorkflowAuthorization
	}
	return m, nil
}
func (s *WorkspaceWorkflowService) begin(ctx context.Context, a ImportAccess, write bool) (context.Context, models.Membership, func(error), error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	m, err := s.authorize(ctx, a, write)
	if err != nil {
		cancel()
		return ctx, m, nil, err
	}
	claim := primitive.NewObjectID()
	if _, err = s.Memberships.AcquireInboxPolicy(ctx, m, claim); err != nil {
		cancel()
		return ctx, m, nil, ErrWorkflowBusy
	}
	return ctx, m, func(outcome error) {
		defer cancel()
		if ctx.Err() != nil || !workflowDefinitive(outcome) {
			return
		}
		clean, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		_ = s.Memberships.ReleaseBuildPublicationPolicy(clean, a.WorkspaceID(), claim)
	}, nil
}
func workflowDefinitive(err error) bool {
	return err == nil || errors.Is(err, mongo.ErrNoDocuments) || errors.Is(err, ErrWorkflowConflict) || errors.Is(err, ErrWorkflowBusy) || errors.Is(err, ErrWorkflowMigrationConflict) || errors.Is(err, ErrWorkflowInvalid) || errors.Is(err, ErrWorkflowAuthorization) || errors.Is(err, ErrWorkflowSizeLimit) || errors.Is(err, ErrWorkflowUnavailable) || errors.Is(err, ErrLegacyWorkflowRetired)
}
func workflowScope(f bson.M, scope *models.ResourceAccessScope) {
	if scope == nil {
		return
	}
	allowed := bson.A{}
	for _, g := range scope.Environments {
		id, err := primitive.ObjectIDFromHex(g.EnvironmentID)
		if err == nil {
			allowed = append(allowed, bson.M{"environment_id": id, "namespace": bson.M{"$in": g.Namespaces}})
		}
	}
	if len(allowed) == 0 {
		f["_id"] = primitive.NilObjectID
	} else {
		f["$or"] = allowed
	}
}
func workflowFilter(w, id primitive.ObjectID, scope *models.ResourceAccessScope) bson.M {
	f := bson.M{"workspace_id": w, "schema_version": 2}
	if !id.IsZero() {
		f["_id"] = id
	}
	workflowScope(f, scope)
	return f
}
func (s *WorkspaceWorkflowService) find(ctx context.Context, w, id primitive.ObjectID, scope *models.ResourceAccessScope) (models.WorkspaceWorkflowDocument, error) {
	var row models.WorkspaceWorkflowDocument
	f := workflowFilter(w, id, scope)
	f["$expr"] = bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, int64(workflowBSONBudget)}}
	raw, err := s.Workflows.FindOne(ctx, f).Raw()
	if errors.Is(err, mongo.ErrNoDocuments) {
		delete(f, "$expr")
		probe := s.Workflows.FindOne(ctx, f, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
		if probe == nil {
			return row, ErrWorkflowUnavailable
		}
		if !errors.Is(probe, mongo.ErrNoDocuments) {
			return row, probe
		}
	}
	if err != nil {
		return row, err
	}
	decoder, err := bson.NewDecoder(bsonrw.NewBSONDocumentReader(raw))
	if err != nil {
		return row, err
	}
	decoder.DefaultDocumentM()
	if err = decoder.Decode(&row); err != nil {
		return row, ErrWorkflowUnavailable
	}
	row.Nodes, row.Edges, err = NormalizeWorkspaceWorkflowGraph(row.Nodes, row.Edges, row.Namespace)
	if err != nil {
		return row, ErrWorkflowUnavailable
	}
	for i := range row.Versions {
		row.Versions[i].Nodes, row.Versions[i].Edges, err = NormalizeWorkspaceWorkflowGraph(row.Versions[i].Nodes, row.Versions[i].Edges, row.Namespace)
		if err != nil {
			return row, ErrWorkflowUnavailable
		}
	}
	if err = validWorkspaceWorkflow(row); err != nil {
		return row, err
	}
	return row, nil
}
func workflowText(s string, limit int, nonempty bool) bool {
	return len(s) <= limit && wfString(s) && (!nonempty || s != "" && s == strings.TrimSpace(s))
}
func workflowBudget(row models.WorkspaceWorkflowDocument) error {
	encoded, err := bson.Marshal(row)
	if err != nil {
		return ErrWorkflowInvalid
	}
	budget := workflowBSONBudget
	if row.ArchivedAt == nil {
		budget -= workflowArchiveHeadroom
	}
	if len(encoded) > budget {
		return ErrWorkflowSizeLimit
	}
	return nil
}
func validWorkspaceWorkflow(row models.WorkspaceWorkflowDocument) error {
	if row.ID.IsZero() || row.WorkspaceID.IsZero() || row.EnvironmentID.IsZero() || row.OwnerID.IsZero() || row.SchemaVersion != 2 || !workflowText(row.Name, 200, true) || !workflowText(row.Description, 8192, false) || !validDirectDate(row.CreatedAt) || !validDirectDate(row.UpdatedAt) || row.UpdatedAt.Before(row.CreatedAt) || row.Revision < 1 || row.Revision > models.WorkspaceWorkflowReceiptLimit || len(row.Receipts) != int(row.Revision) || len(row.Versions) < 1 || len(row.Versions) > models.WorkspaceWorkflowVersionLimit || row.CurrentVersion != len(row.Versions) {
		return ErrWorkflowUnavailable
	}
	if row.Status != models.WorkflowStatusDraft && row.Status != models.WorkflowStatusPublished && row.Status != models.WorkflowStatusArchived {
		return ErrWorkflowUnavailable
	}
	if (row.Status == models.WorkflowStatusArchived) != (row.ArchivedAt != nil) || row.ArchivedAt != nil && (!validDirectDate(*row.ArchivedAt) || !row.ArchivedAt.Equal(row.UpdatedAt)) {
		return ErrWorkflowUnavailable
	}
	_, _, err := NormalizeWorkspaceWorkflowGraph(row.Nodes, row.Edges, row.Namespace)
	if err != nil {
		return ErrWorkflowUnavailable
	}
	for i, v := range row.Versions {
		if v.ID.IsZero() || v.WorkspaceID != row.WorkspaceID || v.WorkflowID != row.ID || v.EnvironmentID != row.EnvironmentID || v.Namespace != row.Namespace || v.Version != i+1 || v.CreatedBy.IsZero() || !validDirectDate(v.CreatedAt) || v.CreatedAt.Before(row.CreatedAt) || v.CreatedAt.After(row.UpdatedAt) || !workflowText(v.Name, 200, false) || !workflowText(v.Tag, 100, false) || !workflowText(v.Description, 8192, false) || v.RestoredFrom != nil && (*v.RestoredFrom < 1 || *v.RestoredFrom >= v.Version) {
			return ErrWorkflowUnavailable
		}
		_, _, er := NormalizeWorkspaceWorkflowGraph(v.Nodes, v.Edges, row.Namespace)
		if er != nil {
			return ErrWorkflowUnavailable
		}
	}
	seen := map[string]bool{}
	versionCounter := 1
	for i, r := range row.Receipts {
		if len(r.Key) != 64 || !buildCommit.MatchString(r.Key) || len(r.Digest) != 64 || !buildCommit.MatchString(r.Digest) || r.ActorID.IsZero() || r.Revision != int64(i+1) || seen[r.Key] || r.Version < 0 || r.Version > row.CurrentVersion {
			return ErrWorkflowUnavailable
		}
		if i == 0 {
			if r.Operation != "create" && r.Operation != "migrate" && r.Operation != "clone" || r.ActorID != row.OwnerID || r.Version != 1 {
				return ErrWorkflowUnavailable
			}
		} else {
			switch r.Operation {
			case "update", "archive", "snapshot", "version_metadata", "restore":
			default:
				return ErrWorkflowUnavailable
			}
			if (r.Operation == "snapshot" || r.Operation == "restore" || r.Operation == "version_metadata") && r.Version < 1 {
				return ErrWorkflowUnavailable
			}
			if r.Operation == "snapshot" || r.Operation == "restore" {
				versionCounter++
				if r.Version != versionCounter {
					return ErrWorkflowUnavailable
				}
			}
			if r.Operation == "version_metadata" && r.Version > versionCounter {
				return ErrWorkflowUnavailable
			}
			if (r.Operation == "update" || r.Operation == "archive") && r.Version != 0 {
				return ErrWorkflowUnavailable
			}
		}
		if r.Operation == "archive" && (i != len(row.Receipts)-1 || row.ArchivedAt == nil) {
			return ErrWorkflowUnavailable
		}
		seen[r.Key] = true
	}
	if versionCounter != row.CurrentVersion {
		return ErrWorkflowUnavailable
	}
	if (row.ArchivedAt != nil) != (row.Receipts[len(row.Receipts)-1].Operation == "archive") {
		return ErrWorkflowUnavailable
	}
	return workflowBudget(row)
}
func (s *WorkspaceWorkflowService) permitted(ctx context.Context, a ImportAccess, m models.Membership, row models.WorkspaceWorkflowDocument) error {
	if row.WorkspaceID != a.WorkspaceID() || !a.AllowsNamespace(row.EnvironmentID, row.Namespace) || !m.AccessScope.AllowsNamespace(row.EnvironmentID, row.Namespace) {
		return mongo.ErrNoDocuments
	}
	env, err := s.Environments.GetEnvironment(ctx, row.WorkspaceID, row.EnvironmentID)
	if errors.Is(err, repositories.ErrEnvironmentNotFound) {
		return mongo.ErrNoDocuments
	}
	if err != nil {
		return err
	}
	if env == nil || env.ID != row.EnvironmentID || env.WorkspaceID != row.WorkspaceID {
		return mongo.ErrNoDocuments
	}
	return nil
}
func workflowMetadata(row models.WorkspaceWorkflowDocument, a ImportAccess) models.WorkspaceWorkflowMetadata {
	return models.WorkspaceWorkflowMetadata{ID: row.ID, WorkspaceID: row.WorkspaceID, EnvironmentID: row.EnvironmentID, Namespace: row.Namespace, Revision: row.Revision, Name: row.Name, Description: row.Description, Status: row.Status, CurrentVersion: row.CurrentVersion, OwnerID: row.OwnerID, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, CanEdit: a.Role().AllowsScope("workflows:write") && row.ArchivedAt == nil}
}
func workflowResponse(row models.WorkspaceWorkflowDocument, a ImportAccess) models.WorkspaceWorkflowResponse {
	return models.WorkspaceWorkflowResponse{WorkspaceWorkflowMetadata: workflowMetadata(row, a), Nodes: row.Nodes, Edges: row.Edges}
}
func workflowOperation(a ImportAccess, key, op string, id primitive.ObjectID, expected int64, payload any) (models.WorkspaceWorkflowReceipt, error) {
	parsed, err := uuid.Parse(key)
	if err != nil || parsed == uuid.Nil || parsed.String() != key || expected < 0 || expected > models.WorkspaceWorkflowReceiptLimit {
		return models.WorkspaceWorkflowReceipt{}, ErrWorkflowInvalid
	}
	return models.WorkspaceWorkflowReceipt{Key: importHash(key), Digest: importHash(struct {
		W, U, Op, ID string
		Expected     int64
		Payload      any
	}{a.WorkspaceID().Hex(), a.UserID().Hex(), op, id.Hex(), expected, payload}), ActorID: a.UserID(), Operation: op}, nil
}
func workflowReplay(row models.WorkspaceWorkflowDocument, r models.WorkspaceWorkflowReceipt) (*models.WorkspaceWorkflowReceipt, error) {
	for _, old := range row.Receipts {
		if old.Key == r.Key {
			if old.ActorID == r.ActorID && old.Operation == r.Operation && old.Digest == r.Digest {
				copy := old
				return &copy, nil
			}
			return nil, ErrWorkflowConflict
		}
	}
	return nil, nil
}
func workflowNewID(a ImportAccess, key string) primitive.ObjectID {
	digest := sha256.Sum256([]byte("workflow:v2:" + a.WorkspaceID().Hex() + ":" + a.UserID().Hex() + ":" + key))
	var id primitive.ObjectID
	copy(id[:], digest[:12])
	return id
}
func newWorkspaceWorkflow(a ImportAccess, id, environment primitive.ObjectID, namespace, name, description string, nodes []models.WorkflowNode, edges []models.WorkflowEdge, r models.WorkspaceWorkflowReceipt) models.WorkspaceWorkflowDocument {
	now := time.Now().UTC().Truncate(time.Millisecond)
	r.Revision, r.Version = 1, 1
	initial := models.WorkspaceWorkflowSnapshot{ID: primitive.NewObjectID(), WorkspaceID: a.WorkspaceID(), WorkflowID: id, EnvironmentID: environment, Namespace: namespace, Version: 1, Nodes: nodes, Edges: edges, Description: "Initial version", CreatedAt: now, CreatedBy: a.UserID()}
	return models.WorkspaceWorkflowDocument{ID: id, WorkspaceID: a.WorkspaceID(), EnvironmentID: environment, Namespace: namespace, SchemaVersion: 2, OwnerID: a.UserID(), Revision: 1, Name: name, Description: description, Status: models.WorkflowStatusDraft, Nodes: nodes, Edges: edges, CurrentVersion: 1, Versions: []models.WorkspaceWorkflowSnapshot{initial}, Receipts: []models.WorkspaceWorkflowReceipt{r}, CreatedAt: now, UpdatedAt: now}
}
func (s *WorkspaceWorkflowService) quota(ctx context.Context, w primitive.ObjectID, extra bool) error {
	count, err := s.Workflows.CountDocuments(ctx, bson.M{"workspace_id": w}, options.Count().SetLimit(models.WorkspaceWorkflowLifetimeLimit+1))
	if err != nil {
		return err
	}
	if count > models.WorkspaceWorkflowLifetimeLimit || extra && count >= models.WorkspaceWorkflowLifetimeLimit {
		return ErrWorkflowSizeLimit
	}
	return nil
}
func (s *WorkspaceWorkflowService) swap(ctx context.Context, old, row models.WorkspaceWorkflowDocument) error {
	if err := validWorkspaceWorkflow(row); err != nil {
		return err
	}
	f := workflowFilter(old.WorkspaceID, old.ID, nil)
	f["storage_revision"] = old.Revision
	f["archived_at"] = nil
	res, err := s.Workflows.ReplaceOne(ctx, f, row)
	if err != nil {
		return err
	}
	if res.MatchedCount != 1 {
		return ErrWorkflowConflict
	}
	return nil
}
func workflowNext(row *models.WorkspaceWorkflowDocument, r models.WorkspaceWorkflowReceipt, archive bool) error {
	if row.ArchivedAt != nil || row.Revision >= models.WorkspaceWorkflowReceiptLimit || !archive && row.Revision >= models.WorkspaceWorkflowReceiptLimit-1 {
		return ErrWorkflowSizeLimit
	}
	row.Revision++
	row.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	if row.UpdatedAt.Before(row.CreatedAt) {
		return ErrWorkflowUnavailable
	}
	r.Revision = row.Revision
	row.Receipts = append(row.Receipts, r)
	if archive {
		row.Status = models.WorkflowStatusArchived
		at := row.UpdatedAt
		row.ArchivedAt = &at
	}
	return nil
}

func (s *WorkspaceWorkflowService) Get(ctx context.Context, a ImportAccess, id primitive.ObjectID) (out models.WorkspaceWorkflowResponse, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return out, err
	}
	defer func() { finish(outcome) }()
	row, err := s.find(ctx, a.WorkspaceID(), id, m.AccessScope)
	if err != nil {
		return out, err
	}
	if err = s.permitted(ctx, a, m, row); err != nil {
		return out, err
	}
	_, err = s.authorize(ctx, a, false)
	return workflowResponse(row, a), err
}
func (s *WorkspaceWorkflowService) History(ctx context.Context, a ImportAccess, id primitive.ObjectID) (out []models.WorkspaceWorkflowSnapshot, outcome error) {
	ctx, m, finish, err := s.begin(ctx, a, false)
	if err != nil {
		return nil, err
	}
	defer func() { finish(outcome) }()
	row, err := s.find(ctx, a.WorkspaceID(), id, m.AccessScope)
	if err != nil {
		return nil, err
	}
	if err = s.permitted(ctx, a, m, row); err != nil {
		return nil, err
	}
	_, err = s.authorize(ctx, a, false)
	return row.Versions, err
}
