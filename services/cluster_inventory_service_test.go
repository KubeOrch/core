package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type inventoryAccess struct {
	workspace, environment primitive.ObjectID
	namespace              string
}

func (a inventoryAccess) WorkspaceID() primitive.ObjectID               { return a.workspace }
func (a inventoryAccess) AllowsEnvironment(env primitive.ObjectID) bool { return env == a.environment }
func (a inventoryAccess) AllowsDesiredState(env primitive.ObjectID, state map[string]any) bool {
	return a.AllowsEnvironment(env)
}
func (a inventoryAccess) AllowsNamespace(env primitive.ObjectID, ns string) bool {
	return env == a.environment && ns == a.namespace
}

type inventorySources struct {
	agents *services.MemoryAgentStore
	ids    []primitive.ObjectID
}

func (s inventorySources) FindObservationSource(ctx context.Context, w, id primitive.ObjectID) (models.AgentRegistration, bool, error) {
	r, found, err := s.agents.LookupRegistrationContext(ctx, id)
	return r, found && r.WorkspaceID == w, err
}
func (s inventorySources) ListObservationSources(ctx context.Context, w, env, before primitive.ObjectID, limit int) ([]models.AgentRegistration, error) {
	rows := []models.AgentRegistration{}
	for _, id := range s.ids {
		r, ok, _ := s.agents.LookupRegistrationContext(ctx, id)
		if ok && r.WorkspaceID == w && (env.IsZero() || env == r.EnvironmentID) && (before.IsZero() || strings.Compare(r.ID.Hex(), before.Hex()) < 0) {
			rows = append(rows, r)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID.Hex() > rows[j].ID.Hex() })
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

type inventoryEnvironments struct {
	environment models.Environment
	application models.Application
}

type countedInventoryEnvironments struct {
	inventoryEnvironments
	lookups int
}

func (e *countedInventoryEnvironments) GetEnvironment(ctx context.Context, w, id primitive.ObjectID) (*models.Environment, error) {
	e.lookups++
	return e.inventoryEnvironments.GetEnvironment(ctx, w, id)
}

func TestInventoryExplicitEnvironmentGrantDenialDoesNotResolveExistence(t *testing.T) {
	f := newObserveFixture(t)
	a := inventoryAccess{f.registration.WorkspaceID, f.registration.EnvironmentID, "team-a"}
	denied := primitive.NewObjectID()
	environments := &countedInventoryEnvironments{inventoryEnvironments: inventoryEnvironments{environment: models.Environment{ID: denied, WorkspaceID: a.workspace}}}
	svc := services.NewClusterInventoryService(inventorySources{f.agents, []primitive.ObjectID{f.registration.ID}}, environments, f.service)
	for _, id := range []primitive.ObjectID{denied, primitive.NewObjectID()} {
		_, err := svc.List(context.Background(), a, id, "", 25)
		require.ErrorIs(t, err, services.ErrInventoryNotFound)
	}
	require.Zero(t, environments.lookups, "denied selection must not query environment existence")
}

func (e inventoryEnvironments) GetEnvironment(_ context.Context, w, id primitive.ObjectID) (*models.Environment, error) {
	if e.environment.WorkspaceID == w && e.environment.ID == id {
		return &e.environment, nil
	}
	return nil, services.ErrInventoryNotFound
}
func (e inventoryEnvironments) GetApplication(_ context.Context, w, id primitive.ObjectID) (*models.Application, error) {
	if e.application.WorkspaceID == w && e.application.ID == id {
		return &e.application, nil
	}
	return nil, services.ErrInventoryNotFound
}

func TestClusterInventoryCurrentSourceGrantsAndApplicationOwnership(t *testing.T) {
	f := newObserveFixture(t)
	ctx := context.Background()
	access := inventoryAccess{f.registration.WorkspaceID, f.registration.EnvironmentID, "team-a"}
	app := models.Application{ID: primitive.NewObjectID(), WorkspaceID: access.workspace, EnvironmentID: access.environment}
	sources := inventorySources{f.agents, []primitive.ObjectID{f.registration.ID}}
	environments := inventoryEnvironments{models.Environment{ID: access.environment, WorkspaceID: access.workspace}, app}
	svc := services.NewClusterInventoryService(sources, environments, f.service)
	batch := f.batch(1)
	batch.Events[0].Object.Labels = map[string]string{"kubeorch.io/workspace-id": app.WorkspaceID.Hex(), "kubeorch.io/environment-id": app.EnvironmentID.Hex(), "kubeorch.io/application-id": app.ID.Hex(), "password": "must-not-escape"}
	batch.Events[0].Object.Fields["spec"] = "must-not-escape"
	batch.Events = append(batch.Events, models.AgentObservationEvent{Type: "ADDED", Object: models.AgentObservedObject{GroupVersion: "v1", Resource: "configmaps", Namespace: "team-a", Name: "unmanaged"}})
	_, err := f.service.Ingest(ctx, f.session.ID, f.credential, batch)
	require.NoError(t, err)
	list, err := svc.List(ctx, access, primitive.NilObjectID, "", 25)
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, 2, list.Items[0].ObjectCount)
	resources, err := svc.Get(ctx, access, f.registration.ID)
	require.NoError(t, err)
	require.Len(t, resources.Items, 2)
	require.Equal(t, "connected", resources.Cluster.Status)
	encoded, _ := json.Marshal(resources)
	require.NotContains(t, string(encoded), "must-not-escape")
	require.NotContains(t, string(encoded), "secretHash")
	mapped, err := svc.Application(ctx, access, f.registration.ID, app.ID)
	require.NoError(t, err)
	require.Len(t, mapped.Items, 1)
	require.Equal(t, "web", mapped.Items[0].Name)
	spoofed := environments
	spoofed.application.DesiredState = map[string]any{"applicationId": primitive.NewObjectID().Hex()}
	_, err = services.NewClusterInventoryService(sources, spoofed, f.service).Application(ctx, access, f.registration.ID, app.ID)
	require.ErrorIs(t, err, services.ErrInventoryNotFound)
	detail, err := svc.Resource(ctx, access, f.registration.ID, mapped.Items[0].ID)
	require.NoError(t, err)
	require.Equal(t, "web", detail.Name)
	_, err = svc.Resource(ctx, access, f.registration.ID, primitive.NewObjectID().Hex())
	require.ErrorIs(t, err, services.ErrInventoryNotFound)
	for _, denied := range []inventoryAccess{{primitive.NewObjectID(), access.environment, access.namespace}, {access.workspace, primitive.NewObjectID(), access.namespace}, {access.workspace, access.environment, "team-b"}} {
		_, err := svc.Get(ctx, denied, f.registration.ID)
		require.ErrorIs(t, err, services.ErrInventoryNotFound)
	}
	current, _, _ := f.agents.LookupRegistrationContext(ctx, f.registration.ID)
	current.Resources = []models.AgentResource{{Version: "v1", Resource: "configmaps"}}
	require.NoError(t, f.agents.PutRegistration(current))
	narrowed, err := svc.Get(ctx, access, f.registration.ID)
	require.NoError(t, err)
	require.Len(t, narrowed.Items, 1)
	require.Equal(t, "unmanaged", narrowed.Items[0].Name)
	_, err = svc.Resource(ctx, access, f.registration.ID, mapped.Items[0].ID)
	require.ErrorIs(t, err, services.ErrInventoryNotFound)
	require.NoError(t, svc.Disconnect(ctx, access, f.registration.ID, &f.reg))
	revoked, err := svc.Get(ctx, access, f.registration.ID)
	require.NoError(t, err)
	require.Empty(t, revoked.Items)
	require.Equal(t, "revoked", revoked.Cluster.Status)
	state, err := f.service.Get(ctx, access.workspace, access.environment, f.registration.ID)
	require.NoError(t, err)
	require.Empty(t, state.Objects)
	stored, err := f.store.Get(ctx, access.workspace, access.environment, f.registration.ID)
	require.NoError(t, err)
	require.Len(t, stored.Objects, 2, "disconnect must retain historical projection/receipts")
}

func TestInventoryPaginationCountsOnlyAuthorizedSources(t *testing.T) {
	f := newObserveFixture(t)
	ctx := context.Background()
	a := inventoryAccess{f.registration.WorkspaceID, f.registration.EnvironmentID, "team-a"}
	sources := inventorySources{agents: f.agents}
	for i := 0; i < 130; i++ {
		r := f.registration
		r.ID = primitive.NewObjectID()
		r.Status = models.AgentPending
		r.Namespace = "denied"
		if i == 2 || i == 125 || i == 129 {
			r.Namespace = a.namespace
		}
		require.NoError(t, f.agents.PutRegistration(r))
		sources.ids = append(sources.ids, r.ID)
	}
	svc := services.NewClusterInventoryService(sources, inventoryEnvironments{environment: models.Environment{ID: a.environment, WorkspaceID: a.workspace}}, f.service)
	first, err := svc.List(ctx, a, primitive.NilObjectID, "", 2)
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	require.True(t, first.PageInfo.HasMore)
	require.NotNil(t, first.PageInfo.NextCursor)
	second, err := svc.List(ctx, a, primitive.NilObjectID, *first.PageInfo.NextCursor, 2)
	require.NoError(t, err)
	require.Len(t, second.Items, 1)
	require.False(t, second.PageInfo.HasMore)
	for _, r := range append(first.Items, second.Items...) {
		require.Equal(t, "team-a", r.Namespace)
	}
}

func TestInventorySessionExpiryAndScopeCorruption(t *testing.T) {
	f := newObserveFixture(t)
	ctx := context.Background()
	_, err := f.service.Ingest(ctx, f.session.ID, f.credential, f.batch(1))
	require.NoError(t, err)
	session := f.session
	session.ExpiresAt = time.Now().Add(-time.Minute)
	require.NoError(t, f.agents.PutSession(session))
	stale, err := f.service.Get(ctx, f.registration.WorkspaceID, f.registration.EnvironmentID, f.registration.ID)
	require.NoError(t, err)
	require.True(t, stale.Stale)
	require.False(t, stale.Connected)
	require.Len(t, stale.Objects, 1)
	session.Namespace = "other"
	require.NoError(t, f.agents.PutSession(session))
	blocked, err := f.service.Get(ctx, f.registration.WorkspaceID, f.registration.EnvironmentID, f.registration.ID)
	require.NoError(t, err)
	require.Empty(t, blocked.Objects)
	_, err = f.service.Get(ctx, primitive.NewObjectID(), f.registration.EnvironmentID, f.registration.ID)
	require.Error(t, err)
	require.False(t, errors.Is(err, services.ErrAgentPersistence))
}

func TestInventoryExcludesForeignManagedObjectsInSharedNamespace(t *testing.T) {
	f := newObserveFixture(t)
	ctx := context.Background()
	a := inventoryAccess{f.registration.WorkspaceID, f.registration.EnvironmentID, "team-a"}
	batch := f.batch(1)
	foreign := primitive.NewObjectID().Hex()
	for i, labels := range []map[string]string{
		{"kubeorch.io/workspace-id": a.workspace.Hex(), "kubeorch.io/environment-id": a.environment.Hex()},
		{"kubeorch.io/workspace-id": foreign},
		{"kubeorch.io/environment-id": foreign},
		{"kubeorch_io_environment_id": foreign},
		{"kubeorch.io/environment-id": a.environment.Hex(), "kubeorch_io_environment_id": foreign},
	} {
		object := batch.Events[0].Object
		object.Name = "managed-" + string(rune('a'+i))
		object.Labels = labels
		batch.Events = append(batch.Events, models.AgentObservationEvent{Type: "ADDED", Object: object})
	}
	_, err := f.service.Ingest(ctx, f.session.ID, f.credential, batch)
	require.NoError(t, err)
	svc := services.NewClusterInventoryService(inventorySources{f.agents, []primitive.ObjectID{f.registration.ID}}, inventoryEnvironments{environment: models.Environment{ID: a.environment, WorkspaceID: a.workspace}}, f.service)
	inventory, err := svc.Get(ctx, a, f.registration.ID)
	require.NoError(t, err)
	require.Len(t, inventory.Items, 2)
	require.Equal(t, 2, inventory.Cluster.ObjectCount)
	for _, object := range inventory.Items {
		require.Contains(t, []string{"web", "managed-a"}, object.Name)
	}
	list, err := svc.List(ctx, a, primitive.NilObjectID, "", 25)
	require.NoError(t, err)
	require.Equal(t, 2, list.Items[0].ObjectCount)
}
