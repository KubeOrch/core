package models

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestWorkflowJSONOmitsUnassignedAndPrivateOwnershipFields(t *testing.T) {
	w := Workflow{ID: primitive.NewObjectID(), Name: "Community", StorageRevision: 8, MigrationPending: true, MigrationClusterID: "private-cluster", WorkspaceVersions: []WorkflowVersionDoc{{Name: "private persistence"}}}
	encoded, err := json.Marshal(w)
	require.NoError(t, err)
	var document map[string]interface{}
	require.NoError(t, json.Unmarshal(encoded, &document))
	for _, key := range []string{"workspace_id", "storage_revision", "migration_pending", "migration_cluster_id", "workspace_versions"} {
		require.NotContains(t, document, key)
	}
	w.WorkspaceID = primitive.NewObjectID()
	encoded, err = json.Marshal(w)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(encoded, &document))
	require.Equal(t, w.WorkspaceID.Hex(), document["workspace_id"])
}
