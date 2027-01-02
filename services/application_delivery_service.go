package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/intentcheck"
	"github.com/KubeOrch/core/pkg/managedmanifest"
	"github.com/KubeOrch/core/pkg/template"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
)

type ApplicationDeliveryStore interface {
	GetApplication(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Application, error)
	GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error)
}
type ApplicationCostQuerier interface {
	Query(context.Context, primitive.ObjectID, primitive.ObjectID, OpenCostQuery) (models.OpenCostCostResponse, error)
}
type ApplicationDeliveryService struct {
	store  ApplicationDeliveryStore
	engine *template.Engine
	costs  ApplicationCostQuerier
}

func NewApplicationDeliveryService(store ApplicationDeliveryStore, engine *template.Engine, costs ApplicationCostQuerier) *ApplicationDeliveryService {
	return &ApplicationDeliveryService{store: store, engine: engine, costs: costs}
}

var managedKinds = map[string]string{
	"deployment": "Deployment", "statefulset": "StatefulSet", "daemonset": "DaemonSet", "job": "Job", "cronjob": "CronJob",
	"service": "Service", "ingress": "Ingress", "configmap": "ConfigMap", "secret": "Secret", "persistentvolumeclaim": "PersistentVolumeClaim", "hpa": "HorizontalPodAutoscaler", "networkpolicy": "NetworkPolicy",
}

var managedVersionPattern = regexp.MustCompile(`^v[0-9]+(?:(?:alpha|beta)[0-9]+)?$`)

func manifestGroupVersion(manifest map[string]any, nodeType string) (schema.GroupVersion, error) {
	value, ok := manifest["apiVersion"].(string)
	if !ok || value == "" {
		return schema.GroupVersion{}, fmt.Errorf("%w: apiVersion must be a nonempty string", ErrInvalidApplicationData)
	}
	version, err := schema.ParseGroupVersion(value)
	if err != nil || !managedVersionPattern.MatchString(version.Version) || version.Group != "" && len(validation.IsDNS1123Subdomain(version.Group)) > 0 {
		return schema.GroupVersion{}, fmt.Errorf("%w: apiVersion is invalid", ErrInvalidApplicationData)
	}
	group := ""
	switch nodeType {
	case "deployment", "statefulset", "daemonset":
		group = "apps"
	case "job", "cronjob":
		group = "batch"
	case "ingress", "networkpolicy":
		group = "networking.k8s.io"
	case "hpa":
		group = "autoscaling"
	}
	if version.Group != group {
		return schema.GroupVersion{}, fmt.Errorf("%w: apiVersion group does not match node type", ErrInvalidApplicationData)
	}
	return version, nil
}

func (s *ApplicationDeliveryService) load(ctx context.Context, workspaceID, applicationID primitive.ObjectID) (*models.Application, error) {
	application, err := s.store.GetApplication(ctx, workspaceID, applicationID)
	if err != nil {
		return nil, mapDomainRepositoryError(err)
	}
	if application == nil || application.ID != applicationID || application.WorkspaceID != workspaceID || application.EnvironmentID.IsZero() {
		return nil, ErrApplicationNotFound
	}
	environment, err := s.store.GetEnvironment(ctx, workspaceID, application.EnvironmentID)
	if err != nil {
		return nil, mapDomainRepositoryError(err)
	}
	if environment == nil || environment.ID != application.EnvironmentID || environment.WorkspaceID != workspaceID {
		return nil, ErrEnvironmentNotFound
	}
	for key, expected := range map[string]string{"workspaceId": workspaceID.Hex(), "applicationId": applicationID.Hex(), "environmentId": application.EnvironmentID.Hex()} {
		if value, exists := application.DesiredState[key]; exists && value != expected {
			return nil, fmt.Errorf("%w: saved scope conflicts with application identity", ErrInvalidApplicationData)
		}
	}
	return application, nil
}

func applicationNodes(application *models.Application) ([]models.WorkflowNode, []models.ApplicationComponent, error) {
	encoded, err := json.Marshal(application.DesiredState["nodes"])
	if err != nil {
		return nil, nil, ErrInvalidApplicationData
	}
	var nodes []models.WorkflowNode
	if json.Unmarshal(encoded, &nodes) != nil || len(nodes) > 200 {
		return nil, nil, fmt.Errorf("%w: nodes must be an array of at most 200 nodes", ErrInvalidApplicationData)
	}
	components := make([]models.ApplicationComponent, 0, len(nodes))
	seen := map[string]bool{}
	seenLabels := map[string]bool{}
	for _, node := range nodes {
		if strings.TrimSpace(node.ID) == "" || len(node.ID) > 1024 || seen[node.ID] {
			return nil, nil, fmt.Errorf("%w: node IDs must be unique nonempty strings", ErrInvalidApplicationData)
		}
		seen[node.ID] = true
		label := managedmanifest.ComponentLabel(node.ID)
		if seenLabels[label] {
			return nil, nil, fmt.Errorf("%w: node component labels collide", ErrInvalidApplicationData)
		}
		seenLabels[label] = true
		components = append(components, models.ApplicationComponent{NodeID: node.ID, ComponentLabel: label})
	}
	sort.Slice(components, func(i, j int) bool { return components[i].NodeID < components[j].NodeID })
	return nodes, components, nil
}

func (s *ApplicationDeliveryService) Manifests(ctx context.Context, workspaceID, applicationID primitive.ObjectID) (models.ApplicationManifestResponse, error) {
	application, err := s.load(ctx, workspaceID, applicationID)
	if err != nil {
		return models.ApplicationManifestResponse{}, err
	}
	nodes, components, err := applicationNodes(application)
	if err != nil {
		return models.ApplicationManifestResponse{}, err
	}
	if len(nodes) == 0 {
		return models.ApplicationManifestResponse{}, fmt.Errorf("%w: saved desiredState has no managed nodes", ErrInvalidApplicationData)
	}
	encoded, _ := json.Marshal(application.DesiredState)
	digest := sha256.Sum256(encoded)
	revision := "r-" + hex.EncodeToString(digest[:12])
	result := models.ApplicationManifestResponse{WorkspaceID: workspaceID.Hex(), ApplicationID: applicationID.Hex(), EnvironmentID: application.EnvironmentID.Hex(), Revision: revision, Components: components, Manifests: []map[string]any{}, Findings: []models.ApplicationFinding{}}
	seenResources := map[string]bool{}
	checkNodes := make([]intentcheck.Node, 0, len(nodes))
	for _, node := range nodes {
		expectedKind, supported := managedKinds[node.Type]
		if !supported {
			return result, fmt.Errorf("%w: unsupported managed node type %s", ErrInvalidApplicationData, node.Type)
		}
		var manifests []map[string]any
		manifest, raw := node.Data["manifest"].(map[string]any)
		values, templated := node.Data["templateValues"].(map[string]any)
		if raw == templated {
			return result, fmt.Errorf("%w: each node requires exactly one manifest or templateValues object", ErrInvalidApplicationData)
		}
		if raw {
			manifests = []map[string]any{manifest}
		} else {
			if s.engine == nil {
				return result, fmt.Errorf("%w: template engine unavailable", ErrInvalidApplicationData)
			}
			manifests, err = s.engine.RenderToManifests("core/"+node.Type, values)
			if err != nil {
				return result, fmt.Errorf("%w: template generation failed", ErrInvalidApplicationData)
			}
		}
		identity := managedmanifest.Identity{WorkspaceID: workspaceID.Hex(), ApplicationID: applicationID.Hex(), EnvironmentID: application.EnvironmentID.Hex(), Component: managedmanifest.ComponentLabel(node.ID), Release: revision}
		stampedForNode := make([]map[string]any, 0, len(manifests))
		for _, manifest := range manifests {
			if manifest["kind"] != expectedKind {
				return result, fmt.Errorf("%w: generated kind does not match node type", ErrInvalidApplicationData)
			}
			version, versionErr := manifestGroupVersion(manifest, node.Type)
			if versionErr != nil {
				return result, versionErr
			}
			stamped, stampErr := managedmanifest.Stamp(manifest, identity)
			if stampErr != nil {
				return result, fmt.Errorf("%w: %s", ErrInvalidApplicationData, stampErr)
			}
			metadata := stamped["metadata"].(map[string]any)
			name, ok := metadata["name"].(string)
			if !ok || name == "" || len(validation.IsDNS1123Subdomain(name)) > 0 {
				return result, fmt.Errorf("%w: generated resource name is invalid", ErrInvalidApplicationData)
			}
			namespace := "default"
			if value, exists := metadata["namespace"]; exists {
				text, ok := value.(string)
				if !ok || text == "" || len(validation.IsDNS1123Label(text)) > 0 {
					return result, fmt.Errorf("%w: generated resource namespace is invalid", ErrInvalidApplicationData)
				}
				namespace = text
			}
			key := fmt.Sprintf("%s/%s/%s/%s", version.Group, expectedKind, namespace, name)
			if seenResources[key] {
				return result, fmt.Errorf("%w: duplicate generated resource", ErrInvalidApplicationData)
			}
			seenResources[key] = true
			data, marshalErr := yaml.Marshal(stamped)
			if marshalErr != nil {
				return result, ErrInvalidApplicationData
			}
			if len(result.Manifests) > 0 {
				result.YAML += "---\n"
			}
			result.YAML += string(data)
			if len(result.YAML) > 2<<20 {
				return result, fmt.Errorf("%w: generated manifests exceed two MiB", ErrInvalidApplicationData)
			}
			result.Manifests = append(result.Manifests, stamped)
			stampedForNode = append(stampedForNode, stamped)
		}
		checkNodes = append(checkNodes, intentcheck.Node{ID: node.ID, Type: node.Type, ComponentLabel: managedmanifest.ComponentLabel(node.ID), Manifests: stampedForNode})
	}
	result.Findings = applicationFindings(intentcheck.Check(checkNodes))
	return result, nil
}

// applicationFindings converts offline intent-check results into the additive
// response field, keeping the pkg type out of the API model.
func applicationFindings(findings []intentcheck.Finding) []models.ApplicationFinding {
	converted := make([]models.ApplicationFinding, 0, len(findings))
	for _, finding := range findings {
		converted = append(converted, models.ApplicationFinding{Code: finding.Code, Severity: string(finding.Severity), NodeID: finding.NodeID, ComponentLabel: finding.ComponentLabel, FieldPath: finding.FieldPath, Message: finding.Message})
	}
	return converted
}

func (s *ApplicationDeliveryService) Costs(ctx context.Context, workspaceID, applicationID, integrationID primitive.ObjectID, query OpenCostQuery) (models.ApplicationCostResponse, error) {
	application, err := s.load(ctx, workspaceID, applicationID)
	if err != nil {
		return models.ApplicationCostResponse{}, err
	}
	_, components, err := applicationNodes(application)
	if err != nil {
		return models.ApplicationCostResponse{}, err
	}
	query.WorkspaceID = workspaceID.Hex()
	query.ApplicationID = applicationID.Hex()
	query.EnvironmentID = application.EnvironmentID.Hex()
	query.GroupBy = []string{"workspace", "application", "environment", "component"}
	costs, err := s.costs.Query(ctx, workspaceID, integrationID, query)
	if err != nil {
		return models.ApplicationCostResponse{}, err
	}
	result := models.ApplicationCostResponse{WorkspaceID: workspaceID.Hex(), ApplicationID: applicationID.Hex(), EnvironmentID: application.EnvironmentID.Hex(), IntegrationID: integrationID.Hex(), Costs: costs, Components: []models.ApplicationComponentCost{}}
	byLabel := map[string]float64{}
	known := map[string]bool{}
	for _, component := range components {
		known[component.ComponentLabel] = true
	}
	for _, item := range costs.Items {
		if !known[item.Attribution.Component] {
			result.UnmappedComponentCount++
			continue
		}
		byLabel[item.Attribution.Component] += item.Cost
	}
	for _, component := range components {
		row := models.ApplicationComponentCost{ApplicationComponent: component, Status: models.CostUnknown}
		if value, ok := byLabel[component.ComponentLabel]; ok && (costs.Status == models.CostAvailable || costs.Status == models.CostStale) {
			row.Status = costs.Status
			row.Cost = &value
		} else if costs.Status != models.CostAvailable && costs.Status != models.CostStale {
			row.Status = costs.Status
		}
		result.Components = append(result.Components, row)
	}
	return result, nil
}
