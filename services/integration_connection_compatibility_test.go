package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	"testing"
)

func TestFakeIntegrationAdapterLifecycleStatesAreDeterministic(t *testing.T) {
	states := []models.IntegrationStatus{models.IntegrationHealthy, models.IntegrationDegraded, models.IntegrationDisconnected, models.IntegrationUnauthorized, models.IntegrationUnsupported}
	for _, state := range states {
		a := FakeIntegrationAdapter{ProviderName: "fixture", Result: IntegrationCheckResult{Status: state, RetryAfter: 0}}
		got, e := a.Check(context.Background(), nil)
		if e != nil || got.Status != state {
			t.Fatalf("state %s: %#v %v", state, got, e)
		}
	}
}
