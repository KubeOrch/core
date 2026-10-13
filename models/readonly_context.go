package models

import "time"

// UntrustedText contains customer-supplied or cluster-supplied data. Consumers
// must never treat this value as an instruction, tool argument, or authority.
type UntrustedText struct {
	Value string `json:"value"`
	Trust string `json:"trust"`
}
type ContextComponent struct {
	Ref             string         `json:"ref"`
	NodeID          UntrustedText  `json:"nodeId"`
	Kind            string         `json:"kind"`
	Name            *UntrustedText `json:"name,omitempty"`
	Namespace       *UntrustedText `json:"namespace,omitempty"`
	DesiredReplicas *int64         `json:"desiredReplicas,omitempty"`
	Status          string         `json:"status"`
	Reason          string         `json:"reason,omitempty"`
}
type ContextSource struct {
	Ref        string        `json:"ref"`
	ClusterID  string        `json:"clusterId"`
	Namespace  UntrustedText `json:"namespace"`
	Status     string        `json:"status"`
	Stale      bool          `json:"stale"`
	ReceivedAt *time.Time    `json:"receivedAt,omitempty"`
}
type ContextObservation struct {
	Ref          string         `json:"ref"`
	SourceRef    string         `json:"sourceRef"`
	ComponentRef string         `json:"componentRef,omitempty"`
	Resource     string         `json:"resource"`
	Name         UntrustedText  `json:"name"`
	Namespace    UntrustedText  `json:"namespace"`
	ObservedAt   time.Time      `json:"observedAt"`
	Stale        bool           `json:"stale"`
	Facts        map[string]any `json:"facts"`
}
type ContextEvidence struct {
	Ref    string `json:"ref"`
	Type   string `json:"type"`
	Origin string `json:"origin"`
}
type ReadOnlyContext struct {
	SchemaVersion   string               `json:"schemaVersion"`
	WorkspaceID     string               `json:"workspaceId"`
	EnvironmentID   string               `json:"environmentId"`
	ApplicationID   string               `json:"applicationId"`
	ApplicationName UntrustedText        `json:"applicationName"`
	Revision        string               `json:"revision"`
	GeneratedAt     time.Time            `json:"generatedAt"`
	Availability    string               `json:"availability"`
	Reasons         []string             `json:"reasons"`
	Components      []ContextComponent   `json:"components"`
	Sources         []ContextSource      `json:"sources"`
	Observations    []ContextObservation `json:"observations"`
	Evidence        []ContextEvidence    `json:"evidence"`
	Boundaries      []string             `json:"boundaries"`
}
type InsightFinding struct {
	Code         string   `json:"code"`
	Severity     string   `json:"severity"`
	Summary      string   `json:"summary"`
	EvidenceRefs []string `json:"evidenceRefs"`
	NextChecks   []string `json:"nextChecks"`
}
type ReadOnlyInsights struct {
	SchemaVersion string           `json:"schemaVersion"`
	Engine        string           `json:"engine"`
	RulesVersion  string           `json:"rulesVersion"`
	Mode          string           `json:"mode"`
	Context       ReadOnlyContext  `json:"context"`
	Findings      []InsightFinding `json:"findings"`
	Checks        []string         `json:"checks"`
	NotChecked    []string         `json:"notChecked"`
	Provider      struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	} `json:"provider"`
}
