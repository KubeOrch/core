package repositories

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestMongoMembershipScopesRevisionPromotionAndCurrentLookup(t *testing.T) {
	uri := os.Getenv("SCOPE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set SCOPE_TEST_MONGO_URI to a disposable Mongo server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer func() { _ = client.Disconnect(context.Background()) }()
	db := client.Database("kubeorch_scope_" + primitive.NewObjectID().Hex())
	defer func() { _ = db.Drop(context.Background()) }()
	repo := &WorkspaceRepository{collection: db.Collection("workspaces")}
	w, owner, user, member, e := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	now := time.Now().UTC().Truncate(time.Millisecond)
	workspace := models.Workspace{ID: w, CreatedBy: owner, OwnerCount: 1, Memberships: []models.Membership{{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: owner, Role: models.MembershipRoleOwner, Status: models.MembershipStatusActive, UpdatedAt: now}, {ID: member, WorkspaceID: w, UserID: user, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive, UpdatedAt: now}}}
	require.NoError(t, repo.Create(ctx, &workspace))
	grants := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"apps"}}}}
	_, err = repo.SetMembershipAccessScope(ctx, w, owner, member, grants, 0)
	require.NoError(t, err)
	current, found, err := repo.FindMembership(ctx, w, user)
	require.NoError(t, err)
	require.True(t, found)
	require.EqualValues(t, 1, current.AccessScopeRevision)
	require.True(t, current.AccessScope.AllowsNamespace(e, "apps"))
	require.False(t, current.AccessScope.AllowsNamespace(e, "private"))
	// Force identical timestamps: revision still rejects the stale write.
	_, err = repo.collection.UpdateOne(ctx, bson.M{"_id": w}, bson.M{"$set": bson.M{"memberships.1.updated_at": now}})
	require.NoError(t, err)
	_, err = repo.SetMembershipAccessScope(ctx, w, owner, member, nil, 0)
	require.ErrorIs(t, err, ErrConcurrentUpdate)
	_, err = repo.UpdateMembershipRole(ctx, w, owner, member, models.MembershipRoleViewer, models.MembershipRoleAdmin, false)
	require.ErrorIs(t, err, ErrConcurrentUpdate)
	_, err = repo.SetMembershipAccessScope(ctx, w, owner, member, nil, 1)
	require.NoError(t, err)
	_, err = repo.UpdateMembershipRole(ctx, w, owner, member, models.MembershipRoleViewer, models.MembershipRoleAdmin, false)
	require.NoError(t, err)
	_, err = repo.SetMembershipAccessScope(ctx, w, owner, member, grants, 3)
	require.ErrorIs(t, err, ErrConcurrentUpdate)
	for i := 0; i < 10; i++ {
		raceMember, raceUser := primitive.NewObjectID(), primitive.NewObjectID()
		_, err = repo.collection.UpdateOne(ctx, bson.M{"_id": w}, bson.M{"$push": bson.M{"memberships": models.Membership{ID: raceMember, WorkspaceID: w, UserID: raceUser, Role: models.MembershipRoleViewer, Status: models.MembershipStatusActive}}})
		require.NoError(t, err)
		var group sync.WaitGroup
		group.Add(2)
		results := make(chan error, 2)
		go func() {
			defer group.Done()
			_, err := repo.SetMembershipAccessScope(ctx, w, owner, raceMember, grants, 0)
			results <- err
		}()
		go func() {
			defer group.Done()
			_, err := repo.UpdateMembershipRole(ctx, w, owner, raceMember, models.MembershipRoleViewer, models.MembershipRoleAdmin, false)
			results <- err
		}()
		group.Wait()
		close(results)
		success := 0
		for err := range results {
			if err == nil {
				success++
			} else {
				require.ErrorIs(t, err, ErrConcurrentUpdate)
			}
		}
		require.Equal(t, 1, success)
		current, _, err = repo.FindMembership(ctx, w, raceUser)
		require.NoError(t, err)
		require.False(t, current.Role.CanManageMembers() && current.AccessScope != nil)
	}
}
