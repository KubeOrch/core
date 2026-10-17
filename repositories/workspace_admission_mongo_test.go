package repositories

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/utils/config"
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

func admissionMongo(t *testing.T) (*mongo.Database, *WorkspaceAdmissionRepository, primitive.ObjectID, primitive.ObjectID) {
	t.Helper()
	uri := os.Getenv("USAGE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set USAGE_TEST_MONGO_URI for standalone workspace admission tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(ctx, nil))
	db := client.Database("workspace_admission_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		require.NoError(t, db.Drop(c))
		require.NoError(t, client.Disconnect(c))
	})
	limits, hash, err := config.ParseWorkspaceQuotaLimits(`{"members":2,"environments":2,"applications":2,"api_tokens":2,"agent_registrations":2,"integrations":2,"artifacts":2,"releases":2,"plans":2,"build_jobs":2,"import_jobs":2,"build_publications":2,"desired_revisions":2,"inbox_recipients":2}`)
	require.NoError(t, err)
	r := &WorkspaceAdmissionRepository{db: db, limits: limits, hash: hash}
	admissionStores.Store(db, r)
	t.Cleanup(func() { admissionStores.Delete(db) })
	w, actor := primitive.NewObjectID(), primitive.NewObjectID()
	_, err = db.Collection("workspaces").InsertOne(ctx, models.Workspace{ID: w, CreatedBy: actor, OwnerCount: 1, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: actor, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive}}})
	require.NoError(t, err)
	_, err = r.Usage(ctx, w)
	require.NoError(t, err)
	return db, r, w, actor
}
func quotaExceeded(err error) bool {
	var cap *models.WorkspaceQuotaExceeded
	return errors.As(err, &cap)
}
func TestWorkspaceAdmissionMongoConcreteFamiliesFinalSlotAndReplay(t *testing.T) {
	for family := range models.DefaultWorkspaceQuotaLimits() {
		t.Run(family, func(t *testing.T) {
			db, store, w, actor := admissionMongo(t)
			ctx := t.Context()
			domain := NewAgentEvidenceEnvironmentRepository(db)
			artifact := &ArtifactReleaseRepository{artifacts: db.Collection("artifacts"), releases: db.Collection("releases"), applications: db.Collection("applications")}
			plans := &PlanApprovalRepository{plans: db.Collection("plans")}
			publications := &BuildPublicationRepository{receipts: db.Collection("build_publications"), revisions: db.Collection("build_desired_revisions"), artifacts: db.Collection("artifacts"), releases: db.Collection("releases"), plans: db.Collection("plans")}
			imports := NewWorkspaceImportRepository(ctx, db.Collection("import_sessions"))
			inbox := NewWorkspaceInboxRepository(ctx, db)
			create := func(id primitive.ObjectID) error {
				switch family {
				case "members":
					_, err := NewAgentEvidenceWorkspaceRepository(db).AddMembership(ctx, w, actor, models.Membership{ID: id, WorkspaceID: w, UserID: id, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive}, false)
					return err
				case "environments":
					return domain.CreateEnvironment(ctx, &models.Environment{ID: id, WorkspaceID: w, CreatedBy: actor, CreationKey: id.Hex(), CreationHash: id.Hex()})
				case "applications":
					return domain.CreateApplication(ctx, &models.Application{ID: id, WorkspaceID: w, CreatedBy: actor, CreationKey: id.Hex(), CreationHash: id.Hex()})
				case "api_tokens":
					return NewAPITokenRepositoryWithCollection(db.Collection("api_tokens")).Insert(ctx, models.APIToken{ID: id, WorkspaceID: w, UserID: actor})
				case "agent_registrations":
					return NewAgentRegistrationRepositoryWithDatabase(db).CreateRegistrationContext(ctx, models.AgentRegistration{ID: id, WorkspaceID: w})
				case "integrations":
					return NewIntegrationConnectionRepository(db.Collection("integration_connections")).Insert(ctx, models.IntegrationConnection{ID: id, WorkspaceID: w, CreatedBy: actor, IdempotencyKey: id.Hex(), RequestHash: id.Hex()})
				case "artifacts":
					return artifact.CreateArtifact(ctx, &models.Artifact{ID: id, WorkspaceID: w, CreatedBy: actor, CreationKey: id.Hex(), CreationHash: id.Hex(), IdentityHash: id.Hex()})
				case "releases":
					return artifact.CreateRelease(ctx, &models.Release{ID: id, WorkspaceID: w, CreatedBy: actor, CreationKey: id.Hex(), CreationHash: id.Hex()})
				case "plans":
					return plans.CreatePlan(ctx, &models.Plan{ID: id, WorkspaceID: w, CreatedBy: actor, CreationKey: id.Hex(), CreationHash: id.Hex()})
				case "build_jobs":
					return NewWorkspaceBuildRepository(db).Create(ctx, &models.WorkspaceBuildJob{ID: id, WorkspaceID: w, ActorID: actor, CreationKey: id.Hex(), CreationHash: id.Hex()})
				case "import_jobs":
					return imports.Create(ctx, &models.WorkspaceImportJob{ID: id, WorkspaceID: w, UserID: actor, SchemaVersion: 1, CreationKey: id.Hex(), CreationHash: id.Hex()})
				case "build_publications":
					_, err := publications.GetOrCreateReceipt(ctx, &models.BuildPublicationReceipt{ID: id, Publication: models.BuildPublication{WorkspaceID: w}, InputHash: id.Hex()})
					return err
				case "desired_revisions":
					return publications.PutDesiredRevision(ctx, &models.BuildDesiredRevision{ID: id, WorkspaceID: w})
				case "inbox_recipients":
					row := EmptyWorkspaceInboxState(w, id)
					row.Revision = 1
					return inbox.SaveState(ctx, row, 0)
				}
				panic("unhandled family")
			}
			first := primitive.NewObjectID()
			if family != "members" {
				require.NoError(t, create(first))
			}
			start := make(chan struct{})
			results := make(chan error, 2)
			var wg sync.WaitGroup
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() { defer wg.Done(); <-start; results <- create(primitive.NewObjectID()) }()
			}
			close(start)
			wg.Wait()
			close(results)
			pass, denied := 0, 0
			for err := range results {
				if err == nil {
					pass++
				} else {
					require.True(t, quotaExceeded(err), err)
					denied++
				}
			}
			require.Equal(t, 1, pass)
			require.Equal(t, 1, denied)
			usage, err := store.Usage(ctx, w)
			require.NoError(t, err)
			for _, f := range usage.Families {
				if f.Family == family {
					require.Equal(t, int64(2), f.Committed+f.Pending)
					require.Zero(t, f.Remaining)
				}
			}
			if family != "members" {
				_ = create(first)
				again, err := store.Usage(ctx, w)
				require.NoError(t, err)
				require.Equal(t, usage.Families, again.Families)
			}
		})
	}
}
func TestWorkspaceAdmissionMongoPendingRecoveryCanonicalIdentityAndNoCapacityReclaim(t *testing.T) {
	db, r, w, actor := admissionMongo(t)
	ctx := t.Context()
	env := &models.Environment{ID: primitive.NewObjectID(), WorkspaceID: w, CreatedBy: actor, CreationKey: "same-request", CreationHash: "payload"}
	finish, err := AdmitMetadata(ctx, db.Collection("environments"), w, "environments", env, nil)
	require.NoError(t, err)
	finish(errors.New("uncertain insert reply"))
	usage, err := r.Usage(ctx, w)
	require.NoError(t, err)
	var pending int64
	for _, f := range usage.Families {
		if f.Family == "environments" {
			pending = f.Pending
		}
	}
	require.Equal(t, int64(1), pending)
	candidate := *env
	candidate.ID = primitive.NewObjectID()
	require.NoError(t, NewAgentEvidenceEnvironmentRepository(db).CreateEnvironment(ctx, &candidate))
	require.Equal(t, env.ID, candidate.ID)
	changed := candidate
	changed.ID = primitive.NewObjectID()
	changed.CreationHash = "changed"
	_, err = AdmitMetadata(ctx, db.Collection("environments"), w, "environments", &changed, nil)
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaConflict)
	require.NoError(t, NewAgentEvidenceEnvironmentRepository(db).CreateEnvironment(ctx, &models.Environment{ID: primitive.NewObjectID(), WorkspaceID: w, CreatedBy: actor, CreationKey: "second", CreationHash: "second"}))
	_, err = db.Collection("environments").DeleteOne(ctx, bson.M{"_id": candidate.ID})
	require.NoError(t, err)
	require.True(t, quotaExceeded(NewAgentEvidenceEnvironmentRepository(db).CreateEnvironment(ctx, &models.Environment{ID: primitive.NewObjectID(), WorkspaceID: w, CreatedBy: actor, CreationKey: "third", CreationHash: "third"})))
}
func TestWorkspaceAdmissionMongoBaselineArchivedRowsProfileAndCorruption(t *testing.T) {
	db, r, w, _ := admissionMongo(t)
	ctx := t.Context()
	other := primitive.NewObjectID()
	_, err := db.Collection("applications").InsertMany(ctx, []any{bson.M{"_id": primitive.NewObjectID(), "workspace_id": other, "archived_at": time.Now()}, bson.M{"_id": primitive.NewObjectID(), "workspace_id": other}, bson.M{"_id": primitive.NewObjectID(), "workspace_id": other}})
	require.NoError(t, err)
	usage, err := r.Usage(ctx, other)
	require.NoError(t, err)
	for _, f := range usage.Families {
		if f.Family == "applications" {
			require.Equal(t, int64(3), f.Committed)
			require.True(t, f.OverLimit)
			require.Zero(t, f.Remaining)
		}
	}
	different := *r
	different.hash = strings.Repeat("a", 64)
	_, err = different.Usage(ctx, w)
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	_, err = db.Collection("workspace_admission_v1").UpdateOne(ctx, bson.M{"_id": admissionID("workspace", w)}, bson.M{"$set": bson.M{"counts.applications.pending": nil}})
	require.NoError(t, err)
	_, err = r.Usage(ctx, w)
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	_, err = db.Collection("workspace_admission_v1").UpdateOne(ctx, bson.M{"_id": admissionID("workspace", other)}, bson.M{"$set": bson.M{"padding": strings.Repeat("x", 3*1024*1024)}})
	require.NoError(t, err)
	_, err = r.Usage(ctx, other)
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
}
func TestWorkspaceAdmissionMongoUsageReadFenceAndCreatorCap(t *testing.T) {
	db, r, w, actor := admissionMongo(t)
	ctx := t.Context()
	claim := primitive.NewObjectID()
	usage, err := r.AcquireUsage(ctx, w, claim)
	require.NoError(t, err)
	_, _, err = r.reserve(ctx, "workspace", w, "applications", "blocked", "payload", primitive.NewObjectID())
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	require.NoError(t, r.CheckUsage(ctx, w, claim, usage.Revision))
	require.NoError(t, r.ReleaseUsage(ctx, w, claim))
	repo := NewAgentEvidenceWorkspaceRepository(db)
	for i := 0; i < 15; i++ {
		id := primitive.NewObjectID()
		require.NoError(t, repo.Create(ctx, &models.Workspace{ID: id, CreatedBy: actor, CreationKey: id.Hex(), CreationHash: id.Hex()}))
	}
	id := primitive.NewObjectID()
	require.True(t, quotaExceeded(repo.Create(ctx, &models.Workspace{ID: id, CreatedBy: actor, CreationKey: id.Hex(), CreationHash: id.Hex()})))
}
func TestWorkspaceAdmissionMongoLegacyImportCannotBypassCap(t *testing.T) {
	db, _, w, actor := admissionMongo(t)
	ctx := t.Context()
	imports := NewWorkspaceImportRepository(ctx, db.Collection("import_sessions"))
	for i := 0; i < 2; i++ {
		id := primitive.NewObjectID()
		require.NoError(t, imports.Create(ctx, &models.WorkspaceImportJob{ID: id, WorkspaceID: w, UserID: actor, SchemaVersion: 1, CreationKey: id.Hex(), CreationHash: id.Hex()}))
	}
	legacy := primitive.NewObjectID()
	_, err := db.Collection("import_sessions").InsertOne(ctx, bson.M{"_id": legacy, "user_id": actor, "workspace_id": primitive.NilObjectID, "revision": int64(1), "private": "PRIVATE_IMPORT"})
	require.NoError(t, err)
	err = imports.Migrate(ctx, &models.WorkspaceImportJob{ID: legacy, WorkspaceID: w, UserID: actor, SchemaVersion: 1, CreationKey: "migration", CreationHash: "payload"}, 1)
	require.True(t, quotaExceeded(err))
	var old bson.M
	require.NoError(t, db.Collection("import_sessions").FindOne(ctx, bson.M{"_id": legacy}).Decode(&old))
	require.Equal(t, primitive.NilObjectID, old["workspace_id"])
	require.Equal(t, "PRIVATE_IMPORT", old["private"])
}

func TestWorkspaceAdmissionMongoRevisionAndReservationIdentityQuarantine(t *testing.T) {
	db, r, w, _ := admissionMongo(t)
	ctx := t.Context()
	_, finish, err := r.reserve(ctx, "workspace", w, "applications", "pending", "payload", primitive.NewObjectID())
	require.NoError(t, err)
	finish(errors.New("uncertain insert reply"))
	collection := db.Collection("workspace_admission_v1")
	filter := bson.M{"_id": admissionID("workspace", w)}
	_, err = collection.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"revision": int64(9000000000000000)}})
	require.NoError(t, err)
	_, _, err = r.reserve(ctx, "workspace", w, "applications", "new", "payload", primitive.NewObjectID())
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	err = r.commit(ctx, "workspace", w, quotaHash("applications:pending"), quotaHash("payload"))
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	row, err := r.load(ctx, "workspace", w)
	require.NoError(t, err)
	require.Equal(t, int64(9000000000000000), row.Revision)
	require.Equal(t, int64(1), row.Counts["applications"].Pending)
	for _, field := range []string{"key", "digest"} {
		_, err = collection.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"reservations.0." + field: strings.Repeat("Z", 64)}})
		require.NoError(t, err)
		_, err = r.Usage(ctx, w)
		require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
		_, err = collection.ReplaceOne(ctx, filter, row)
		require.NoError(t, err)
	}
}

func TestWorkspaceAdmissionMongoCancelledUnavailableAndInitializingNeverAppend(t *testing.T) {
	db, r, w, actor := admissionMongo(t)
	row := &models.Application{ID: primitive.NewObjectID(), WorkspaceID: w, CreatedBy: actor, CreationKey: "cancelled", CreationHash: "payload"}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	err := NewAgentEvidenceEnvironmentRepository(db).CreateApplication(cancelled, row)
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	count, err := db.Collection("applications").CountDocuments(t.Context(), bson.M{"workspace_id": w})
	require.NoError(t, err)
	require.Zero(t, count)
	failedClient, err := mongo.Connect(t.Context(), options.Client().ApplyURI(os.Getenv("USAGE_TEST_MONGO_URI")))
	require.NoError(t, err)
	require.NoError(t, failedClient.Disconnect(t.Context()))
	err = NewAgentEvidenceEnvironmentRepository(failedClient.Database(db.Name())).CreateApplication(t.Context(), row)
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	_, err = db.Collection("workspace_admission_v1").UpdateOne(t.Context(), bson.M{"_id": admissionID("workspace", w)}, bson.M{"$set": bson.M{"state": "initializing", "init_claim": primitive.NewObjectID()}})
	require.NoError(t, err)
	_, err = r.Usage(t.Context(), w)
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	err = NewAgentEvidenceEnvironmentRepository(db).CreateApplication(t.Context(), row)
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	count, err = db.Collection("applications").CountDocuments(t.Context(), bson.M{"workspace_id": w})
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestWorkspaceAdmissionMongoInitializingWaitHonorsClaimAndCancellation(t *testing.T) {
	db, r, w, _ := admissionMongo(t)
	ctx := t.Context()
	collection := db.Collection("workspace_admission_v1")
	filter := bson.M{"_id": admissionID("workspace", w)}
	ready, err := r.load(ctx, "workspace", w)
	require.NoError(t, err)
	claim := primitive.NewObjectID()
	_, err = collection.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"state": "initializing", "init_claim": claim}})
	require.NoError(t, err)
	var before bson.Raw
	require.NoError(t, collection.FindOne(ctx, filter).Decode(&before))
	short, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	_, err = r.Usage(short, w)
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	var after bson.Raw
	require.NoError(t, collection.FindOne(ctx, filter).Decode(&after))
	require.Equal(t, before, after, "timeout must preserve the initialization claim and all counts")
	completed := make(chan error, 1)
	go func() {
		_, waitErr := r.Usage(ctx, w)
		completed <- waitErr
	}()
	time.Sleep(30 * time.Millisecond)
	result, err := collection.ReplaceOne(ctx, bson.M{"_id": ready.ID, "state": "initializing", "init_claim": claim}, ready)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.MatchedCount)
	require.NoError(t, <-completed)
	var final WorkspaceAdmissionLedger
	require.NoError(t, collection.FindOne(ctx, filter).Decode(&final))
	require.Equal(t, ready, final, "the waiting reader must not recount or alter the owner's completed baseline")
}

func TestWorkspaceAdmissionMongoPublicationRecoveryUsesCanonicalUpsertIdentity(t *testing.T) {
	db, _, w, actor := admissionMongo(t)
	ctx := t.Context()
	canonical := &models.Release{ID: primitive.NewObjectID(), WorkspaceID: w, CreatedBy: actor, CreationKey: "publication", CreationHash: "payload"}
	finish, err := AdmitMetadata(ctx, db.Collection("releases"), w, "releases", canonical, nil)
	require.NoError(t, err)
	finish(errors.New("uncertain publication reply"))
	retry := *canonical
	retry.ID = primitive.NewObjectID()
	publications := &BuildPublicationRepository{releases: db.Collection("releases")}
	require.NoError(t, publications.PutRelease(ctx, &retry))
	require.Equal(t, canonical.ID, retry.ID)
	count, err := db.Collection("releases").CountDocuments(ctx, bson.M{"workspace_id": w})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	require.NoError(t, db.Collection("releases").FindOne(ctx, bson.M{"_id": canonical.ID}).Err())
}
