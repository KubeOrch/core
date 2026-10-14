package services

import (
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
)

func TestLegacyAlertRetiredDirectPersistenceAndSyntheticFire(t *testing.T) {
	s := &AlertService{}
	require.ErrorIs(t, s.FireAlert(t.Context(), &models.AlertRule{UserID: primitive.NewObjectID()}, "private", map[string]interface{}{"cluster_name": "legacy"}), ErrLegacyAlertRetired)
	require.ErrorIs(t, s.CreateRule(t.Context(), &models.AlertRule{}), ErrLegacyAlertRetired)
	require.ErrorIs(t, s.AcknowledgeEvent(t.Context(), primitive.NewObjectID(), primitive.NewObjectID()), ErrLegacyAlertRetired)
	repo := repositories.NewAlertRepository()
	require.ErrorIs(t, repo.CreateEvent(t.Context(), &models.AlertEvent{}), repositories.ErrLegacyAlertRetired)
	_, err := repo.GetEnabledRules(t.Context())
	require.ErrorIs(t, err, repositories.ErrLegacyAlertRetired)
}
