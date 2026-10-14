package repositories

import (
	"context"
	"github.com/KubeOrch/core/models"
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

func importMongoRepository(t *testing.T) (*WorkspaceImportRepository, *mongo.Database) {
	t.Helper()
	uri := os.Getenv("IMPORT_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set IMPORT_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	require.NoError(t, client.Ping(t.Context(), nil))
	db := client.Database("import_repo_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		ctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	repo := NewWorkspaceImportRepository(t.Context(), db.Collection("import_sessions"))
	require.True(t, repo.Ready())
	return repo, db
}
func importRepositoryJob(w primitive.ObjectID) *models.WorkspaceImportJob {
	now := time.Now().UTC().Truncate(time.Millisecond)
	return &models.WorkspaceImportJob{ID: primitive.NewObjectID(), SchemaVersion: 1, WorkspaceID: w, EnvironmentID: primitive.NewObjectID(), UserID: primitive.NewObjectID(), Namespace: "test", FileName: "compose.yml", SourceSHA256: strings.Repeat("a", 64), EncryptedInput: "encrypted", Status: "queued", Stage: "queued", Active: true, Revision: 1, CreationKey: primitive.NewObjectID().Hex() + strings.Repeat("a", 40), CreationHash: strings.Repeat("b", 64), CreatedAt: now, UpdatedAt: now}
}
func TestMongoImportsCrossInstanceClaimsCancelAndExpiry(t *testing.T) {
	repo, db := importMongoRepository(t)
	other := NewWorkspaceImportRepository(t.Context(), db.Collection("import_sessions"))
	w := primitive.NewObjectID()
	job := importRepositoryJob(w)
	require.NoError(t, repo.Create(t.Context(), job))
	duplicate := importRepositoryJob(w)
	require.ErrorIs(t, repo.Create(t.Context(), duplicate), ErrImportConflict)
	var claims [2]*models.WorkspaceImportJob
	var errorsFound [2]error
	var wait sync.WaitGroup
	for i, r := range []*WorkspaceImportRepository{repo, other} {
		wait.Add(1)
		go func(i int, r *WorkspaceImportRepository) {
			defer wait.Done()
			claims[i], errorsFound[i] = r.Claim(t.Context(), "claim-"+primitive.NewObjectID().Hex())
		}(i, r)
	}
	wait.Wait()
	var claim *models.WorkspaceImportJob
	success := 0
	for i, err := range errorsFound {
		if err == nil {
			success++
			claim = claims[i]
		} else {
			require.ErrorIs(t, err, mongo.ErrNoDocuments)
		}
	}
	require.Equal(t, 1, success)
	wrong := *claim
	wrong.EnvironmentID = primitive.NewObjectID()
	require.ErrorIs(t, repo.Heartbeat(t.Context(), &wrong), ErrImportConflict)
	wrong = *claim
	wrong.LeaseToken = "other-worker"
	require.ErrorIs(t, repo.Complete(t.Context(), &wrong, &models.WorkspaceImportAnalysis{}), ErrImportConflict)
	require.NoError(t, other.Heartbeat(t.Context(), claim))
	receipt := models.ImportCancelReceipt{Key: "cancel", ActorID: job.UserID, ExpectedRevision: claim.Revision + 1}
	require.ErrorIs(t, other.Cancel(t.Context(), w, job.ID, receipt), ErrImportConflict)
	receipt.ExpectedRevision = claim.Revision
	require.NoError(t, other.Cancel(t.Context(), w, job.ID, receipt))
	require.ErrorIs(t, repo.Complete(t.Context(), claim, &models.WorkspaceImportAnalysis{}), ErrImportConflict)
	require.NoError(t, repo.Fail(t.Context(), claim, "analysis_failed"))
	cancelled, err := repo.Get(t.Context(), w, job.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cancelled.Status)
	require.NotNil(t, cancelled.CompletedAt)
	require.Empty(t, cancelled.EncryptedInput)
	require.NoError(t, repo.Create(t.Context(), duplicate))
	next, err := repo.Claim(t.Context(), "restart-worker")
	require.NoError(t, err)
	_, err = repo.Collection.UpdateOne(t.Context(), bson.M{"_id": next.ID}, bson.M{"$set": bson.M{"lease_until": time.Now().Add(-time.Minute)}})
	require.NoError(t, err)
	require.ErrorIs(t, repo.Complete(t.Context(), next, &models.WorkspaceImportAnalysis{}), ErrImportConflict)
	require.NoError(t, other.RecoverExpired(t.Context()))
	expired, err := repo.Get(t.Context(), w, next.ID)
	require.NoError(t, err)
	require.Equal(t, "worker_lease_expired", expired.FailureCode)
	require.False(t, expired.Active)
	_, err = other.Claim(t.Context(), "never-reexecute")
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	_, err = repo.Get(t.Context(), primitive.NewObjectID(), job.ID)
	require.ErrorIs(t, err, ErrImportNotFound)
}
func TestMongoImportsMigrationAtomicReplacementAndOriginalOwner(t *testing.T) {
	repo, db := importMongoRepository(t)
	id, owner := primitive.NewObjectID(), primitive.NewObjectID()
	_, err := repo.Collection.InsertOne(t.Context(), bson.M{"_id": id, "workspace_id": primitive.NilObjectID, "user_id": owner, "url": "https://old.invalid/?secret=old-private", "branch": "old-private", "analysis": bson.M{"secret": "old-private"}, "error_message": "old-private", "raw_logs": bson.A{"old-private"}, "created_at": time.Now()})
	require.NoError(t, err)
	replacement := importRepositoryJob(primitive.NewObjectID())
	replacement.ID = id
	replacement.UserID = primitive.NewObjectID()
	replacement.Migration = true
	require.ErrorIs(t, repo.Migrate(t.Context(), replacement, 0), ErrImportConflict)
	replacement.UserID = owner
	alternative := *replacement
	alternative.WorkspaceID = primitive.NewObjectID()
	alternative.CreationKey = strings.Repeat("c", 64)
	second := NewWorkspaceImportRepository(t.Context(), db.Collection("import_sessions"))
	var outcomes [2]error
	var wait sync.WaitGroup
	for i, r := range []*WorkspaceImportRepository{repo, second} {
		wait.Add(1)
		go func(i int, r *WorkspaceImportRepository) {
			defer wait.Done()
			j := replacement
			if i == 1 {
				j = &alternative
			}
			outcomes[i] = r.Migrate(t.Context(), j, 0)
		}(i, r)
	}
	wait.Wait()
	wins := 0
	for _, outcome := range outcomes {
		if outcome == nil {
			wins++
		} else {
			require.ErrorIs(t, outcome, ErrImportConflict)
		}
	}
	require.Equal(t, 1, wins)
	var raw bson.M
	require.NoError(t, repo.Collection.FindOne(t.Context(), bson.M{"_id": id}).Decode(&raw))
	for _, field := range []string{"url", "branch", "analysis", "error_message", "raw_logs"} {
		require.NotContains(t, raw, field)
	}
	require.Equal(t, int32(1), raw["schema_version"])
	require.Equal(t, owner, raw["user_id"])
	rows, err := repo.Legacy(t.Context(), owner)
	require.NoError(t, err)
	require.Empty(t, rows)
}
func TestMongoImportsQuarantineMalformedQueuedAndMissingLeases(t *testing.T) {
	repo, _ := importMongoRepository(t)
	w := primitive.NewObjectID()
	job := importRepositoryJob(w)
	job.EncryptedInput = strings.Repeat("private-oversized", 100000)
	require.NoError(t, repo.Create(t.Context(), job))
	_, err := repo.Get(t.Context(), w, job.ID)
	require.ErrorIs(t, err, ErrImportUnavailable)
	_, err = repo.List(t.Context(), w, nil, 25, primitive.NilObjectID)
	require.ErrorIs(t, err, ErrImportUnavailable)
	_, err = repo.Claim(t.Context(), "should-not-decode")
	require.ErrorIs(t, err, mongo.ErrNoDocuments)
	require.NoError(t, repo.RecoverExpired(t.Context()))
	quarantined, err := repo.Get(t.Context(), w, job.ID)
	require.NoError(t, err)
	require.Equal(t, "input_unavailable", quarantined.FailureCode)
	require.False(t, quarantined.Active)
	require.Empty(t, quarantined.EncryptedInput)
	missing := importRepositoryJob(w)
	missing.Status = "running"
	missing.Stage = "analysis"
	require.NoError(t, repo.Create(t.Context(), missing))
	_, err = repo.Collection.UpdateOne(t.Context(), bson.M{"_id": missing.ID}, bson.M{"$set": bson.M{"revision": "corrupt"}})
	require.NoError(t, err)
	require.NoError(t, repo.RecoverExpired(t.Context()))
	missing, err = repo.Get(t.Context(), w, missing.ID)
	require.NoError(t, err)
	require.Equal(t, "worker_lease_expired", missing.FailureCode)
	require.False(t, missing.Active)
	malformed := importRepositoryJob(w)
	malformed.Revision = 0
	require.NoError(t, repo.Create(t.Context(), malformed))
	require.NoError(t, repo.RecoverExpired(t.Context()))
	malformed, err = repo.Get(t.Context(), w, malformed.ID)
	require.NoError(t, err)
	require.Equal(t, "failed", malformed.Status)
	require.False(t, malformed.Active)
}
func TestMongoImportsQueuedCancellationIsTerminalAndSourceFree(t *testing.T) {
	repo, _ := importMongoRepository(t)
	job := importRepositoryJob(primitive.NewObjectID())
	job.FileName = "Compose.YAML"
	require.NoError(t, repo.Create(t.Context(), job))
	require.NoError(t, repo.Cancel(t.Context(), job.WorkspaceID, job.ID, models.ImportCancelReceipt{Key: "cancel", ActorID: job.UserID, ExpectedRevision: 1}))
	j, err := repo.Get(t.Context(), job.WorkspaceID, job.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", j.Status)
	require.Equal(t, "cancelled", j.FailureCode)
	require.NotNil(t, j.CompletedAt)
	require.Empty(t, j.EncryptedInput)
	require.False(t, j.Active)
	next := importRepositoryJob(job.WorkspaceID)
	next.FileName = "Compose.YAML"
	require.NoError(t, repo.Create(t.Context(), next))
	claimed, err := repo.Claim(t.Context(), "uppercase-valid")
	require.NoError(t, err)
	require.Equal(t, next.ID, claimed.ID)
}
func TestImportContinuationRejectsOtherWorkspaceCallerAndGrantRevision(t *testing.T) {
	w, u, id := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	cursor := ImportContinuation(w, u, 7, nil, id, time.Now())
	got, err := ParseImportContinuation(cursor, w, u, 7, nil)
	require.NoError(t, err)
	require.Equal(t, id, got)
	for _, input := range []struct {
		w, u primitive.ObjectID
		rev  int64
	}{{primitive.NewObjectID(), u, 7}, {w, primitive.NewObjectID(), 7}, {w, u, 8}} {
		_, err = ParseImportContinuation(cursor, input.w, input.u, input.rev, nil)
		require.ErrorIs(t, err, ErrInvalidCursor)
	}
	_, err = ParseImportContinuation(EnvironmentContinuation(w, id, time.Now()), w, u, 7, nil)
	require.ErrorIs(t, err, ErrInvalidCursor)
}
