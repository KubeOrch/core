package services

import (
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
)

func TestWorkspaceUsageMongoHeldOwnerAuthorityAndStableSnapshot(t *testing.T) {
	f := evidenceMongo(t)
	svc := NewWorkspaceUsageService(f.db)
	member, found, err := svc.Members.FindMembership(t.Context(), f.reg.WorkspaceID, f.owner)
	require.NoError(t, err)
	require.True(t, found)
	owner := evidenceAccess{member}
	_, _, err = svc.ReadHeld(t.Context(), f.access)
	require.ErrorIs(t, err, ErrCredentialAuthorization)
	usage, lease, err := svc.ReadHeld(t.Context(), owner)
	require.NoError(t, err)
	require.Len(t, usage.Families, 14)
	require.NoError(t, lease.Validate())
	_, err = svc.Members.SetMembershipAccessScope(t.Context(), f.reg.WorkspaceID, f.owner, f.access.MembershipID(), nil, 0)
	require.Error(t, err)
	create := &models.Application{ID: primitive.NewObjectID(), WorkspaceID: f.reg.WorkspaceID, CreatedBy: f.owner, CreationKey: "during-read", CreationHash: "fixed-payload"}
	err = repositories.NewAgentEvidenceEnvironmentRepository(f.db).CreateApplication(t.Context(), create)
	require.ErrorIs(t, err, models.ErrWorkspaceQuotaUnavailable)
	require.NoError(t, lease.Validate())
	lease.Finish(nil)
	require.NoError(t, repositories.NewAgentEvidenceEnvironmentRepository(f.db).CreateApplication(t.Context(), create))
	again, lease, err := svc.ReadHeld(t.Context(), owner)
	require.NoError(t, err)
	require.Greater(t, again.Revision, usage.Revision)
	_, err = f.db.Collection("workspace_admission_v1").UpdateOne(t.Context(), bson.M{"_id": "workspace:" + f.reg.WorkspaceID.Hex()}, bson.M{"$inc": bson.M{"revision": 1}})
	require.NoError(t, err)
	require.ErrorIs(t, lease.Validate(), models.ErrWorkspaceQuotaUnavailable)
	lease.Finish(nil)
}
func TestWorkspaceUsageImportPendingIdentityResolvedBeforeEncryption(t *testing.T) {
	s, db, _, a, e := importServiceFixture(t)
	req := importServiceRequest(e)
	key := uuid.NewString()
	kh, err := importKey(key)
	require.NoError(t, err)
	digest := importHash(struct {
		Request  models.StartWorkspaceImportRequest
		Legacy   string
		Revision int64
	}{req, primitive.NilObjectID.Hex(), 0})
	canonical := primitive.NewObjectID()
	pending := &models.WorkspaceImportJob{ID: canonical, WorkspaceID: a.w, UserID: a.u, CreationKey: kh, CreationHash: digest}
	require.NoError(t, s.Jobs.ReserveAdmission(t.Context(), pending))
	count, err := db.Collection("import_sessions").CountDocuments(t.Context(), bson.M{})
	require.NoError(t, err)
	require.Zero(t, count)
	out, _, err := s.Start(t.Context(), a, req, key)
	require.NoError(t, err)
	require.Equal(t, canonical.Hex(), out.ID)
	var stored models.WorkspaceImportJob
	require.NoError(t, db.Collection("import_sessions").FindOne(t.Context(), bson.M{"_id": canonical}).Decode(&stored))
	plain, err := s.Decryptor.Decrypt(stored.EncryptedInput)
	require.NoError(t, err)
	require.Equal(t, canonical.Hex(), plain["job"])
	require.Equal(t, req.FileContent, plain["fileContent"])
}
