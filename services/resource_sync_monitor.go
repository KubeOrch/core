package services

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

// No tenant identity can be inferred by iterating personal users and clusters.
type ResourceSyncMonitor struct{}

func NewResourceSyncMonitor(time.Duration) *ResourceSyncMonitor     { return &ResourceSyncMonitor{} }
func (m *ResourceSyncMonitor) Start()                               {}
func (m *ResourceSyncMonitor) Stop()                                {}
func (m *ResourceSyncMonitor) SyncUserResources(primitive.ObjectID) {}
