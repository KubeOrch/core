package repositories

import (
	"context"
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"time"
)

func (r *WorkspaceRepository) SetMembershipAccessScope(ctx context.Context, workspace, actor, member primitive.ObjectID, scope *models.ResourceAccessScope, expectedRevision int64) (*models.Workspace, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	target := bson.M{"_id": member, "status": models.MembershipStatusActive}
	if expectedRevision == 0 {
		target["$or"] = bson.A{bson.M{"access_scope_revision": 0}, bson.M{"access_scope_revision": bson.M{"$exists": false}}}
	} else {
		target["access_scope_revision"] = expectedRevision
	}
	if scope != nil {
		target["role"] = bson.M{"$nin": bson.A{models.MembershipRoleOwner, models.MembershipRoleAdmin}}
	}
	filter := bson.M{"_id": workspace, "memberships": bson.M{"$all": bson.A{
		bson.M{"$elemMatch": bson.M{"user_id": actor, "status": models.MembershipStatusActive, "role": bson.M{"$in": bson.A{models.MembershipRoleOwner, models.MembershipRoleAdmin}}, "access_scope": nil}},
		bson.M{"$elemMatch": target},
	}}}
	requireNoBuildPublication(filter)
	now := time.Now().UTC()
	update := bson.M{"$inc": bson.M{"memberships.$[member].access_scope_revision": 1}, "$set": bson.M{"memberships.$[member].updated_at": now, "updated_at": now}}
	if scope == nil {
		update["$unset"] = bson.M{"memberships.$[member].access_scope": ""}
	} else {
		update["$set"].(bson.M)["memberships.$[member].access_scope"] = scope
	}
	var result models.Workspace
	err := r.collection.FindOneAndUpdate(ctx, filter, update, options.FindOneAndUpdate().SetArrayFilters(options.ArrayFilters{Filters: []interface{}{bson.M{"member._id": member}}}).SetReturnDocument(options.After)).Decode(&result)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrConcurrentUpdate
	}
	return &result, err
}
