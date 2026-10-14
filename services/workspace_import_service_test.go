package services

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type importTestAccess struct {
	w, u  primitive.ObjectID
	role  models.MembershipRole
	rev   int64
	scope *models.ResourceAccessScope
}

func (a importTestAccess) WorkspaceID() primitive.ObjectID { return a.w }
func (a importTestAccess) UserID() primitive.ObjectID      { return a.u }
func (a importTestAccess) Role() models.MembershipRole     { return a.role }
func (a importTestAccess) AccessScopeRevision() int64      { return a.rev }
func (a importTestAccess) Restricted() bool                { return a.scope != nil }
func (a importTestAccess) AllowsNamespace(e primitive.ObjectID, ns string) bool {
	return a.scope.AllowsNamespace(e, ns)
}
func importServiceFixture(t *testing.T) (*WorkspaceImportService, *mongo.Database, *extensionTestMemberships, importTestAccess, primitive.ObjectID) {
	t.Helper()
	uri := os.Getenv("IMPORT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set IMPORT_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(t.Context(), nil))
	db := client.Database("import_service_" + primitive.NewObjectID().Hex())
	oldE, oldA := database.EnvironmentColl, database.ApplicationColl
	database.EnvironmentColl, database.ApplicationColl = db.Collection("environments"), db.Collection("applications")
	t.Cleanup(func() {
		database.EnvironmentColl, database.ApplicationColl = oldE, oldA
		ctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	_, err = db.Collection("applications").Indexes().CreateOne(t.Context(), mongo.IndexModel{Keys: bson.D{{Key: "workspace_id", Value: 1}, {Key: "created_by", Value: 1}, {Key: "creation_key", Value: 1}}, Options: options.Index().SetUnique(true)})
	require.NoError(t, err)
	a := importTestAccess{w: primitive.NewObjectID(), u: primitive.NewObjectID(), role: models.MembershipRoleOwner}
	env := primitive.NewObjectID()
	_, err = db.Collection("environments").InsertOne(t.Context(), models.Environment{ID: env, WorkspaceID: a.w, Name: "test", CreatedBy: a.u})
	require.NoError(t, err)
	m := &extensionTestMemberships{memberships: map[ExtensionScope]models.Membership{{a.w, a.u}: {ID: primitive.NewObjectID(), WorkspaceID: a.w, UserID: a.u, Role: a.role, Status: models.MembershipStatusActive}}, busy: map[primitive.ObjectID]primitive.ObjectID{}}
	cipher, err := NewAESCredentialCipher([]byte(strings.Repeat("i", 32)))
	require.NoError(t, err)
	domain := repositories.NewEnvironmentApplicationRepository()
	s := &WorkspaceImportService{Jobs: repositories.NewWorkspaceImportRepository(t.Context(), db.Collection("import_sessions")), Memberships: m, Environments: domain, Applications: NewEnvironmentApplicationService(domain), Cipher: cipher, Decryptor: cipher, Analyzer: NewWorkspaceImportAnalyzer()}
	// Individual acceptance cases claim explicitly to observe durable transitions.
	s.once.Do(func() {})
	return s, db, m, a, env
}
func importServiceRequest(e primitive.ObjectID) models.StartWorkspaceImportRequest {
	return models.StartWorkspaceImportRequest{EnvironmentID: e.Hex(), Namespace: "test", FileName: "compose.yml", FileContent: "# PRIVATE_SOURCE_MARKER\nservices:\n  web:\n    image: nginx:1.27\n    ports: [80]\n"}
}
func TestMongoImportServiceEncryptsInputAndCreatesOneReviewedApplication(t *testing.T) {
	s, db, m, a, e := importServiceFixture(t)
	ctx := t.Context()
	req := importServiceRequest(e)
	key := uuid.NewString()
	first, replayed, err := s.Start(ctx, a, req, key)
	require.NoError(t, err)
	require.False(t, replayed)
	require.Equal(t, "queued", first.Status)
	raw, err := db.Collection("import_sessions").FindOne(ctx, bson.M{"_id": mustImportID(t, first.ID)}).DecodeBytes()
	require.NoError(t, err)
	require.NotContains(t, string(raw), "PRIVATE_SOURCE_MARKER")
	firstJSON, err := json.Marshal(first)
	require.NoError(t, err)
	require.NotContains(t, string(firstJSON), "PRIVATE_SOURCE_MARKER")
	replay, yes, err := s.Start(ctx, a, req, key)
	require.NoError(t, err)
	require.True(t, yes)
	require.Equal(t, first.ID, replay.ID)
	changed := req
	changed.Namespace = "different"
	_, _, err = s.Start(ctx, a, changed, key)
	require.ErrorIs(t, err, repositories.ErrImportConflict)
	_, _, err = s.Start(ctx, a, req, uuid.NewString())
	require.ErrorIs(t, err, repositories.ErrImportConflict)
	claim, err := s.Jobs.Claim(ctx, "service-worker")
	require.NoError(t, err)
	s.run(claim)
	completed, err := s.Get(ctx, a, mustImportID(t, first.ID))
	require.NoError(t, err)
	require.Equal(t, "completed", completed.Status)
	require.NotNil(t, completed.Analysis)
	require.Len(t, completed.Analysis.DraftManifests, 2)
	stored, err := s.Jobs.Get(ctx, a.w, claim.ID)
	require.NoError(t, err)
	require.Empty(t, stored.EncryptedInput)
	require.ErrorIs(t, s.Jobs.Complete(ctx, claim, stored.Analysis), repositories.ErrImportConflict)
	draftKey := uuid.NewString()
	draftReq := models.WorkspaceImportDraftRequest{Name: "reviewed draft", Description: "manual review", AnalysisDigest: completed.Analysis.Digest}
	app, current, yes, err := s.Draft(ctx, a, claim.ID, draftReq, draftKey, completed.Revision)
	require.NoError(t, err)
	require.False(t, yes)
	require.Equal(t, app.ID, current.DraftApplicationID)
	require.Equal(t, e.Hex(), app.EnvironmentID)
	require.Equal(t, models.ApplicationStatusDraft, app.Status)
	again, _, yes, err := s.Draft(ctx, a, claim.ID, draftReq, draftKey, completed.Revision)
	require.NoError(t, err)
	require.True(t, yes)
	require.Equal(t, app.ID, again.ID)
	admin := importTestAccess{w: a.w, u: primitive.NewObjectID(), role: models.MembershipRoleAdmin}
	m.memberships[ExtensionScope{admin.w, admin.u}] = models.Membership{ID: primitive.NewObjectID(), WorkspaceID: admin.w, UserID: admin.u, Role: admin.role, Status: models.MembershipStatusActive}
	_, _, _, err = s.Draft(ctx, admin, claim.ID, draftReq, uuid.NewString(), current.Revision)
	require.ErrorIs(t, err, repositories.ErrImportConflict)
	count, err := db.Collection("applications").CountDocuments(ctx, bson.M{})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	var persisted models.Application
	require.NoError(t, db.Collection("applications").FindOne(ctx, bson.M{"_id": mustImportID(t, app.ID)}).Decode(&persisted))
	require.Equal(t, a.u, persisted.CreatedBy)
	require.Equal(t, "import-draft:"+claim.ID.Hex(), persisted.CreationKey)
	state, err := validateDesiredState(persisted.DesiredState)
	require.NoError(t, err)
	require.True(t, admin.AllowsNamespace(e, "test"))
	nodes, ok := state["nodes"].([]any)
	require.True(t, ok)
	require.Len(t, nodes, 2)
}
func mustImportID(t *testing.T, value string) primitive.ObjectID {
	t.Helper()
	id, err := primitive.ObjectIDFromHex(value)
	require.NoError(t, err)
	return id
}
func TestMongoImportServiceCurrentReadsAndOriginalOwnerReanalysis(t *testing.T) {
	s, db, m, a, e := importServiceFixture(t)
	ctx := t.Context()
	legacy := primitive.NewObjectID()
	foreign := primitive.NewObjectID()
	for _, record := range []bson.M{{"_id": legacy, "user_id": a.u, "created_at": time.Now(), "analysis": bson.M{"password": "LEGACY_PRIVATE_MARKER"}, "url": "LEGACY_PRIVATE_MARKER", "error_message": "LEGACY_PRIVATE_MARKER"}, {"_id": foreign, "user_id": primitive.NewObjectID(), "created_at": time.Now()}} {
		_, err := db.Collection("import_sessions").InsertOne(ctx, record)
		require.NoError(t, err)
	}
	// Initialize another instance to normalize only the unassigned sentinel.
	s.Jobs = repositories.NewWorkspaceImportRepository(ctx, db.Collection("import_sessions"))
	rows, err := s.Legacy(ctx, a)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, legacy.Hex(), rows[0].ID)
	migration := models.MigrateWorkspaceImportRequest{LegacyID: foreign.Hex(), StartWorkspaceImportRequest: importServiceRequest(e)}
	_, _, err = s.Migrate(ctx, a, migration, uuid.NewString(), 0)
	require.ErrorIs(t, err, repositories.ErrImportConflict)
	migration.LegacyID = legacy.Hex()
	key := uuid.NewString()
	first, _, err := s.Migrate(ctx, a, migration, key, 0)
	require.NoError(t, err)
	require.Equal(t, legacy.Hex(), first.ID)
	_, yes, err := s.Migrate(ctx, a, migration, key, 0)
	require.NoError(t, err)
	require.True(t, yes)
	raw, err := db.Collection("import_sessions").FindOne(ctx, bson.M{"_id": legacy}).DecodeBytes()
	require.NoError(t, err)
	require.NotContains(t, string(raw), "LEGACY_PRIVATE_MARKER")
	scoped := importTestAccess{w: a.w, u: primitive.NewObjectID(), role: models.MembershipRoleViewer, rev: 1, scope: &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"test"}}}}}
	m.memberships[ExtensionScope{scoped.w, scoped.u}] = models.Membership{ID: primitive.NewObjectID(), WorkspaceID: scoped.w, UserID: scoped.u, Role: scoped.role, Status: models.MembershipStatusActive, AccessScopeRevision: 1, AccessScope: scoped.scope}
	_, err = s.Get(ctx, scoped, legacy)
	require.NoError(t, err)
	jobs, _, err := s.List(ctx, scoped, 25, "")
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	_, _, err = s.Cancel(ctx, scoped, legacy, uuid.NewString(), 1)
	require.ErrorIs(t, err, ErrImportAuthorization)
	forbidden := scoped
	forbidden.scope = &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"other"}}}}
	member := m.memberships[ExtensionScope{scoped.w, scoped.u}]
	member.AccessScope = forbidden.scope
	member.AccessScopeRevision = 2
	m.memberships[ExtensionScope{scoped.w, scoped.u}] = member
	_, err = s.Get(ctx, scoped, legacy)
	require.ErrorIs(t, err, ErrImportAuthorization)
	forbidden.rev = 2
	_, err = s.Get(ctx, forbidden, legacy)
	require.ErrorIs(t, err, ErrImportAuthorization)
	jobs, _, err = s.List(ctx, forbidden, 25, "")
	require.NoError(t, err)
	require.Empty(t, jobs)
	disabled := m.memberships[ExtensionScope{a.w, a.u}]
	disabled.Status = models.MembershipStatusDisabled
	m.memberships[ExtensionScope{a.w, a.u}] = disabled
	_, err = s.Get(ctx, a, legacy)
	require.ErrorIs(t, err, ErrImportAuthorization)
}

type blockingImportAnalyzer struct {
	*WorkspaceImportAnalyzer
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (a *blockingImportAnalyzer) Analyze(ctx context.Context, input models.WorkspaceImportInput) (*models.WorkspaceImportAnalysis, error) {
	a.once.Do(func() { close(a.entered) })
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-a.release:
		return a.WorkspaceImportAnalyzer.Analyze(ctx, input)
	}
}
func TestMongoImportWorkerCancellationAndDemotionPreventCompletion(t *testing.T) {
	for _, cancelJob := range []bool{true, false} {
		t.Run(map[bool]string{true: "other instance cancellation", false: "current role demotion"}[cancelJob], func(t *testing.T) {
			s, db, m, a, e := importServiceFixture(t)
			block := &blockingImportAnalyzer{WorkspaceImportAnalyzer: NewWorkspaceImportAnalyzer(), entered: make(chan struct{}), release: make(chan struct{})}
			s.Analyzer = block
			first, _, err := s.Start(t.Context(), a, importServiceRequest(e), uuid.NewString())
			require.NoError(t, err)
			claim, err := s.Jobs.Claim(t.Context(), "blocked-worker")
			require.NoError(t, err)
			done := make(chan struct{})
			go func() { s.run(claim); close(done) }()
			select {
			case <-block.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("worker did not enter analyzer")
			}
			if cancelJob {
				other := &WorkspaceImportService{Jobs: repositories.NewWorkspaceImportRepository(t.Context(), db.Collection("import_sessions")), Memberships: s.Memberships, Environments: s.Environments, Applications: s.Applications, Cipher: s.Cipher, Decryptor: s.Decryptor, Analyzer: s.Analyzer}
				_, _, err = other.Cancel(t.Context(), a, claim.ID, uuid.NewString(), claim.Revision)
				require.NoError(t, err)
			} else {
				m.mu.Lock()
				row := m.memberships[ExtensionScope{a.w, a.u}]
				row.Role = models.MembershipRoleViewer
				m.memberships[ExtensionScope{a.w, a.u}] = row
				m.mu.Unlock()
			}
			close(block.release)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("worker failed to settle")
			}
			job, err := s.Jobs.Get(t.Context(), a.w, mustImportID(t, first.ID))
			require.NoError(t, err)
			require.Nil(t, job.Analysis)
			require.False(t, job.Active)
			require.Empty(t, job.EncryptedInput)
			if cancelJob {
				require.Equal(t, "cancelled", job.Status)
			} else {
				require.Equal(t, "authorization_changed", job.FailureCode)
			}
		})
	}
}

type importLostApplication struct {
	ImportApplicationService
	lost bool
}

func (s *importLostApplication) CreateApplication(ctx context.Context, u, w, e primitive.ObjectID, r models.CreateApplicationRequest, k string) (models.ApplicationResponse, bool, error) {
	app, replay, err := s.ImportApplicationService.CreateApplication(ctx, u, w, e, r, k)
	if err == nil && !s.lost {
		s.lost = true
		return models.ApplicationResponse{}, false, errors.New("connection outcome unknown after actual insert")
	}
	return app, replay, err
}
func TestMongoImportDraftLostWriteConvergesAfterClaimExpiry(t *testing.T) {
	s, db, m, a, e := importServiceFixture(t)
	first, _, err := s.Start(t.Context(), a, importServiceRequest(e), uuid.NewString())
	require.NoError(t, err)
	claim, err := s.Jobs.Claim(t.Context(), "worker")
	require.NoError(t, err)
	s.run(claim)
	completed, err := s.Get(t.Context(), a, mustImportID(t, first.ID))
	require.NoError(t, err)
	s.Applications = &importLostApplication{ImportApplicationService: s.Applications}
	req := models.WorkspaceImportDraftRequest{Name: "one draft", AnalysisDigest: completed.Analysis.Digest}
	key := uuid.NewString()
	_, _, _, err = s.Draft(t.Context(), a, claim.ID, req, key, completed.Revision)
	require.Error(t, err)
	require.False(t, m.busy[a.w].IsZero(), "ambiguous insert must retain policy fence")
	count, err := db.Collection("applications").CountDocuments(t.Context(), bson.M{})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	// Simulate Mongo-clock expiry after the injected lost response, not rollback.
	_, err = db.Collection("import_sessions").UpdateOne(t.Context(), bson.M{"_id": claim.ID}, bson.M{"$set": bson.M{"draft_receipt.claim_until": time.Now().Add(-time.Minute)}})
	require.NoError(t, err)
	m.mu.Lock()
	delete(m.busy, a.w)
	m.mu.Unlock()
	app, result, replayed, err := s.Draft(t.Context(), a, claim.ID, req, key, completed.Revision)
	require.NoError(t, err)
	require.True(t, replayed)
	require.Equal(t, app.ID, result.DraftApplicationID)
	count, err = db.Collection("applications").CountDocuments(t.Context(), bson.M{})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
}
func TestImportPolicyFenceRetainsUncertainWrites(t *testing.T) {
	a := importTestAccess{w: primitive.NewObjectID(), u: primitive.NewObjectID(), role: models.MembershipRoleOwner}
	for _, outcome := range []error{nil, repositories.ErrImportConflict, context.Canceled, errors.New("network write uncertain")} {
		m := &extensionTestMemberships{memberships: map[ExtensionScope]models.Membership{{a.w, a.u}: {ID: primitive.NewObjectID(), WorkspaceID: a.w, UserID: a.u, Role: a.role, Status: models.MembershipStatusActive}}, busy: map[primitive.ObjectID]primitive.ObjectID{}}
		s := WorkspaceImportService{Memberships: m}
		_, release, err := s.beginActor(t.Context(), a.w, a.u)
		require.NoError(t, err)
		release(outcome)
		require.Equal(t, !importDefinitive(outcome), !m.busy[a.w].IsZero())
	}
}

func TestMongoImportDraftFirstPublicationActorIsApplicationCreator(t *testing.T) {
	s, db, m, owner, env := importServiceFixture(t)
	first, _, err := s.Start(t.Context(), owner, importServiceRequest(env), uuid.NewString())
	require.NoError(t, err)
	claim, err := s.Jobs.Claim(t.Context(), "worker")
	require.NoError(t, err)
	s.run(claim)
	completed, err := s.Get(t.Context(), owner, mustImportID(t, first.ID))
	require.NoError(t, err)
	admin := importTestAccess{w: owner.w, u: primitive.NewObjectID(), role: models.MembershipRoleAdmin}
	m.memberships[ExtensionScope{admin.w, admin.u}] = models.Membership{ID: primitive.NewObjectID(), WorkspaceID: admin.w, UserID: admin.u, Role: admin.role, Status: models.MembershipStatusActive}
	request := models.WorkspaceImportDraftRequest{Name: "admin reviewed", AnalysisDigest: completed.Analysis.Digest}
	key := uuid.NewString()
	app, result, _, err := s.Draft(t.Context(), admin, claim.ID, request, key, completed.Revision)
	require.NoError(t, err)
	var stored models.Application
	require.NoError(t, db.Collection("applications").FindOne(t.Context(), bson.M{"_id": mustImportID(t, app.ID)}).Decode(&stored))
	require.Equal(t, admin.u, stored.CreatedBy)
	require.Equal(t, owner.u, claim.UserID)
	_, _, _, err = s.Draft(t.Context(), owner, claim.ID, request, uuid.NewString(), result.Revision)
	require.ErrorIs(t, err, repositories.ErrImportConflict)
	again, _, replay, err := s.Draft(t.Context(), admin, claim.ID, request, key, completed.Revision)
	require.NoError(t, err)
	require.True(t, replay)
	require.Equal(t, app.ID, again.ID)
	count, err := db.Collection("applications").CountDocuments(t.Context(), bson.M{})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
}

func TestImportPersistenceCannotLeakThroughGenericJSON(t *testing.T) {
	job := models.WorkspaceImportJob{EncryptedInput: "PRIVATE_ENCRYPTED_INPUT", LeaseToken: "PRIVATE_LEASE", CreationKey: "PRIVATE_OPERATION_KEY", Draft: &models.ImportDraftReceipt{Name: "PRIVATE_PUBLICATION_RESERVATION", Key: "PRIVATE_RECEIPT_KEY"}}
	raw, err := json.Marshal(job)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "PRIVATE_")
	require.JSONEq(t, `{}`, string(raw))
}
