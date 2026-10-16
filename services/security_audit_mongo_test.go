package services

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func securityAuditMongo(t *testing.T) *mongo.Database {
	t.Helper()
	uri := os.Getenv("SECURITY_AUDIT_TEST_MONGO_URI")
	if uri == "" {
		uri = os.Getenv("SCOPE_TEST_MONGO_URI")
	}
	if uri == "" {
		t.Skip("set SECURITY_AUDIT_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("security_audit_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, db.Drop(ctx))
		require.NoError(t, client.Disconnect(ctx))
	})
	return db
}

func TestSecurityAuditMongoTwoInstancesReserveCompletionAndSeparatePools(t *testing.T) {
	db := securityAuditMongo(t)
	first, second := repositories.NewSecurityAuditRepository(db), repositories.NewSecurityAuditRepository(db)
	service := NewSecurityAuditService(first)
	actor := primitive.NewObjectID()
	now := time.Now().UTC().Truncate(time.Hour)
	// Initialize indexes before the race, leaving exactly one anonymous operation.
	require.NoError(t, first.Reserve(t.Context(), primitive.NilObjectID, now))
	_, err := db.Collection("security_audit_budgets").UpdateOne(t.Context(), bson.M{"_id": "anonymous:" + now.Format(time.RFC3339)}, bson.M{"$set": bson.M{"slots": int64(repositories.SecurityAuditAnonymousHourlyOperations*2 - 2)}})
	require.NoError(t, err)
	results := make(chan error, 8)
	var group sync.WaitGroup
	for index := 0; index < 8; index++ {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			store := first
			if index%2 != 0 {
				store = second
			}
			results <- store.Reserve(t.Context(), primitive.NilObjectID, now)
		}(index)
	}
	group.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			require.ErrorIs(t, err, repositories.ErrSecurityAuditQuota)
		}
	}
	require.Equal(t, 1, successes)
	// A full anonymous pool does not consume authenticated capacity.
	attempt, err := service.Begin(t.Context(), "account.password_changed", uuid.NewString(), actor)
	require.NoError(t, err)
	// The final completion does not need or consume a fresh admission slot.
	_, err = db.Collection("security_audit_budgets").UpdateOne(t.Context(), bson.M{"_id": "authenticated:" + now.Format(time.RFC3339)}, bson.M{"$set": bson.M{"slots": int64(repositories.SecurityAuditAuthenticatedHourlyOperations * 2)}})
	require.NoError(t, err)
	require.NoError(t, service.Complete(t.Context(), attempt, actor, true, "completed"))
	_, err = service.Begin(t.Context(), "account.profile_updated", uuid.NewString(), actor)
	require.ErrorIs(t, err, repositories.ErrSecurityAuditQuota)
	count, err := db.Collection("security_audit_events").CountDocuments(t.Context(), bson.M{"operation_id": attempt.OperationID})
	require.NoError(t, err)
	require.EqualValues(t, 2, count)
	// Unique operation/phase prevents a second completion from inventing evidence.
	require.Error(t, service.Complete(t.Context(), attempt, actor, false, "rejected"))
	indexes, err := db.Collection("security_audit_events").Indexes().List(t.Context())
	require.NoError(t, err)
	defer func() { require.NoError(t, indexes.Close(t.Context())) }()
	var definitions []bson.M
	require.NoError(t, indexes.All(t.Context(), &definitions))
	foundExpiry := false
	for _, definition := range definitions {
		if definition["name"] == "security_audit_expiry" {
			require.EqualValues(t, 0, definition["expireAfterSeconds"])
			foundExpiry = true
		}
	}
	require.True(t, foundExpiry)
}

func TestSecurityAuditMongoActorBudgetAndExpiredEvidence(t *testing.T) {
	db := securityAuditMongo(t)
	store := repositories.NewSecurityAuditRepository(db)
	actor := primitive.NewObjectID()
	now := time.Now().UTC().Truncate(time.Hour)
	require.NoError(t, store.Reserve(t.Context(), actor, now))
	_, err := db.Collection("security_audit_budgets").UpdateOne(t.Context(), bson.M{"_id": "actor:" + actor.Hex() + ":" + now.Format(time.RFC3339)}, bson.M{"$set": bson.M{"slots": int64(repositories.SecurityAuditActorHourlyOperations*2 - 2)}})
	require.NoError(t, err)
	require.NoError(t, store.Reserve(t.Context(), actor, now))
	require.ErrorIs(t, store.Reserve(t.Context(), actor, now), repositories.ErrSecurityAuditQuota)
	require.NoError(t, store.Reserve(t.Context(), primitive.NewObjectID(), now))
	_, err = db.Collection("users").InsertOne(t.Context(), models.User{ID: actor, Role: models.RoleUser})
	require.NoError(t, err)
	old := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "security-audit-mongo-fixture-signing-key")
	t.Cleanup(func() { viper.Set("JWT_SECRET", old) })
	service := NewSecurityAuditService(store)
	// Construct expired evidence without waiting for Mongo's asynchronous TTL job.
	expired := models.SecurityAuditEvent{ID: primitive.NewObjectID(), OperationID: primitive.NewObjectID(), RequestID: uuid.NewString(), ActorType: "human", ActorID: actor, SubjectID: actor,
		Action: "account.profile_read", Outcome: "attempted", Phase: "attempted", Reason: "started", CreatedAt: now.Add(-91 * 24 * time.Hour), ExpiresAt: now.Add(-24 * time.Hour)}
	_, err = db.Collection("security_audit_events").InsertOne(t.Context(), expired)
	require.NoError(t, err)
	response, err := service.List(t.Context(), actor, false, models.SecurityAuditQuery{Limit: 20})
	require.NoError(t, err)
	require.Empty(t, response.Items)
}

func TestSecurityAuditMongoScopeBeforeDecodeAndCurrentRoleOnCursor(t *testing.T) {
	db := securityAuditMongo(t)
	store := repositories.NewSecurityAuditRepository(db)
	service := NewSecurityAuditService(store)
	actor, other := primitive.NewObjectID(), primitive.NewObjectID()
	_, err := db.Collection("users").InsertMany(t.Context(), []interface{}{models.User{ID: actor, Role: models.RoleAdmin}, models.User{ID: other, Role: models.RoleUser}})
	require.NoError(t, err)
	old := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "security-audit-mongo-fixture-signing-key")
	t.Cleanup(func() { viper.Set("JWT_SECRET", old) })
	for index := 0; index < 3; index++ {
		attempt, beginErr := service.Begin(t.Context(), "account.profile_read", uuid.NewString(), actor)
		require.NoError(t, beginErr)
		require.NoError(t, service.Complete(t.Context(), attempt, actor, true, "completed"))
	}
	// Unauthorized malformed/oversized rows must be excluded by Mongo before decode.
	_, err = db.Collection("security_audit_events").InsertOne(t.Context(), bson.M{"_id": primitive.NewObjectID(), "actor_id": other, "subject_id": other, "created_at": time.Now(), "expires_at": time.Now().Add(time.Hour), "PRIVATE_RAW": strings.Repeat("private", 200000)})
	require.NoError(t, err)
	response, err := service.List(t.Context(), actor, false, models.SecurityAuditQuery{Limit: 1})
	require.NoError(t, err)
	require.True(t, response.PageInfo.HasMore)
	selfCursor := *response.PageInfo.NextCursor
	_, err = service.List(t.Context(), actor, false, models.SecurityAuditQuery{Limit: 1, Cursor: selfCursor})
	require.NoError(t, err)
	_, err = service.List(t.Context(), other, false, models.SecurityAuditQuery{Limit: 1, Cursor: selfCursor})
	require.ErrorIs(t, err, ErrSecurityAuditQuery)
	_, err = service.List(t.Context(), actor, true, models.SecurityAuditQuery{Limit: 50})
	require.Error(t, err)
	_, err = db.Collection("security_audit_events").DeleteOne(t.Context(), bson.M{"actor_id": other})
	require.NoError(t, err)
	platformPage, err := service.List(t.Context(), actor, true, models.SecurityAuditQuery{Limit: 1})
	require.NoError(t, err)
	_, err = db.Collection("users").UpdateOne(t.Context(), bson.M{"_id": actor}, bson.M{"$set": bson.M{"role": models.RoleUser}})
	require.NoError(t, err)
	_, err = service.List(t.Context(), actor, true, models.SecurityAuditQuery{Limit: 1, Cursor: *platformPage.PageInfo.NextCursor})
	require.ErrorIs(t, err, ErrSecurityAuditForbidden)
	_, err = service.List(t.Context(), actor, false, models.SecurityAuditQuery{Limit: 1, Cursor: selfCursor})
	require.ErrorIs(t, err, ErrSecurityAuditQuery)
	_, err = db.Collection("users").UpdateOne(t.Context(), bson.M{"_id": actor}, bson.M{"$set": bson.M{"deleted_at": time.Now()}})
	require.NoError(t, err)
	_, err = service.List(t.Context(), actor, false, models.SecurityAuditQuery{Limit: 1})
	require.ErrorIs(t, err, ErrSecurityAuditUnauthorized)
}

func TestSecurityAuditMongoRejectsUnrepresentableCurrentAndLookaheadDates(t *testing.T) {
	db := securityAuditMongo(t)
	store := repositories.NewSecurityAuditRepository(db)
	service := NewSecurityAuditService(store)
	actor := primitive.NewObjectID()
	_, err := db.Collection("users").InsertOne(t.Context(), models.User{ID: actor, Role: models.RoleAdmin})
	require.NoError(t, err)
	old := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "security-audit-mongo-fixture-signing-key")
	t.Cleanup(func() { viper.Set("JWT_SECRET", old) })
	attempt, err := service.Begin(t.Context(), "account.profile_read", uuid.NewString(), actor)
	require.NoError(t, err)
	_, err = db.Collection("security_audit_events").DeleteMany(t.Context(), bson.M{})
	require.NoError(t, err)
	for _, test := range []struct {
		name      string
		created   time.Time
		expires   time.Time
		lookahead bool
	}{
		{"current_year_10000", time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(10000, 2, 1, 0, 0, 0, 0, time.UTC), false},
		{"lookahead_expiry_year_10000", time.Date(9999, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := attempt
			bad.ID, bad.OperationID = primitive.NewObjectID(), primitive.NewObjectID()
			bad.CreatedAt, bad.ExpiresAt = test.created, test.expires
			_, err := db.Collection("security_audit_events").InsertOne(t.Context(), bad)
			require.NoError(t, err)
			if test.lookahead {
				// A representable newer row puts the invalid expiry in the actual
				// Mongo lookahead rather than relying on a mocked ordering.
				good := attempt
				good.ID, good.OperationID = primitive.NewObjectID(), primitive.NewObjectID()
				good.CreatedAt = time.Date(9999, 12, 1, 0, 0, 0, 0, time.UTC)
				good.ExpiresAt = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
				require.True(t, ValidSecurityAuditEvent(good))
				_, err = db.Collection("security_audit_events").InsertOne(t.Context(), good)
				require.NoError(t, err)
			}
			for _, platform := range []bool{false, true} {
				response, listErr := service.List(t.Context(), actor, platform, models.SecurityAuditQuery{Limit: 1})
				require.Error(t, listErr)
				require.Empty(t, response.Items)
				require.False(t, response.PageInfo.HasMore)
				require.Nil(t, response.PageInfo.NextCursor)
			}
			_, err = db.Collection("security_audit_events").DeleteMany(t.Context(), bson.M{})
			require.NoError(t, err)
		})
	}
}

func TestSecurityAuditMongoRejectsMalformedCurrentAccountBeforeProjection(t *testing.T) {
	db := securityAuditMongo(t)
	store := repositories.NewSecurityAuditRepository(db)
	service := NewSecurityAuditService(store)
	actor := primitive.NewObjectID()
	for _, document := range []bson.M{
		{"_id": actor, "role": "admin"},
		{"_id": actor, "role": "user", "deleted_at": nil},
	} {
		_, err := db.Collection("users").ReplaceOne(t.Context(), bson.M{"_id": actor}, document, options.Replace().SetUpsert(true))
		require.NoError(t, err)
		user, err := service.CurrentUser(t.Context(), actor)
		require.NoError(t, err)
		require.Equal(t, actor, user.ID)
	}
	for _, test := range []struct {
		name     string
		document bson.M
	}{
		{"deleted_array_containing_null", bson.M{"_id": actor, "role": "admin", "deleted_at": bson.A{nil, time.Now()}}},
		{"deleted_empty_array", bson.M{"_id": actor, "role": "admin", "deleted_at": bson.A{}}},
		{"deleted_object", bson.M{"_id": actor, "role": "admin", "deleted_at": bson.M{"value": nil}}},
		{"deleted_string", bson.M{"_id": actor, "role": "admin", "deleted_at": "null"}},
		{"deleted_timestamp", bson.M{"_id": actor, "role": "admin", "deleted_at": time.Now()}},
		{"role_array", bson.M{"_id": actor, "role": bson.A{"admin"}}},
		{"role_null", bson.M{"_id": actor, "role": nil}},
		{"role_missing", bson.M{"_id": actor}},
		{"role_object", bson.M{"_id": actor, "role": bson.M{"role": "admin"}}},
		{"role_number", bson.M{"_id": actor, "role": int64(1)}},
		{"role_workspace_owner", bson.M{"_id": actor, "role": "owner"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := db.Collection("users").ReplaceOne(t.Context(), bson.M{"_id": actor}, test.document)
			require.NoError(t, err)
			_, err = service.CurrentUser(t.Context(), actor)
			require.ErrorIs(t, err, ErrSecurityAuditUnauthorized)
			for _, platform := range []bool{false, true} {
				response, listErr := service.List(t.Context(), actor, platform, models.SecurityAuditQuery{Limit: 20})
				require.ErrorIs(t, listErr, ErrSecurityAuditUnauthorized)
				require.Empty(t, response.Items)
			}
		})
	}
	_, err := db.Collection("users").DeleteOne(t.Context(), bson.M{"_id": actor})
	require.NoError(t, err)
	_, err = db.Collection("users").InsertOne(t.Context(), bson.M{"_id": actor.Hex(), "role": "admin"})
	require.NoError(t, err)
	_, err = service.CurrentUser(t.Context(), actor)
	require.ErrorIs(t, err, ErrSecurityAuditUnauthorized)
}
