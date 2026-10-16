package services

import (
	"context"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// SearchResults contains the unified search results
type SearchResults struct {
	Workflows []WorkflowSearchResult `json:"workflows"`
	Resources []ResourceSearchResult `json:"resources"`
	Clusters  []ClusterSearchResult  `json:"clusters"`
}

// WorkflowSearchResult represents a workflow in search results
type WorkflowSearchResult struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status"`
}

// ResourceSearchResult represents a resource in search results
type ResourceSearchResult struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Namespace   string `json:"namespace"`
	Type        string `json:"type"`
	ClusterName string `json:"clusterName"`
}

// ClusterSearchResult represents a cluster in search results
type ClusterSearchResult struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Status      string `json:"status"`
}

// Search performs a unified search across workflows, resources, and clusters
func Search(userID primitive.ObjectID, query string) (*SearchResults, error) {
	return nil, ErrLegacyWorkflowRetired
}

func searchWorkflows(ctx context.Context, userID primitive.ObjectID, query string) ([]WorkflowSearchResult, error) {
	return nil, ErrLegacyWorkflowRetired
}

func searchResources(ctx context.Context, userID primitive.ObjectID, query string) ([]ResourceSearchResult, error) {
	return nil, ErrLegacyWorkflowRetired
}

func searchClusters(ctx context.Context, userID primitive.ObjectID, query string) ([]ClusterSearchResult, error) {
	return nil, ErrLegacyWorkflowRetired
}
