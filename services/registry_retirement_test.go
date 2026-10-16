package services

import (
	"context"
	"net/http"
	"testing"

	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func exerciseRetiredRegistryService(t *testing.T, service *RegistryService, ctx context.Context, id primitive.ObjectID) {
	t.Helper()
	for _, input := range []*models.Registry{nil, {ID: id, CreatedBy: primitive.NewObjectID(), Name: "must-not-create", RegistryType: models.RegistryTypeECR, RegistryURL: "https://private-marker.invalid", Credentials: models.RegistryCredentials{Username: "private-marker", Password: "private-marker"}}} {
		require.ErrorIs(t, service.CreateRegistry(ctx, input), ErrLegacyRegistryRetired)
		raw, err := service.GenerateDockerConfigJSON(ctx, input)
		require.ErrorIs(t, err, ErrLegacyRegistryRetired)
		require.Nil(t, raw)
	}
	row, err := service.GetRegistry(ctx, id)
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, row)
	row, err = service.GetRegistryByName(ctx, "private-marker")
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, row)
	rows, err := service.ListRegistries(ctx)
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, rows)
	rows, err = service.GetRegistriesByType(ctx, models.RegistryTypeECR)
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, rows)
	row, err = service.GetDefaultRegistry(ctx, models.RegistryTypeECR)
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, row)
	row, err = service.GetRegistryForImage(ctx, "private-marker.invalid/image:tag")
	require.ErrorIs(t, err, ErrLegacyRegistryRetired)
	require.Nil(t, row)
	updates := map[string]interface{}{"credentials": models.RegistryCredentials{Password: "private-marker"}}
	require.ErrorIs(t, service.UpdateRegistry(ctx, id, updates), ErrLegacyRegistryRetired)
	require.Equal(t, map[string]interface{}{"credentials": models.RegistryCredentials{Password: "private-marker"}}, updates)
	require.ErrorIs(t, service.UpdateRegistryCredentials(ctx, id, models.RegistryCredentials{Password: "private-marker"}), ErrLegacyRegistryRetired)
	require.ErrorIs(t, service.SetDefaultRegistry(ctx, id), ErrLegacyRegistryRetired)
	require.ErrorIs(t, service.DeleteRegistry(ctx, id), ErrLegacyRegistryRetired)
	require.ErrorIs(t, service.TestRegistryConnection(ctx, id), ErrLegacyRegistryRetired)
	require.NotContains(t, ErrLegacyRegistryRetired.Error(), "private-marker")
}

func TestPersonalRegistryHelpersRetireBeforePersistenceProbeOrCredentialGeneration(t *testing.T) {
	client := newFakeHTTPClient(func(*http.Request) (*http.Response, error) {
		t.Fatal("retired public registry service must not perform provider HTTP")
		return nil, nil
	})
	for _, mode := range []string{"community", "hosted", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("KUBEORCH_DEPLOYMENT_MODE", mode)
			// Constructor no longer requires Mongo initialization or starts a probe.
			var constructed *RegistryService
			require.NotPanics(t, func() { constructed = NewRegistryService() })
			for _, service := range []*RegistryService{nil, {}, {httpClient: client}, constructed} {
				for _, ctx := range []context.Context{nil, t.Context(), models.WithLegacyRegistryOwner(t.Context(), primitive.NewObjectID())} {
					require.NotPanics(t, func() { exerciseRetiredRegistryService(t, service, ctx, primitive.NewObjectID()) })
				}
			}
			var executor *WorkflowExecutor
			name, err := executor.handleImagePullSecret(t.Context(), nil, "private-marker", nil, nil)
			require.ErrorIs(t, err, ErrLegacyRegistryRetired)
			require.Empty(t, name)
		})
	}
	require.Zero(t, client.callCount)
}
