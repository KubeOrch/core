package repositories

import (
	"context"
	"errors"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
)

type TerminalTicketRepository struct{ db *mongo.Database }

func NewTerminalTicketRepository(db *mongo.Database) *TerminalTicketRepository {
	return &TerminalTicketRepository{db: db}
}

func (r *TerminalTicketRepository) collection() (*mongo.Collection, error) {
	db := r.db
	if db == nil {
		db = database.Database
	}
	if db == nil {
		return nil, errors.New("terminal ticket database unavailable")
	}
	return db.Collection("terminal_tickets", options.Collection().SetWriteConcern(writeconcern.Majority())), nil
}

func (r *TerminalTicketRepository) EnsureIndexes(ctx context.Context) error {
	coll, err := r.collection()
	if err != nil {
		return err
	}
	// The built-in unique _id index prevents digest collisions. TTL is cleanup;
	// expiry is always enforced within the atomic consume predicate.
	_, err = coll.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetName("terminal_ticket_expiry").SetExpireAfterSeconds(0)})
	return err
}

func (r *TerminalTicketRepository) Insert(ctx context.Context, ticket models.TerminalTicket) error {
	coll, err := r.collection()
	if err != nil {
		return err
	}
	_, err = coll.InsertOne(ctx, ticket)
	return err
}

func (r *TerminalTicketRepository) Consume(ctx context.Context, hash string, binding models.TerminalTicketBinding, now time.Time) (*models.TerminalTicket, error) {
	coll, err := r.collection()
	if err != nil {
		return nil, err
	}
	filter := bson.M{"_id": hash, "resource_id": binding.ResourceID, "audience": binding.Audience, "method": binding.Method, "expires_at": bson.M{"$gt": now}, "used_at": nil}
	if !binding.UserID.IsZero() {
		filter["user_id"] = binding.UserID
	}
	var ticket models.TerminalTicket
	err = coll.FindOneAndUpdate(ctx, filter, bson.M{"$set": bson.M{"used_at": now}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&ticket)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ticket, nil
}
