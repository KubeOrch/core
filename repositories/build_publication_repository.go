package repositories

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var ErrBuildPublicationConflict = errors.New("build publication state changed")

// Publication fences outlive the service's 30 second operation deadline by a
// full minute. Mongo's clock controls expiry; expired workers cannot resume a
// database operation through the already cancelled operation context.
const BuildPublicationLeaseMilliseconds int64 = 90000

func buildImmutableEqual(a, b any) bool {
	return reflect.DeepEqual(normalizeBuildBSON(a), normalizeBuildBSON(b))
}
func normalizeBuildBSON(value any) any {
	switch item := value.(type) {
	case bson.D:
		result := bson.M{}
		for _, entry := range item {
			result[entry.Key] = normalizeBuildBSON(entry.Value)
		}
		return result
	case bson.M:
		result := bson.M{}
		for key, entry := range item {
			result[key] = normalizeBuildBSON(entry)
		}
		return result
	case bson.A:
		result := make([]any, len(item))
		for i, entry := range item {
			result[i] = normalizeBuildBSON(entry)
		}
		return result
	default:
		return value
	}
}

func applicationBuildPublicationBusy(ctx context.Context, coll *mongo.Collection, workspace, application primitive.ObjectID) (bool, error) {
	count, err := coll.CountDocuments(ctx, bson.M{"_id": application, "workspace_id": workspace, "$expr": bson.M{"$gt": bson.A{bson.M{"$ifNull": bson.A{"$build_publication.expires_at", time.Unix(0, 0)}}, "$$NOW"}}}, options.Count().SetLimit(1))
	return count > 0, err
}

func publicationLeaseAvailable(field string) bson.M {
	return bson.M{"$expr": bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$" + field + ".expires_at", time.Unix(0, 0)}}, "$$NOW"}}}
}

func requireNoBuildPublication(filter bson.M) {
	guard := publicationLeaseAvailable("build_publication")
	if existing, ok := filter["$and"]; ok {
		filter["$and"] = append(existing.(bson.A), guard)
	} else {
		filter["$and"] = bson.A{guard}
	}
}

// AcquireBuildPublicationPolicy is a short current-policy critical section,
// not a job-long membership lock. Membership mutations use the same document
// predicate, so their linearization point cannot fall inside this section.
func (r *WorkspaceRepository) AcquireBuildPublicationPolicy(ctx context.Context, workspace, actor, claim primitive.ObjectID) error {
	filter := authorizedWorkspaceFilter(workspace, actor, []models.MembershipRole{models.MembershipRoleOwner, models.MembershipRoleAdmin})
	filter["memberships"].(bson.M)["$elemMatch"].(bson.M)["access_scope"] = nil
	requireNoBuildPublication(filter)
	pipeline := mongo.Pipeline{{{Key: "$set", Value: bson.M{"build_publication": bson.M{"claim_id": claim, "actor_id": actor, "expires_at": bson.M{"$add": bson.A{"$$NOW", BuildPublicationLeaseMilliseconds}}}}}}}
	result, err := r.collection.UpdateOne(ctx, filter, pipeline)
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return ErrBuildPublicationConflict
	}
	return nil
}

func (r *WorkspaceRepository) ReleaseBuildPublicationPolicy(ctx context.Context, workspace, claim primitive.ObjectID) error {
	_, err := r.collection.UpdateOne(ctx, bson.M{"_id": workspace, "build_publication.claim_id": claim}, bson.M{"$unset": bson.M{"build_publication": ""}})
	return err
}

type BuildPublicationRepository struct {
	receipts, revisions, artifacts, releases, plans, applications, environments *mongo.Collection
	workspaces                                                                  *WorkspaceRepository
}

func NewBuildPublicationRepository() *BuildPublicationRepository {
	return &BuildPublicationRepository{receipts: database.Database.Collection("build_publications"), revisions: database.Database.Collection("build_desired_revisions"), artifacts: database.ArtifactColl, releases: database.ReleaseColl, plans: database.PlanColl, applications: database.ApplicationColl, environments: database.EnvironmentColl, workspaces: NewWorkspaceRepository()}
}

func (r *BuildPublicationRepository) AcquireFence(ctx context.Context, p models.BuildPublication, claim primitive.ObjectID) (*models.Application, error) {
	if err := r.workspaces.AcquireBuildPublicationPolicy(ctx, p.WorkspaceID, p.InitiatedByUserID, claim); err != nil {
		return nil, err
	}
	filter := applicationAuthorizationFilter(models.WithApplicationAuthorization(ctx, models.Application{ID: p.ApplicationID, WorkspaceID: p.WorkspaceID, EnvironmentID: p.EnvironmentID, AuthorizationRevision: p.ApplicationRevision}), p.WorkspaceID, p.ApplicationID)
	filter["environment_id"] = p.EnvironmentID
	filter["archived_at"] = bson.M{"$exists": false}
	requireNoBuildPublication(filter)
	pipeline := mongo.Pipeline{{{Key: "$set", Value: bson.M{"build_publication": bson.M{"claim_id": claim, "expires_at": bson.M{"$add": bson.A{"$$NOW", BuildPublicationLeaseMilliseconds}}}}}}}
	var application models.Application
	err := r.applications.FindOneAndUpdate(ctx, filter, pipeline, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&application)
	if err != nil {
		// A timed-out write has an uncertain outcome. Cleanup both owned claims
		// with its own bounded context; never detach an unbounded Mongo call.
		_ = r.ReleaseFence(context.WithoutCancel(ctx), p, claim)
		if errors.Is(err, mongo.ErrNoDocuments) {
			err = ErrBuildPublicationConflict
		}
		return nil, err
	}
	count, err := r.environments.CountDocuments(ctx, bson.M{"_id": p.EnvironmentID, "workspace_id": p.WorkspaceID}, options.Count().SetLimit(1))
	if err != nil || count != 1 {
		_ = r.ReleaseFence(context.WithoutCancel(ctx), p, claim)
		if err == nil {
			err = ErrBuildPublicationConflict
		}
		return nil, err
	}
	return &application, nil
}

func (r *BuildPublicationRepository) CheckFence(ctx context.Context, p models.BuildPublication, claim primitive.ObjectID) error {
	for _, item := range []struct {
		coll   *mongo.Collection
		filter bson.M
	}{
		{r.workspaces.collection, bson.M{"_id": p.WorkspaceID, "build_publication.claim_id": claim, "build_publication.actor_id": p.InitiatedByUserID, "$expr": bson.M{"$gt": bson.A{"$build_publication.expires_at", "$$NOW"}}}},
		{r.applications, bson.M{"_id": p.ApplicationID, "workspace_id": p.WorkspaceID, "environment_id": p.EnvironmentID, "build_publication.claim_id": claim, "$expr": bson.M{"$gt": bson.A{"$build_publication.expires_at", "$$NOW"}}}},
	} {
		count, err := item.coll.CountDocuments(ctx, item.filter, options.Count().SetLimit(1))
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrBuildPublicationConflict
		}
	}
	return ctx.Err()
}

func (r *BuildPublicationRepository) ReleaseFence(ctx context.Context, p models.BuildPublication, claim primitive.ObjectID) error {
	cleanup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := r.applications.UpdateOne(cleanup, bson.M{"_id": p.ApplicationID, "workspace_id": p.WorkspaceID, "build_publication.claim_id": claim}, bson.M{"$unset": bson.M{"build_publication": ""}})
	policyErr := r.workspaces.ReleaseBuildPublicationPolicy(cleanup, p.WorkspaceID, claim)
	return errors.Join(err, policyErr)
}

func (r *BuildPublicationRepository) GetOrCreateReceipt(ctx context.Context, receipt *models.BuildPublicationReceipt) (*models.BuildPublicationReceipt, error) {
	quotaFinish, quotaErr := AdmitMetadata(ctx, r.receipts, receipt.Publication.WorkspaceID, "build_publications", receipt, bson.M{"_id": receipt.ID})
	if quotaErr != nil {
		return nil, quotaErr
	}
	_, err := r.receipts.UpdateOne(ctx, bson.M{"_id": receipt.ID}, bson.M{"$setOnInsert": receipt}, options.Update().SetUpsert(true))
	quotaFinish(err)
	err = AdmissionWriteError(err)
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return nil, err
	}
	var existing models.BuildPublicationReceipt
	if err := r.receipts.FindOne(ctx, bson.M{"_id": receipt.ID}).Decode(&existing); err != nil {
		return nil, err
	}
	if existing.InputHash != receipt.InputHash {
		return nil, ErrBuildPublicationConflict
	}
	return &existing, nil
}

func (r *BuildPublicationRepository) SaveReceipt(ctx context.Context, receipt *models.BuildPublicationReceipt, previous string) error {
	result, err := r.receipts.UpdateOne(ctx, bson.M{"_id": receipt.ID, "input_hash": receipt.InputHash, "stage": previous}, bson.M{"$set": bson.M{"stage": receipt.Stage, "artifact_id": receipt.ArtifactID, "updated_at": receipt.UpdatedAt}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return ErrBuildPublicationConflict
	}
	return nil
}

func (r *BuildPublicationRepository) PutArtifact(ctx context.Context, artifact *models.Artifact) (primitive.ObjectID, error) {
	quotaFinish, quotaErr := AdmitMetadata(ctx, r.artifacts, artifact.WorkspaceID, "artifacts", artifact, bson.M{"workspace_id": artifact.WorkspaceID, "identity_hash": artifact.IdentityHash})
	if quotaErr != nil {
		return primitive.NilObjectID, quotaErr
	}
	_, err := r.artifacts.InsertOne(ctx, artifact)
	quotaFinish(err)
	err = AdmissionWriteError(err)
	if err == nil {
		return artifact.ID, nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return primitive.NilObjectID, err
	}
	var existing models.Artifact
	err = r.artifacts.FindOne(ctx, bson.M{"workspace_id": artifact.WorkspaceID, "identity_hash": artifact.IdentityHash}).Decode(&existing)
	if err != nil {
		return primitive.NilObjectID, err
	}
	if existing.Image != artifact.Image || existing.Digest != artifact.Digest || existing.CreationHash != artifact.CreationHash {
		return primitive.NilObjectID, ErrBuildPublicationConflict
	}
	return existing.ID, nil
}

func putBuildImmutable(ctx context.Context, coll *mongo.Collection, id primitive.ObjectID, document any) error {
	family := "releases"
	if coll.Name() == "build_desired_revisions" {
		family = "desired_revisions"
	}
	var admissionScope struct {
		WorkspaceID primitive.ObjectID `bson:"workspace_id"`
	}
	admissionRaw, _ := bson.Marshal(document)
	if bson.Unmarshal(admissionRaw, &admissionScope) != nil {
		return models.ErrWorkspaceQuotaUnavailable
	}
	quotaFinish, quotaErr := AdmitMetadata(ctx, coll, admissionScope.WorkspaceID, family, document, nil)
	if quotaErr != nil {
		return quotaErr
	}
	encoded, err := bson.Marshal(document)
	if err != nil {
		return err
	}
	// A retained pending admission can supply the original immutable identity.
	// Use that identity for both the document and upsert selector.
	var canonical struct {
		ID primitive.ObjectID `bson:"_id"`
	}
	if bson.Unmarshal(encoded, &canonical) != nil || canonical.ID.IsZero() {
		return models.ErrWorkspaceQuotaUnavailable
	}
	id = canonical.ID
	_, err = coll.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$setOnInsert": document}, options.Update().SetUpsert(true))
	quotaFinish(err)
	err = AdmissionWriteError(err)
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return err
	}
	var existing bson.Raw
	if err := coll.FindOne(ctx, bson.M{"_id": id}).Decode(&existing); err != nil {
		return err
	}
	// Compare normalized BSON maps; field ordering is not part of immutable identity.
	var wanted, actual bson.M
	if bson.Unmarshal(encoded, &wanted) != nil || bson.Unmarshal(existing, &actual) != nil {
		return ErrBuildPublicationConflict
	}
	if !buildImmutableEqual(wanted, actual) {
		return ErrBuildPublicationConflict
	}
	return nil
}

func (r *BuildPublicationRepository) PutDesiredRevision(ctx context.Context, revision *models.BuildDesiredRevision) error {
	return putBuildImmutable(ctx, r.revisions, revision.ID, revision)
}
func (r *BuildPublicationRepository) PutRelease(ctx context.Context, release *models.Release) error {
	return putBuildImmutable(ctx, r.releases, release.ID, release)
}
func (r *BuildPublicationRepository) PutPlan(ctx context.Context, plan *models.Plan) error {
	quotaFinish, quotaErr := AdmitMetadata(ctx, r.plans, plan.WorkspaceID, "plans", plan, nil)
	if quotaErr != nil {
		return quotaErr
	}
	// Approval mutates an already published Plan. A creation replay checks the
	// original immutable hash, never overwrites a later decision.
	_, err := r.plans.InsertOne(ctx, plan)
	quotaFinish(err)
	err = AdmissionWriteError(err)
	if err == nil {
		return nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return err
	}
	var existing models.Plan
	if err := r.plans.FindOne(ctx, bson.M{"_id": plan.ID, "workspace_id": plan.WorkspaceID}).Decode(&existing); err != nil {
		return err
	}
	if existing.CreationHash != plan.CreationHash || existing.CreatedBy != plan.CreatedBy || existing.DesiredRevision != plan.DesiredRevision {
		return ErrBuildPublicationConflict
	}
	return nil
}
