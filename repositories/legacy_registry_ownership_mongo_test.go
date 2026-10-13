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

func TestMongoLegacyRegistryRepositoryRequiresOriginalOwnerAndUnassignedRecords(t *testing.T) {
	uri := os.Getenv("REGISTRY_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set REGISTRY_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("legacy_registry_test_" + primitive.NewObjectID().Hex())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	coll := db.Collection("registries")
	repo := &RegistryRepository{collection: coll}
	owner, other, ownedID, foreignID, scopedID, encryptedID := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	_, err = coll.InsertMany(t.Context(), []any{
		models.Registry{ID: ownedID, Name: "Same name", CreatedBy: owner, RegistryType: models.RegistryTypeGHCR, IsDefault: true},
		models.Registry{ID: foreignID, Name: "Same name", CreatedBy: other, RegistryType: models.RegistryTypeGHCR, IsDefault: true},
		models.WorkspaceRegistry{ID: scopedID, Name: "Scoped", CreatedBy: owner, WorkspaceID: primitive.NewObjectID(), RegistryType: models.RegistryTypeGHCR, EncryptedConfig: "identity-bound-cipher"},
		models.WorkspaceRegistry{ID: encryptedID, Name: "Encrypted personal", CreatedBy: owner, RegistryType: models.RegistryTypeGHCR, EncryptedConfig: "identity-bound-cipher"},
	})
	require.NoError(t, err)
	ownedCtx := models.WithLegacyRegistryOwner(t.Context(), owner)
	row, err := repo.GetByID(ownedCtx, ownedID)
	require.NoError(t, err)
	require.Equal(t, owner, row.CreatedBy)
	for _, id := range []primitive.ObjectID{foreignID, scopedID, encryptedID} {
		_, err = repo.GetByID(ownedCtx, id)
		require.Error(t, err)
		require.Error(t, repo.Update(ownedCtx, id, bson.M{"credentials": models.RegistryCredentials{Password: "replacement"}}))
		require.Error(t, repo.Delete(ownedCtx, id))
		require.Error(t, repo.SetDefault(ownedCtx, id, models.RegistryTypeGHCR))
	}
	rows, err := repo.List(ownedCtx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, ownedID, rows[0].ID)
	rows, err = repo.GetByType(ownedCtx, models.RegistryTypeGHCR)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	defaultRow, err := repo.GetDefaultByType(ownedCtx, models.RegistryTypeGHCR)
	require.NoError(t, err)
	require.Equal(t, ownedID, defaultRow.ID)
	named, err := repo.GetByName(ownedCtx, "Same name")
	require.NoError(t, err)
	require.Equal(t, ownedID, named.ID)
	_, err = repo.GetByID(t.Context(), ownedID)
	require.ErrorIs(t, err, models.ErrRegistryNotFound)
	_, err = repo.List(t.Context())
	require.ErrorIs(t, err, models.ErrRegistryNotFound)
	require.ErrorIs(t, repo.Create(ownedCtx, &models.Registry{CreatedBy: other}), models.ErrRegistryNotFound)
	var persisted models.Registry
	require.NoError(t, coll.FindOne(t.Context(), bson.M{"_id": foreignID}).Decode(&persisted))
	require.Equal(t, other, persisted.CreatedBy)
	require.True(t, persisted.IsDefault)
	require.Empty(t, persisted.Credentials.Password)
}
