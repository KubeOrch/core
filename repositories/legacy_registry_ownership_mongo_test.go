package repositories

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func exerciseRetiredRegistryRepository(t *testing.T, repo *RegistryRepository, ctx context.Context, id primitive.ObjectID) {
	t.Helper()
	require.ErrorIs(t, repo.Create(ctx, nil), ErrLegacyRegistryRetired)
	require.ErrorIs(t, repo.Create(ctx, &models.Registry{ID: id, CreatedBy: primitive.NewObjectID(), Credentials: models.RegistryCredentials{Password: "must-not-encrypt"}}), ErrLegacyRegistryRetired)
	row, err := repo.GetByID(ctx, id)
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, row)
	row, err = repo.GetByName(ctx, "must-not-read")
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, row)
	row, err = repo.GetDefaultByType(ctx, models.RegistryTypeGHCR)
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, row)
	rows, err := repo.GetByType(ctx, models.RegistryTypeGHCR)
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, rows)
	rows, err = repo.List(ctx)
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, rows)
	updates := bson.M{"credentials": models.RegistryCredentials{Password: "must-not-encrypt"}}
	require.ErrorIs(t, repo.Update(ctx, id, updates), ErrLegacyRegistryRetired)
	require.Equal(t, bson.M{"credentials": models.RegistryCredentials{Password: "must-not-encrypt"}}, updates)
	require.ErrorIs(t, repo.Update(ctx, id, nil), ErrLegacyRegistryRetired)
	require.ErrorIs(t, repo.UpdateStatus(ctx, id, models.RegistryStatusConnected), ErrLegacyRegistryRetired)
	require.ErrorIs(t, repo.SetDefault(ctx, id, models.RegistryTypeGHCR), ErrLegacyRegistryRetired)
	require.ErrorIs(t, repo.Delete(ctx, id), ErrLegacyRegistryRetired)
}

func TestLegacyRegistryRepositoryRetiresBeforeDatabaseEncryptionOrOwnerContext(t *testing.T) {
	for _, mode := range []string{"community", "hosted", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("KUBEORCH_DEPLOYMENT_MODE", mode)
			var constructed *RegistryRepository
			require.NotPanics(t, func() { constructed = NewRegistryRepository() })
			require.Nil(t, constructed.collection)
			for _, repo := range []*RegistryRepository{nil, {}, constructed} {
				for _, ctx := range []context.Context{nil, t.Context(), models.WithLegacyRegistryOwner(t.Context(), primitive.NewObjectID())} {
					require.NotPanics(t, func() { exerciseRetiredRegistryRepository(t, repo, ctx, primitive.NewObjectID()) })
				}
			}
		})
	}
}

func TestMongoLegacyRegistryRepositoryRetirementPreservesExactRecordsAndClaims(t *testing.T) {
	uri := os.Getenv("REGISTRY_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set REGISTRY_TEST_MONGO_URI to disposable MongoDB")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("legacy_registry_retired_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		require.NoError(t, db.Drop(cleanup))
		require.NoError(t, client.Disconnect(cleanup))
	})
	coll := db.Collection("registries")
	repo := &RegistryRepository{collection: coll}
	owner, foreign, workspace := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	ids := make([]primitive.ObjectID, 8)
	fixtures := make([]any, len(ids))
	for index := range ids {
		ids[index] = primitive.NewObjectID()
		row := bson.M{"_id": ids[index], "name": "legacy-" + ids[index].Hex(), "created_by": owner, "registry_type": models.RegistryTypeGHCR, "is_default": true, "revision": int64(7), "credentials": bson.M{"password": "invalid-old-ciphertext-must-not-decrypt"}, "unknown_legacy_field": bson.M{"preserve": true}}
		switch index {
		case 1:
			row["created_by"] = foreign
		case 2:
			row["workspace_id"] = workspace
			row["encrypted_config"] = "identity-bound-ciphertext-must-not-open"
		case 3:
			row["encrypted_config"] = "personal-bound-ciphertext-must-not-open"
		case 4:
			row["created_by"] = primitive.NilObjectID
		case 5:
			delete(row, "created_by")
		case 6:
			row["use_token"] = "uncertain-use-must-not-clear"
			row["use_until"] = time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
			row["use_receipts"] = bson.A{"permanent-attempt-must-not-remove"}
		case 7:
			row["revoked_at"] = time.Now().UTC().Truncate(time.Millisecond)
		}
		fixtures[index] = row
	}
	_, err = coll.InsertMany(ctx, fixtures)
	require.NoError(t, err)
	_, err = coll.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "name", Value: 1}}, Options: options.Index().SetName("unique_name").SetUnique(true)})
	require.NoError(t, err)
	before := make([]bson.Raw, len(ids))
	for index, id := range ids {
		require.NoError(t, coll.FindOne(ctx, bson.M{"_id": id}).Decode(&before[index]))
	}
	for _, mode := range []string{"community", "hosted", "invalid"} {
		t.Setenv("KUBEORCH_DEPLOYMENT_MODE", mode)
		for _, actor := range []primitive.ObjectID{owner, foreign, primitive.NilObjectID} {
			claimedOwner := models.WithLegacyRegistryOwner(ctx, actor)
			for _, id := range ids {
				exerciseRetiredRegistryRepository(t, repo, claimedOwner, id)
			}
		}
		require.Nil(t, NewRegistryRepository().collection)
	}
	count, err := coll.CountDocuments(ctx, bson.M{})
	require.NoError(t, err)
	require.Equal(t, int64(len(ids)), count)
	for index, id := range ids {
		var after bson.Raw
		require.NoError(t, coll.FindOne(ctx, bson.M{"_id": id}).Decode(&after))
		require.Equal(t, before[index], after, "retirement must preserve exact BSON including uncertain claims")
	}
	cursor, err := coll.Indexes().List(ctx)
	require.NoError(t, err)
	defer func() { _ = cursor.Close(ctx) }()
	var indexes []bson.M
	require.NoError(t, cursor.All(ctx, &indexes))
	names := make([]string, 0, len(indexes))
	for _, index := range indexes {
		names = append(names, index["name"].(string))
	}
	require.ElementsMatch(t, []string{"_id_", "unique_name"}, names)
}
