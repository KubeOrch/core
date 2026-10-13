package models

import (
	"errors"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type NotificationChannelScope struct{ WorkspaceID, UserID primitive.ObjectID }

var ErrNotificationChannelNotFound = errors.New("notification channel not found")
var ErrNotificationChannelConflict = errors.New("notification channel changed or delivery already attempted")
