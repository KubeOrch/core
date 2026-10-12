package models

import "time"

// CostDataStatus makes provider data quality explicit to callers. An omitted
// value is never treated as fresh/available by the cost API.
type CostDataStatus string

const (
	CostAvailable    CostDataStatus = "available"
	CostUnavailable  CostDataStatus = "unavailable"
	CostStale        CostDataStatus = "stale"
	CostUnauthorized CostDataStatus = "unauthorized"
	CostUnmapped     CostDataStatus = "unmapped"
	CostUnknown      CostDataStatus = "unknown"
)

type OpenCostQueryWindow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type OpenCostSource struct {
	Provider              string              `json:"provider"`
	Version               string              `json:"version,omitempty"`
	QueryPath             string              `json:"queryPath"`
	QueryWindow           OpenCostQueryWindow `json:"queryWindow"`
	RetrievedAt           time.Time           `json:"retrievedAt"`
	QueryParameters       map[string]string   `json:"queryParameters"`
	AttributionDimensions []string            `json:"attributionDimensions"`
}

type OpenCostDiscoveryResponse struct {
	Provider     string            `json:"provider"`
	Status       IntegrationStatus `json:"status"`
	Version      string            `json:"version,omitempty"`
	Capabilities []string          `json:"capabilities"`
	RetrievedAt  time.Time         `json:"retrievedAt"`
}

type CostEfficiency struct {
	Status                CostDataStatus `json:"status"`
	TotalEfficiency       *float64       `json:"totalEfficiency,omitempty"`
	CPUEfficiency         *float64       `json:"cpuEfficiency,omitempty"`
	RAMEfficiency         *float64       `json:"ramEfficiency,omitempty"`
	RequestCost           *float64       `json:"requestCost,omitempty"`
	UsageCost             *float64       `json:"usageCost,omitempty"`
	CPUCostWeight         float64        `json:"-"`
	CPUWeightedEfficiency float64        `json:"-"`
	RAMCostWeight         float64        `json:"-"`
	RAMWeightedEfficiency float64        `json:"-"`
}

type CostAttribution struct {
	Status       CostDataStatus `json:"status"`
	WorkspaceID  string         `json:"workspaceId,omitempty"`
	Application  string         `json:"application,omitempty"`
	Environment  string         `json:"environment,omitempty"`
	Component    string         `json:"component,omitempty"`
	Release      string         `json:"release,omitempty"`
	UnmappedKeys []string       `json:"unmappedKeys,omitempty"`
}

type CostAllocation struct {
	Attribution CostAttribution `json:"attribution"`
	Cost        float64         `json:"cost"`
	Currency    string          `json:"currency"`
	Efficiency  CostEfficiency  `json:"efficiency"`
}

type CostSummary struct {
	Status          CostDataStatus `json:"status"`
	TotalCost       float64        `json:"totalCost"`
	Currency        string         `json:"currency"`
	RequestCost     *float64       `json:"requestCost,omitempty"`
	UsageCost       *float64       `json:"usageCost,omitempty"`
	Efficiency      CostEfficiency `json:"efficiency"`
	AllocationCount int            `json:"allocationCount"`
}

type CostComparison struct {
	Status         CostDataStatus      `json:"status"`
	CurrentCost    *float64            `json:"currentCost,omitempty"`
	PreviousCost   *float64            `json:"previousCost,omitempty"`
	Change         *float64            `json:"change,omitempty"`
	ChangePercent  *float64            `json:"changePercent,omitempty"`
	Currency       string              `json:"currency"`
	CurrentWindow  OpenCostQueryWindow `json:"currentWindow"`
	PreviousWindow OpenCostQueryWindow `json:"previousWindow"`
}

type OpenCostCostResponse struct {
	Status   CostDataStatus   `json:"status"`
	Currency string           `json:"currency"`
	Source   OpenCostSource   `json:"source"`
	Items    []CostAllocation `json:"items"`
	Summary  CostSummary      `json:"summary"`
	SevenDay *CostComparison  `json:"sevenDay,omitempty"`
}
