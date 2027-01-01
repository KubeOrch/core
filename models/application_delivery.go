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
	Findings      []ApplicationFinding   `json:"findings"`
	YAML          string                 `json:"yaml"`
}

// ApplicationFinding is one offline intent-check result for a generated
// manifest. Findings are additive information; they never abort an export.
type ApplicationFinding struct {
	Code           string `json:"code"`
	Severity       string `json:"severity"`
	NodeID         string `json:"nodeId"`
	ComponentLabel string `json:"componentLabel"`
	FieldPath      string `json:"fieldPath"`
	Message        string `json:"message"`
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
