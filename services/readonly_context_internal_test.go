package services

import (
	"github.com/KubeOrch/core/models"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestContextTimesRejectFutureEvidenceAndAcceptCollectionCompletion(t *testing.T) {
	started := time.Now().UTC()
	received := started.Add(time.Millisecond)
	finished := received.Add(time.Millisecond)
	context := models.ReadOnlyContext{GeneratedAt: started, Sources: []models.ContextSource{{ReceivedAt: &received}}, Observations: []models.ContextObservation{{ObservedAt: received}}}
	require.False(t, contextTimesValid(context), "entry time must not label concurrently ingested evidence as current")
	context.GeneratedAt = finished
	require.True(t, contextTimesValid(context))
	future := finished.Add(time.Hour)
	context.Observations[0].ObservedAt = future
	require.False(t, contextTimesValid(context), "future clock evidence must not claim freshness")
}
