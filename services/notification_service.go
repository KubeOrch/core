package services

import (
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var ErrLegacyPersonalInboxRetired = errors.New("global personal notification execution retired; use workspace inbox follows")

// Compatibility functions cannot insert, infer ownership, read legacy payloads
// or publish an asynchronous personal stream in either deployment mode.
func CreateNotification(primitive.ObjectID, models.NotificationType, string, string, string, string) (*models.Notification, error) {
	return nil, ErrLegacyPersonalInboxRetired
}
func GetNotifications(primitive.ObjectID, int, int) ([]models.Notification, int64, error) {
	return nil, 0, ErrLegacyPersonalInboxRetired
}
func GetUnreadCount(primitive.ObjectID) (int64, error) { return 0, ErrLegacyPersonalInboxRetired }
func MarkNotificationRead(primitive.ObjectID, primitive.ObjectID) error {
	return ErrLegacyPersonalInboxRetired
}
func MarkAllNotificationsRead(primitive.ObjectID) (int64, error) {
	return 0, ErrLegacyPersonalInboxRetired
}
