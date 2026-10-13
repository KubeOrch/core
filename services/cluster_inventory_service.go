package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

var ErrInventoryNotFound = errors.New("observation source not found")
var ErrInventoryInvalid = errors.New("invalid inventory selection")

// InventoryAccess is implemented by the validated membership/token boundary.
// Each source is authorized by its actual environment AND namespace.
type InventoryAccess interface {
	WorkspaceID() primitive.ObjectID
	AllowsEnvironment(primitive.ObjectID) bool
	AllowsNamespace(primitive.ObjectID, string) bool
	AllowsDesiredState(primitive.ObjectID, map[string]any) bool
}
type ClusterInventoryStore interface {
	ListObservationSources(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, int) ([]models.AgentRegistration, error)
	FindObservationSource(context.Context, primitive.ObjectID, primitive.ObjectID) (models.AgentRegistration, bool, error)
}
type InventoryEnvironmentStore interface {
	GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error)
	GetApplication(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Application, error)
}
type ClusterInventoryService struct {
	sources      ClusterInventoryStore
	environments InventoryEnvironmentStore
	observations *AgentObservationService
}

func NewClusterInventoryService(sources ClusterInventoryStore, environments InventoryEnvironmentStore, observations *AgentObservationService) *ClusterInventoryService {
	return &ClusterInventoryService{sources: sources, environments: environments, observations: observations}
}

func (s *ClusterInventoryService) source(ctx context.Context, access InventoryAccess, id primitive.ObjectID) (models.AgentRegistration, error) {
	if access == nil || access.WorkspaceID().IsZero() || id.IsZero() {
		return models.AgentRegistration{}, ErrInventoryNotFound
	}
	r, found, err := s.sources.FindObservationSource(ctx, access.WorkspaceID(), id)
	if err != nil {
		return r, err
	}
	if !found || r.ID != id || r.WorkspaceID != access.WorkspaceID() || r.EnvironmentID.IsZero() || r.Namespace == "" || !access.AllowsNamespace(r.EnvironmentID, r.Namespace) {
		return r, ErrInventoryNotFound
	}
	env, err := s.environments.GetEnvironment(ctx, access.WorkspaceID(), r.EnvironmentID)
	if err != nil {
		return r, err
	}
	if env == nil || env.ID != r.EnvironmentID || env.WorkspaceID != r.WorkspaceID {
		return r, ErrInventoryNotFound
	}
	return r, nil
}

func (s *ClusterInventoryService) List(ctx context.Context, access InventoryAccess, environment primitive.ObjectID, cursor string, limit int) (models.ObservedClusterList, error) {
	out := models.ObservedClusterList{Items: []models.ObservedCluster{}}
	if access == nil || access.WorkspaceID().IsZero() {
		return out, ErrInventoryNotFound
	}
	if limit < 1 || limit > 100 {
		return out, ErrInventoryInvalid
	}
	if !environment.IsZero() {
		// Reject an unauthorized selection before proving whether it exists.
		if !access.AllowsEnvironment(environment) {
			return out, ErrInventoryNotFound
		}
		env, err := s.environments.GetEnvironment(ctx, access.WorkspaceID(), environment)
		if err != nil {
			return out, err
		}
		if env == nil || env.ID != environment || env.WorkspaceID != access.WorkspaceID() {
			return out, ErrInventoryNotFound
		}
	}
	before := primitive.NilObjectID
	if cursor != "" {
		var err error
		before, err = primitive.ObjectIDFromHex(cursor)
		if err != nil || before.IsZero() {
			return out, ErrInventoryInvalid
		}
	}
	// Pagination counts authorized sources, never rows from another namespace.
	// Scan bounded pages so a denied source cannot alter returned counts/cursors.
	for pages := 0; pages < 100; pages++ {
		rows, err := s.sources.ListObservationSources(ctx, access.WorkspaceID(), environment, before, 100)
		if err != nil {
			return out, err
		}
		for _, row := range rows {
			if row.WorkspaceID != access.WorkspaceID() || (!environment.IsZero() && row.EnvironmentID != environment) {
				return out, ErrInventoryNotFound
			}
			if !access.AllowsNamespace(row.EnvironmentID, row.Namespace) {
				continue
			}
			inventory, err := s.Get(ctx, access, row.ID)
			if errors.Is(err, ErrInventoryNotFound) {
				continue
			}
			if err != nil {
				return out, err
			}
			out.Items = append(out.Items, inventory.Cluster)
			if len(out.Items) > limit {
				out.Items = out.Items[:limit]
				next := out.Items[len(out.Items)-1].ID
				out.PageInfo.HasMore = true
				out.PageInfo.NextCursor = &next
				return out, nil
			}
		}
		if len(rows) < 100 {
			return out, nil
		}
		next := rows[len(rows)-1].ID
		if next == before {
			return out, ErrInventoryInvalid
		}
		before = next
	}
	return out, errors.New("observation source scan limit exceeded")
}
func (s *ClusterInventoryService) Get(ctx context.Context, access InventoryAccess, id primitive.ObjectID) (models.ObservedInventory, error) {
	out := models.ObservedInventory{Items: []models.ObservedResource{}}
	r, err := s.source(ctx, access, id)
	if err != nil {
		return out, err
	}
	out.Cluster = models.ObservedCluster{ID: r.ID.Hex(), WorkspaceID: r.WorkspaceID.Hex(), EnvironmentID: r.EnvironmentID.Hex(), Namespace: r.Namespace, Name: r.Name, Transport: "agent", Status: string(r.Status), Stale: true}
	if r.Status == models.AgentRevoked {
		return out, nil
	}
	state, err := s.observations.Get(ctx, r.WorkspaceID, r.EnvironmentID, r.ID)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	// Join again after loading the projection so revocation/narrowing from
	// another instance cannot turn a completed old lookup into a live source.
	latest, err := s.source(ctx, access, id)
	if err != nil {
		return out, err
	}
	if latest.Status != models.AgentActive {
		out.Cluster.Status = string(latest.Status)
		return out, nil
	}
	persistence, ok := s.observations.agents.(AgentPersistence)
	if !ok {
		return out, ErrAgentPersistence
	}
	session, found, err := persistence.LookupSessionContext(ctx, state.SessionID)
	if err != nil {
		return out, ErrAgentPersistence
	}
	if !found || session.RegistrationID != latest.ID || session.WorkspaceID != latest.WorkspaceID || session.EnvironmentID != latest.EnvironmentID || session.Namespace != latest.Namespace || session.RevokedAt != nil || (!latest.CurrentSessionID.IsZero() && latest.CurrentSessionID != state.SessionID) || !observationContains(latest.Capabilities, "observe") || !observationContains(session.Capabilities, "observe") {
		out.Cluster.Status = "disconnected"
		return out, nil
	}
	allowed := effectiveAgentResources(session.Resources, latest.Resources)
	out.Cluster.ReceivedAt = &state.ReceivedAt
	out.Cluster.Stale = state.Stale || !session.ExpiresAt.After(s.observations.now())
	if state.Connected && !out.Cluster.Stale {
		out.Cluster.Status = "connected"
	} else {
		out.Cluster.Status = "disconnected"
	}
	for _, object := range state.Objects {
		if object.Namespace != latest.Namespace || !observationManagedScopeAllowed(object, latest.WorkspaceID, latest.EnvironmentID) || !access.AllowsNamespace(latest.EnvironmentID, object.Namespace) || !sessionObservationResourceAllowed(allowed, object.GroupVersion, object.Resource) {
			continue
		}
		out.Items = append(out.Items, models.ObservedResource{ID: observedResourceID(object), AgentObservedObject: RedactAgentObservedObject(object, object.ObservedAt)})
	}
	out.Cluster.ObjectCount = len(out.Items)
	return out, nil
}

func (s *ClusterInventoryService) Resource(ctx context.Context, access InventoryAccess, cluster primitive.ObjectID, id string) (models.ObservedResource, error) {
	if len(id) != 64 {
		return models.ObservedResource{}, ErrInventoryNotFound
	}
	inventory, err := s.Get(ctx, access, cluster)
	if err != nil {
		return models.ObservedResource{}, err
	}
	for _, object := range inventory.Items {
		if object.ID == id {
			return object, nil
		}
	}
	return models.ObservedResource{}, ErrInventoryNotFound
}

func observedResourceID(object models.AgentObservedObject) string {
	sum := sha256.Sum256([]byte(object.GroupVersion + "\x00" + object.Resource + "\x00" + object.Namespace + "\x00" + object.Name))
	return hex.EncodeToString(sum[:])
}

// Application matches only canonical ownership labels on the already scoped
// namespace inventory. Names and free-form selectors never establish ownership.
func (s *ClusterInventoryService) Application(ctx context.Context, access InventoryAccess, cluster, application primitive.ObjectID) (models.ObservedInventory, error) {
	out, err := s.Get(ctx, access, cluster)
	if err != nil {
		return out, err
	}
	app, err := s.environments.GetApplication(ctx, access.WorkspaceID(), application)
	if err != nil {
		return models.ObservedInventory{}, err
	}
	if app == nil || app.ID != application || app.WorkspaceID.Hex() != out.Cluster.WorkspaceID || app.EnvironmentID.Hex() != out.Cluster.EnvironmentID || !access.AllowsDesiredState(app.EnvironmentID, app.DesiredState) {
		return models.ObservedInventory{}, ErrInventoryNotFound
	}
	if identity, present := app.DesiredState["applicationId"]; present && identity != app.ID.Hex() {
		return models.ObservedInventory{}, ErrInventoryNotFound
	}
	filtered := []models.ObservedResource{}
	for _, object := range out.Items {
		labels := object.Labels
		if labels["kubeorch.io/workspace-id"] == app.WorkspaceID.Hex() && labels["kubeorch.io/environment-id"] == app.EnvironmentID.Hex() && labels["kubeorch.io/application-id"] == app.ID.Hex() {
			filtered = append(filtered, object)
		}
	}
	out.Items = filtered
	out.Cluster.ObjectCount = len(filtered)
	return out, nil
}

func (s *ClusterInventoryService) Disconnect(ctx context.Context, access InventoryAccess, id primitive.ObjectID, agents *AgentRegistrationService) error {
	if _, err := s.source(ctx, access, id); err != nil {
		return err
	}
	return agents.RevokeScopedContext(ctx, access.WorkspaceID(), id)
}
