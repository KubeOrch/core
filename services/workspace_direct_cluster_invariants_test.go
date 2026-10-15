package services

import (
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestWorkspaceDirectClusterQuarantinesImpossiblePermanentHistory(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	actor := primitive.NewObjectID()
	row := models.WorkspaceDirectCluster{ID: primitive.NewObjectID(), WorkspaceID: primitive.NewObjectID(), EnvironmentID: primitive.NewObjectID(), CreatedBy: actor, SchemaVersion: 1, Namespace: "apps", Name: "Direct source", Origin: "https://127.0.0.1:6443", Revision: 1, EncryptedConfig: "opaque-bound-ciphertext", CreatedAt: now, UpdatedAt: now, Receipts: []models.DirectClusterReceipt{{Key: importHash("key"), Digest: importHash("request"), ActorID: actor, Operation: "create", Revision: 1}}}
	require.True(t, validDirectRow(row))
	for _, test := range []struct {
		name   string
		change func(*models.WorkspaceDirectCluster)
	}{
		{"initial update", func(r *models.WorkspaceDirectCluster) { r.Receipts[0].Operation = "update" }},
		{"initial foreign actor", func(r *models.WorkspaceDirectCluster) { r.Receipts[0].ActorID = primitive.NewObjectID() }},
		{"repeated creation", func(r *models.WorkspaceDirectCluster) {
			r.Revision = 2
			r.Receipts = append(r.Receipts, models.DirectClusterReceipt{Key: importHash("second"), Digest: importHash("second"), ActorID: actor, Operation: "create", Revision: 2})
		}},
		{"modern archive", func(r *models.WorkspaceDirectCluster) {
			r.Revision = 2
			r.Receipts = append(r.Receipts, models.DirectClusterReceipt{Key: importHash("second"), Digest: importHash("second"), ActorID: actor, Operation: "archive", Revision: 2})
		}},
		{"nonterminal revoke", func(r *models.WorkspaceDirectCluster) {
			r.Revision = 3
			r.Receipts = append(r.Receipts, models.DirectClusterReceipt{Key: importHash("second"), Digest: importHash("second"), ActorID: actor, Operation: "revoke", Revision: 2}, models.DirectClusterReceipt{Key: importHash("third"), Digest: importHash("third"), ActorID: actor, Operation: "update", Revision: 3})
		}},
		{"raw origin", func(r *models.WorkspaceDirectCluster) { r.Origin = "https://user:secret@example.com/credentials" }},
		{"chronology", func(r *models.WorkspaceDirectCluster) { r.UpdatedAt = r.CreatedAt.Add(-time.Second) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			copy := row
			copy.Receipts = append([]models.DirectClusterReceipt{}, row.Receipts...)
			test.change(&copy)
			require.False(t, validDirectRow(copy))
		})
	}
}
