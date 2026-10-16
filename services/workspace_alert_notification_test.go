package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func insertPreupgradeChannelFixture(t *testing.T, s *NotificationChannelService, coll *mongo.Collection, scope NotificationChannelScope, req NotificationChannelRequest) models.NotificationChannel {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Millisecond)
	row := models.NotificationChannel{ID: primitive.NewObjectID(), WorkspaceID: scope.WorkspaceID, UserID: scope.UserID, Name: req.Name, Type: req.Type, Enabled: true, Revision: 1, CreatedAt: now, UpdatedAt: now}
	var err error
	row.EncryptedConfig, err = s.seal(row, req.Config)
	require.NoError(t, err)
	_, err = coll.InsertOne(t.Context(), row)
	require.NoError(t, err)
	return row
}
func TestWorkspaceAlertAutomaticChannelRequiresSourcePolicyAndPreservesCapturedRevision(t *testing.T) {
	f := credentialMongoFixture(t, CredentialNotification)
	channels := NewNotificationChannelService(repositories.NewNotificationChannelRepositoryWithCollection(f.service.Collection), f.service.Cipher)
	channels.Memberships = f.members
	var calls atomic.Int64
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, "Bearer fixture-secret", r.Header.Get("Authorization"))
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	credentialSetOrigins(t, receiver.URL)
	old := insertPreupgradeChannelFixture(t, channels, f.service.Collection, NotificationChannelScope{WorkspaceID: f.actor.w, UserID: f.actor.u}, notificationFixtureRequest(receiver.URL))
	rule, object, at := workspaceAlertFactFixture()
	rule.WorkspaceID = f.actor.w
	event, _, err := workspaceAlertFailureFact(rule, object, at)
	require.NoError(t, err)
	event.FiredAt = at
	payload, err := workspaceAlertNotification(event)
	require.NoError(t, err)
	scope := NotificationChannelScope{WorkspaceID: f.actor.w, UserID: f.actor.u}
	require.ErrorIs(t, channels.deliverAutomatic(t.Context(), scope, old.ID, 1, payload), ErrCredentialAuthorization)
	alert := &WorkspaceAlertService{Memberships: f.members}
	ctx, release, err := alert.beginActor(t.Context(), f.actor.w, f.actor.u)
	require.NoError(t, err)
	metadata, err := channels.getForAlert(ctx, scope, old.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, metadata.Revision)
	require.NoError(t, channels.deliverAutomatic(ctx, scope, old.ID, 1, payload))
	require.EqualValues(t, 1, calls.Load())
	release(nil)
	require.ErrorIs(t, channels.deliverAutomatic(ctx, scope, old.ID, 1, payload), ErrCredentialAuthorization)
	out, _, err := f.service.LegacyReplace(t.Context(), f.actor, old.ID, 1, uuid.NewString(), notificationFixtureRequest(receiver.URL))
	require.NoError(t, err)
	require.EqualValues(t, 2, credentialTestMetadata(t, out, CredentialNotification)["revision"])
	ctx, release, err = alert.beginActor(t.Context(), f.actor.w, f.actor.u)
	require.NoError(t, err)
	require.ErrorIs(t, channels.deliverAutomatic(ctx, scope, old.ID, 1, payload), ErrChannelConflict)
	require.NoError(t, channels.deliverAutomatic(ctx, scope, old.ID, 2, payload))
	release(nil)
	require.EqualValues(t, 2, calls.Load())
	var stored models.NotificationChannel
	require.NoError(t, f.service.Collection.FindOne(t.Context(), bson.M{"_id": old.ID}).Decode(&stored))
	require.EqualValues(t, 2, stored.Revision)
	stored.ID, stored.SchemaVersion, stored.WorkspaceID = primitive.NewObjectID(), 0, primitive.NilObjectID
	stored.Config = map[string]interface{}{"url": receiver.URL}
	_, err = f.service.Collection.InsertOne(t.Context(), stored)
	require.NoError(t, err)
	ctx, release, err = alert.beginActor(t.Context(), f.actor.w, f.actor.u)
	require.NoError(t, err)
	require.Error(t, channels.deliverAutomatic(ctx, scope, stored.ID, 2, payload))
	release(nil)
	require.EqualValues(t, 2, calls.Load())
}
func TestMongoCredentialBuildConsumerUsesOnlyExplicitCurrentAttributedEncryptedRevision(t *testing.T) {
	f := credentialMongoFixture(t, CredentialRegistry)
	origin := "http://127.0.0.1:12345"
	credentialSetOrigins(t, origin)
	service := NewWorkspaceRegistryService(repositories.NewWorkspaceRegistryRepositoryWithCollection(f.service.Collection), f.service.Cipher)
	service.authorize = func(ctx context.Context, scope models.RegistryScope) error {
		m, found, err := f.members.FindMembership(ctx, scope.WorkspaceID, scope.UserID)
		if err != nil || !found || m.ID.IsZero() || m.WorkspaceID != scope.WorkspaceID || m.UserID != scope.UserID || m.Status != models.MembershipStatusActive || !m.Role.CanManageMembers() || m.AccessScope != nil {
			return ErrRegistryActor
		}
		return nil
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	old := models.WorkspaceRegistry{ID: primitive.NewObjectID(), WorkspaceID: f.actor.w, CreatedBy: f.actor.u, Name: "Old encrypted", RegistryType: models.RegistryTypeCustom, RegistryURL: origin, Revision: 1, Status: models.RegistryStatusUnknown, CreatedAt: now, UpdatedAt: now}
	var err error
	old.EncryptedConfig, err = service.seal(old, workspaceRegistryRequest(origin))
	require.NoError(t, err)
	_, err = f.service.Collection.InsertOne(t.Context(), old)
	require.NoError(t, err)
	ref := models.BuildCredentialReference{Kind: "registry", ID: old.ID.Hex(), Revision: 1}
	calls := 0
	callback := func(ctx context.Context, credential RegistryBuildCredential) error {
		calls++
		require.Equal(t, "private-registry-token", credential.Password)
		require.EqualValues(t, 1, credential.Revision)
		_, _, err := f.service.LegacyReplace(ctx, f.actor, old.ID, 1, uuid.NewString(), workspaceRegistryRequest(origin))
		require.ErrorIs(t, err, ErrCredentialQuarantined)
		return nil
	}
	require.NoError(t, service.WithBuildRegistry(t.Context(), f.actor.w, f.actor.u, ref, callback))
	require.Equal(t, 1, calls)
	out, _, err := f.service.LegacyReplace(t.Context(), f.actor, old.ID, 1, uuid.NewString(), workspaceRegistryRequest(origin))
	require.NoError(t, err)
	require.EqualValues(t, 2, credentialTestMetadata(t, out, CredentialRegistry)["revision"])
	require.Error(t, service.WithBuildRegistry(t.Context(), f.actor.w, f.actor.u, ref, callback))
	require.Equal(t, 1, calls)
	ref.Revision = 2
	require.NoError(t, service.WithBuildRegistry(t.Context(), f.actor.w, f.actor.u, ref, func(context.Context, RegistryBuildCredential) error { calls++; return nil }))
	require.Equal(t, 2, calls)
	_, err = f.db.Collection("workspaces").UpdateOne(t.Context(), bson.M{"_id": f.actor.w}, bson.M{"$set": bson.M{"memberships.0.role": models.MembershipRoleViewer}})
	require.NoError(t, err)
	require.ErrorIs(t, service.WithBuildRegistry(t.Context(), f.actor.w, f.actor.u, ref, callback), ErrRegistryActor)
	require.Equal(t, 2, calls)
}
