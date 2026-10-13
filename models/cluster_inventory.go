package models

import "time"

// ObservedCluster is one namespace-bound Observe connection. Its ID is the
// registration identity, never a global cluster name or a direct credential.
type ObservedCluster struct {
	ID            string     `json:"id"`
	WorkspaceID   string     `json:"workspaceId"`
	EnvironmentID string     `json:"environmentId"`
	Namespace     string     `json:"namespace"`
	Name          string     `json:"name"`
	Transport     string     `json:"transport"`
	Status        string     `json:"status"`
	Stale         bool       `json:"stale"`
	ReceivedAt    *time.Time `json:"receivedAt,omitempty"`
	ObjectCount   int        `json:"objectCount"`
}

type ObservedClusterList struct {
	Items    []ObservedCluster `json:"items"`
	PageInfo PageInfo          `json:"pageInfo"`
}

type ObservedResource struct {
	ID string `json:"id"`
	AgentObservedObject
}

type ObservedInventory struct {
	Cluster ObservedCluster    `json:"cluster"`
	Items   []ObservedResource `json:"items"`
}
