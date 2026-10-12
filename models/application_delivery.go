package models

type ApplicationComponent struct {
	NodeID         string `json:"nodeId"`
	ComponentLabel string `json:"componentLabel"`
}

type ApplicationManifestResponse struct {
	WorkspaceID   string                 `json:"workspaceId"`
	ApplicationID string                 `json:"applicationId"`
	EnvironmentID string                 `json:"environmentId"`
	Revision      string                 `json:"revision"`
	Components    []ApplicationComponent `json:"components"`
	Manifests     []map[string]any       `json:"manifests"`
	YAML          string                 `json:"yaml"`
}

type ApplicationComponentCost struct {
	ApplicationComponent
	Status CostDataStatus `json:"status"`
	Cost   *float64       `json:"cost,omitempty"`
}

type ApplicationCostResponse struct {
	WorkspaceID            string                     `json:"workspaceId"`
	ApplicationID          string                     `json:"applicationId"`
	EnvironmentID          string                     `json:"environmentId"`
	IntegrationID          string                     `json:"integrationId"`
	Costs                  OpenCostCostResponse       `json:"costs"`
	Components             []ApplicationComponentCost `json:"components"`
	UnmappedComponentCount int                        `json:"unmappedComponentCount"`
}
