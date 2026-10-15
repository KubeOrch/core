package services

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

var ErrAlertSourceUnauthorized = errors.New("alert source authorization unavailable")

// Retired personal producers cannot re-open a workflow read lease or consult
// old shared/default cluster authority. Canonical alerts use their scoped gate.
func acquireLegacyAlertSource(context.Context, primitive.ObjectID, models.AlertRuleType, map[string]interface{}) (func(), error) {
	return nil, ErrAlertSourceUnauthorized
}
func acquireLegacyAlertSourceCollections(context.Context, *mongo.Collection, *mongo.Collection, primitive.ObjectID, models.AlertRuleType, map[string]interface{}) (func(), error) {
	return nil, ErrAlertSourceUnauthorized
}
