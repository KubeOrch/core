package repositories

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const WorkspaceCredentialBSONLimit = 1 << 20

// A receipt ciphertext is capped at 16 KiB. Reserve twice that plus the fields
// removed by revocation; even the largest retained outcome cannot block revoke.
const WorkspaceCredentialTerminalReserve = 32 << 10
const WorkspaceCredentialTestResultReserve = 2048

var ErrWorkspaceCredentialUnavailable = errors.New("credential metadata unavailable")
var ErrWorkspaceCredentialManagementRetired = errors.New("credential management retired; use explicit workspace credential operations")

// The scope predicate is applied before BSON size checks or decoding. No
// cross-workspace credential document is loaded to establish a negative result.
func FindWorkspaceCredentialRaw(ctx context.Context, collection *mongo.Collection, filter bson.M) (bson.Raw, error) {
	bounded := bson.M{}
	for key, value := range filter {
		bounded[key] = value
	}
	sizePredicate := bson.M{"$lte": bson.A{bson.M{"$bsonSize": "$$ROOT"}, int64(WorkspaceCredentialBSONLimit)}}
	if existing, present := bounded["$expr"]; present {
		bounded["$expr"] = bson.M{"$and": bson.A{existing, sizePredicate}}
	} else {
		bounded["$expr"] = sizePredicate
	}
	raw, err := collection.FindOne(ctx, bounded).Raw()
	if errors.Is(err, mongo.ErrNoDocuments) {
		probe := collection.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
		if probe == nil {
			return nil, ErrWorkspaceCredentialUnavailable
		}
		if !errors.Is(probe, mongo.ErrNoDocuments) {
			return nil, probe
		}
	}
	return raw, err
}

// Exact BSON equality preserves unknown legacy fields and uncertain consumer
// claims. A concurrent claim, including a malformed one, defeats replacement.
func SwapWorkspaceCredentialRaw(ctx context.Context, collection *mongo.Collection, id primitive.ObjectID, old bson.Raw, replacement any) error {
	filter := bson.M{"_id": id, "$expr": bson.M{"$eq": bson.A{"$$ROOT", bson.M{"$literal": old}}}}
	result, err := collection.ReplaceOne(ctx, filter, replacement)
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return mongo.ErrNoDocuments
	}
	return nil
}

// This explicit bounded startup upgrade only removes the historical global
// registry display-name uniqueness rule. An unexpected index with this name is
// an operator reconciliation case; no other index is changed.
func EnsureWorkspaceCredentialIndexes(parent context.Context, db *mongo.Database) error {
	if db == nil {
		return ErrWorkspaceCredentialUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	indexes, err := db.Collection("registries").Indexes().List(ctx)
	if err != nil {
		var command mongo.CommandError
		if errors.As(err, &command) && command.Code == 26 {
			return nil
		}
		return err
	}
	defer func() { _ = indexes.Close(ctx) }()
	legacy := false
	for indexes.Next(ctx) {
		raw := indexes.Current
		name, ok := raw.Lookup("name").StringValueOK()
		if !ok || name != "unique_name" {
			continue
		}
		keys, ok := raw.Lookup("key").DocumentOK()
		if !ok {
			return ErrWorkspaceCredentialUnavailable
		}
		elements, keyErr := keys.Elements()
		unique, uniqueOK := raw.Lookup("unique").BooleanOK()
		if keyErr != nil || len(elements) != 1 || elements[0].Key() != "name" || !uniqueOK || !unique {
			return ErrWorkspaceCredentialUnavailable
		}
		value, valueOK := elements[0].Value().AsInt64OK()
		if !valueOK || value != 1 {
			return ErrWorkspaceCredentialUnavailable
		}
		if _, exists := raw.LookupErr("partialFilterExpression"); exists == nil {
			return ErrWorkspaceCredentialUnavailable
		}
		if sparse, exists := raw.Lookup("sparse").BooleanOK(); exists && sparse {
			return ErrWorkspaceCredentialUnavailable
		}
		legacy = true
	}
	if err = indexes.Err(); err != nil {
		return err
	}
	if legacy {
		_, err = db.Collection("registries").Indexes().DropOne(ctx, "unique_name")
	}
	return err
}
