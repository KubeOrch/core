package repositories

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var ErrLegacyAlertRetired = errors.New("global alert persistence retired; use workspace Observe alerts")

type AlertRepository struct{}

func NewAlertRepository() *AlertRepository { return &AlertRepository{} }
func (*AlertRepository) CreateRule(ctx context.Context, rule *models.AlertRule) error {
	return ErrLegacyAlertRetired
}
func (*AlertRepository) GetRuleByID(ctx context.Context, id primitive.ObjectID) (*models.AlertRule, error) {
	return nil, ErrLegacyAlertRetired
}
func (*AlertRepository) ListRulesByUser(ctx context.Context, userID primitive.ObjectID, ruleType string, severity string, enabled *bool) ([]models.AlertRule, error) {
	return nil, ErrLegacyAlertRetired
}
func (*AlertRepository) GetEnabledRules(ctx context.Context) ([]models.AlertRule, error) {
	return nil, ErrLegacyAlertRetired
}
func (*AlertRepository) UpdateRule(ctx context.Context, rule *models.AlertRule) error {
	return ErrLegacyAlertRetired
}
func (*AlertRepository) DeleteRule(ctx context.Context, id primitive.ObjectID) error {
	return ErrLegacyAlertRetired
}
func (*AlertRepository) ToggleRule(ctx context.Context, id primitive.ObjectID, enabled bool) error {
	return ErrLegacyAlertRetired
}
func (*AlertRepository) UpdateRuleTrigger(ctx context.Context, id primitive.ObjectID) error {
	return ErrLegacyAlertRetired
}
func (*AlertRepository) CreateEvent(ctx context.Context, event *models.AlertEvent) error {
	return ErrLegacyAlertRetired
}
func (*AlertRepository) ListEventsByUser(ctx context.Context, userID primitive.ObjectID, severity string, status string, ruleType string, page int, limit int) ([]models.AlertEvent, int64, error) {
	return nil, 0, ErrLegacyAlertRetired
}
func (*AlertRepository) UpdateEventStatus(ctx context.Context, id primitive.ObjectID, status models.AlertEventStatus, acknowledgedBy *primitive.ObjectID) error {
	return ErrLegacyAlertRetired
}
func (*AlertRepository) GetActiveEventsByRule(ctx context.Context, ruleID primitive.ObjectID) ([]models.AlertEvent, error) {
	return nil, ErrLegacyAlertRetired
}
func (*AlertRepository) CountActiveEventsByUser(ctx context.Context, userID primitive.ObjectID) (int64, error) {
	return 0, ErrLegacyAlertRetired
}
func (*AlertRepository) CountEventsBySeverity(ctx context.Context, userID primitive.ObjectID) (map[string]int64, error) {
	return nil, ErrLegacyAlertRetired
}
func (*AlertRepository) ResolveEventsByRule(ctx context.Context, ruleID primitive.ObjectID) error {
	return ErrLegacyAlertRetired
}
