package repositories

import (
	"context"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Personal inbox mutations share the policy fence already honored by membership
// mutations. The exact recipient membership (including grants) is required;
// allowing a viewer here does not authorize any publication or workspace edit.
func (r *WorkspaceRepository) AcquireInboxPolicy(ctx context.Context, m models.Membership, claim primitive.ObjectID) (time.Time, error) {
	if m.ID.IsZero() || m.WorkspaceID.IsZero() || m.UserID.IsZero() || claim.IsZero() || m.Status != models.MembershipStatusActive || !m.Role.IsValid() || m.AccessScope.Validate() != nil {
		return time.Time{}, models.ErrWorkspaceInboxConflict
	}
	revision := any(m.AccessScopeRevision)
	if m.AccessScopeRevision == 0 {
		revision = bson.M{"$in": bson.A{0, nil}}
	}
	filter := bson.M{"_id": m.WorkspaceID, "memberships": bson.M{"$elemMatch": bson.M{"_id": m.ID, "workspace_id": m.WorkspaceID, "user_id": m.UserID, "role": m.Role, "status": models.MembershipStatusActive, "access_scope_revision": revision, "access_scope": m.AccessScope}}}
	requireNoBuildPublication(filter)
	pipeline := mongo.Pipeline{{{Key: "$set", Value: bson.M{"build_publication": bson.M{"claim_id": claim, "actor_id": m.UserID, "expires_at": bson.M{"$add": bson.A{"$$NOW", BuildPublicationLeaseMilliseconds}}}}}}}
	var result struct {
		Lease struct {
			ExpiresAt time.Time `bson:"expires_at"`
		} `bson:"build_publication"`
	}
	err := r.collection.FindOneAndUpdate(ctx, filter, pipeline, options.FindOneAndUpdate().SetReturnDocument(options.After).SetProjection(bson.M{"build_publication.expires_at": 1})).Decode(&result)
	if err != nil {
		return time.Time{}, inboxError(err)
	}
	if result.Lease.ExpiresAt.IsZero() {
		return time.Time{}, models.ErrWorkspaceInboxUnavailable
	}
	return result.Lease.ExpiresAt.Add(-time.Duration(BuildPublicationLeaseMilliseconds) * time.Millisecond), nil
}
