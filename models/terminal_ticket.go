package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// The _id is a SHA-256 digest. Plaintext bearer tickets never enter MongoDB.
// These tickets grant legacy Community resource access; hosted execution stays
// disabled until workspace/environment/namespace authorization is available.
type TerminalTicket struct {
	Hash       string             `bson:"_id"`
	UserID     primitive.ObjectID `bson:"user_id"`
	ResourceID primitive.ObjectID `bson:"resource_id"`
	Audience   string             `bson:"audience"`
	Method     string             `bson:"method"`
	ExpiresAt  time.Time          `bson:"expires_at"`
	UsedAt     *time.Time         `bson:"used_at"`
}

type TerminalTicketBinding struct {
	UserID     primitive.ObjectID
	ResourceID primitive.ObjectID
	Audience   string
	Method     string
}
