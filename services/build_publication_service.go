package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var (
	ErrBuildPublicationUnavailable = errors.New("build handoff unavailable: verified evidence and a supported canonical component are required")
	ErrBuildPublicationStale       = errors.New("build handoff conflict: current application or membership changed")
)

type BuildPublicationStore interface {
	AcquireFence(context.Context, models.BuildPublication, primitive.ObjectID) (*models.Application, error)
	CheckFence(context.Context, models.BuildPublication, primitive.ObjectID) error
	ReleaseFence(context.Context, models.BuildPublication, primitive.ObjectID) error
	GetOrCreateReceipt(context.Context, *models.BuildPublicationReceipt) (*models.BuildPublicationReceipt, error)
	SaveReceipt(context.Context, *models.BuildPublicationReceipt, string) error
	PutArtifact(context.Context, *models.Artifact) (primitive.ObjectID, error)
	PutDesiredRevision(context.Context, *models.BuildDesiredRevision) error
	PutRelease(context.Context, *models.Release) error
	PutPlan(context.Context, *models.Plan) error
}

type BuildPublicationService struct {
	store BuildPublicationStore
	audit AuditRecorder
	now   func() time.Time
}

func NewBuildPublicationService(store BuildPublicationStore, audit AuditRecorder) *BuildPublicationService {
	return &BuildPublicationService{store: store, audit: audit, now: func() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }}
}

func stableBuildPublicationID(build primitive.ObjectID, kind string) primitive.ObjectID {
	sum := sha256.Sum256([]byte("kubeorch.build.publication.v1/" + build.Hex() + "/" + kind))
	var id primitive.ObjectID
	copy(id[:], sum[:12])
	return id
}

func publicationHash(p models.BuildPublication) (string, error) {
	// These fields have json:"-" because they must never be public. Explicitly
	// hash a positional tuple to keep compatibility independent of those tags.
	encoded, err := json.Marshal([]any{p.BuildID.Hex(), p.WorkspaceID.Hex(), p.ApplicationID.Hex(), p.EnvironmentID.Hex(), p.ComponentID, p.ApplicationRevision, p.RegistryID.Hex(), p.RegistryRevision, p.SourceURL, p.SourceRef, p.SourceCommit, p.ContextPath, p.DockerfilePath, p.ImageRepository, p.ImageDigest, p.InitiatedByUserID.Hex()})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func (s *BuildPublicationService) PublishBuild(parent context.Context, p models.BuildPublication) (models.BuildPublicationResult, error) {
	fail := func(err error) (models.BuildPublicationResult, error) {
		if errors.Is(err, repositories.ErrBuildPublicationConflict) {
			err = ErrBuildPublicationStale
		}
		return models.BuildPublicationResult{Status: "unavailable", Reason: publicationSafeReason(err)}, err
	}
	if p.BuildID.IsZero() || p.WorkspaceID.IsZero() || p.ApplicationID.IsZero() || p.EnvironmentID.IsZero() || p.RegistryID.IsZero() || p.InitiatedByUserID.IsZero() || p.ApplicationRevision < 0 || p.RegistryRevision < 1 || p.ComponentID == "" || len(p.ComponentID) > 1024 || s.store == nil || s.audit == nil {
		return fail(ErrBuildPublicationUnavailable)
	}
	if p.SourceRef == "" {
		p.SourceRef = p.SourceCommit
	}
	image, digest, source, evidence, err := validateArtifactRequest(models.CreateArtifactRequest{Image: p.ImageRepository + "@" + p.ImageDigest, Source: models.ArtifactSource{Repository: p.SourceURL, Ref: p.SourceRef, SHA: p.SourceCommit}})
	if err != nil || digest != p.ImageDigest || !strings.HasPrefix(digest, "sha256:") {
		return fail(ErrBuildPublicationUnavailable)
	}
	p.ImageRepository = strings.TrimSuffix(image, "@"+digest)
	p.SourceURL = source.Repository
	p.SourceRef = source.Ref
	p.SourceCommit = source.SHA
	inputHash, err := publicationHash(p)
	if err != nil {
		return fail(ErrBuildPublicationUnavailable)
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	claim := primitive.NewObjectID()
	application, err := s.store.AcquireFence(ctx, p, claim)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = s.store.ReleaseFence(context.WithoutCancel(ctx), p, claim) }()
	if application == nil || application.ID != p.ApplicationID || application.WorkspaceID != p.WorkspaceID || application.EnvironmentID != p.EnvironmentID || application.AuthorizationRevision != p.ApplicationRevision || application.ArchivedAt != nil {
		return fail(ErrBuildPublicationStale)
	}
	desired, revision, err := buildDesiredSnapshot(application, p.ComponentID, image)
	if err != nil {
		return fail(err)
	}
	now := s.now()
	receipt, err := s.store.GetOrCreateReceipt(ctx, &models.BuildPublicationReceipt{ID: p.BuildID, Publication: p, InputHash: inputHash, DesiredState: desired, DesiredRevision: revision, ArtifactID: stableBuildPublicationID(p.BuildID, "artifact"), ReleaseID: stableBuildPublicationID(p.BuildID, "release"), PlanID: stableBuildPublicationID(p.BuildID, "plan"), Stage: "prepared", CreatedAt: now, UpdatedAt: now})
	if err != nil {
		return fail(err)
	}
	// Current canonical state is checked even for a fully completed receipt.
	if receipt.DesiredRevision != revision || receipt.Publication.ApplicationRevision != p.ApplicationRevision {
		return fail(ErrBuildPublicationStale)
	}
	correlation := uuid.NewSHA1(uuid.NameSpaceOID, []byte("kubeorch-build/"+p.BuildID.Hex())).String()
	check := func() error { return s.store.CheckFence(ctx, p, claim) }
	audit := func(action, outcome string, id primitive.ObjectID) error {
		return s.audit.Record(ctx, models.AuditEvent{WorkspaceID: p.WorkspaceID, ActorID: p.InitiatedByUserID, OperationID: p.BuildID, ResourceID: id, RequestID: correlation, Action: action, Outcome: outcome})
	}
	advance := func(stage string) error {
		previous := receipt.Stage
		receipt.Stage = stage
		receipt.UpdatedAt = s.now()
		return s.store.SaveReceipt(ctx, receipt, previous)
	}
	if receipt.Stage == "prepared" {
		if err := check(); err != nil {
			return fail(err)
		}
		hash, err := hashJSON(struct {
			Image    string                  `json:"image"`
			Source   models.ArtifactSource   `json:"source"`
			Evidence models.ArtifactEvidence `json:"evidence"`
		}{image, source, evidence})
		if err != nil {
			return fail(err)
		}
		artifact := &models.Artifact{ID: receipt.ArtifactID, WorkspaceID: p.WorkspaceID, Image: image, Digest: digest, Source: source, Evidence: evidence, IdentityHash: hash, CreatedBy: p.InitiatedByUserID, CreationKey: "build-" + p.BuildID.Hex(), CreationHash: hash, CreatedAt: receipt.CreatedAt}
		if err := audit("artifact.created", "attempted", artifact.ID); err != nil {
			return fail(err)
		}
		id, err := s.store.PutArtifact(ctx, artifact)
		if err != nil {
			return fail(err)
		}
		receipt.ArtifactID = id
		if err := audit("artifact.created", "succeeded", id); err != nil {
			return fail(err)
		}
		if err := advance("artifact"); err != nil {
			return fail(err)
		}
	}
	if receipt.Stage == "artifact" {
		if err := check(); err != nil {
			return fail(err)
		}
		desiredRevision := &models.BuildDesiredRevision{ID: stableBuildPublicationID(p.BuildID, "revision"), BuildID: p.BuildID, WorkspaceID: p.WorkspaceID, ApplicationID: p.ApplicationID, EnvironmentID: p.EnvironmentID, ApplicationRevision: p.ApplicationRevision, Revision: receipt.DesiredRevision, DesiredState: receipt.DesiredState, CreatedAt: receipt.CreatedAt}
		if err := s.store.PutDesiredRevision(ctx, desiredRevision); err != nil {
			return fail(err)
		}
		hash, err := releaseRequestHash(p.ApplicationID, receipt.DesiredRevision, []primitive.ObjectID{receipt.ArtifactID}, models.ReleaseSourceManual, "")
		if err != nil {
			return fail(err)
		}
		// The human initiated this registration; the existing Beta Release source
		// remains manual. The Plan's existing managed-build source identifies the
		// automated handoff without expanding the Beta Release enum.
		release := &models.Release{ID: receipt.ReleaseID, WorkspaceID: p.WorkspaceID, ApplicationID: p.ApplicationID, ApplicationRevision: receipt.DesiredRevision, ArtifactIDs: []primitive.ObjectID{receipt.ArtifactID}, Source: models.ReleaseSourceManual, CreatedBy: p.InitiatedByUserID, CreationKey: "build-" + p.BuildID.Hex(), CreationHash: hash, CreatedAt: receipt.CreatedAt}
		if err := audit("release.created", "attempted", release.ID); err != nil {
			return fail(err)
		}
		if err := s.store.PutRelease(ctx, release); err != nil {
			return fail(err)
		}
		if err := audit("release.created", "succeeded", release.ID); err != nil {
			return fail(err)
		}
		if err := advance("release"); err != nil {
			return fail(err)
		}
	}
	if receipt.Stage == "release" {
		if err := check(); err != nil {
			return fail(err)
		}
		request := models.CreatePlanRequest{ApplicationID: p.ApplicationID.Hex(), EnvironmentID: p.EnvironmentID.Hex(), DesiredRevision: receipt.DesiredRevision, Source: models.PlanSourceManagedBuild, DiffSummary: "Pin the selected component image to the verified registry digest.", EvidenceSummary: "Registry manifest digest and pinned source commit verified. SBOM, provenance and scan evidence are unavailable.", Validation: models.PlanResultReference{Status: models.PlanCheckStatusUnknown, Summary: "Deployment validation has not run."}, Cost: models.PlanCostReference{Status: models.PlanCostStatusUnavailable, Summary: "Cost estimates are unavailable for this revision."}, Policy: models.PlanPolicyResult{Status: models.PlanCheckStatusUnknown, Summary: "Review and approval are required; execution has not run.", SelfApprovalForbidden: true}}
		hash, err := hashPlanPayload(request)
		if err != nil {
			return fail(err)
		}
		plan := &models.Plan{ID: receipt.PlanID, WorkspaceID: p.WorkspaceID, ApplicationID: p.ApplicationID, EnvironmentID: p.EnvironmentID, DesiredRevision: receipt.DesiredRevision, Source: request.Source, DiffSummary: request.DiffSummary, EvidenceSummary: request.EvidenceSummary, Validation: request.Validation, Cost: request.Cost, Policy: request.Policy, Status: models.PlanStatusProposed, CreatedBy: p.InitiatedByUserID, AuditCorrelationID: correlation, CreationKey: "build-" + p.BuildID.Hex(), CreationHash: hash, CreatedAt: receipt.CreatedAt, UpdatedAt: receipt.CreatedAt}
		if err := audit("plan.created", "attempted", plan.ID); err != nil {
			return fail(err)
		}
		if err := s.store.PutPlan(ctx, plan); err != nil {
			return fail(err)
		}
		if err := audit("plan.created", "succeeded", plan.ID); err != nil {
			return fail(err)
		}
		if err := advance("ready-for-review"); err != nil {
			return fail(err)
		}
	}
	if receipt.Stage != "ready-for-review" {
		return fail(ErrBuildPublicationStale)
	}
	if err := check(); err != nil {
		return fail(err)
	}
	return models.BuildPublicationResult{ArtifactID: receipt.ArtifactID.Hex(), ReleaseID: receipt.ReleaseID.Hex(), PlanID: receipt.PlanID.Hex(), DesiredRevision: receipt.DesiredRevision, Status: "ready-for-review"}, nil
}

func publicationSafeReason(err error) string {
	if errors.Is(err, ErrBuildPublicationStale) || errors.Is(err, repositories.ErrBuildPublicationConflict) {
		return "Current application or membership changed. Start a new build from current state."
	}
	if errors.Is(err, ErrBuildPublicationUnavailable) {
		return "Verified build evidence or a supported canonical component is unavailable."
	}
	return "Publication could not finish. Retry the handoff without rebuilding the verified image."
}

func buildDesiredSnapshot(application *models.Application, componentID, image string) (map[string]any, string, error) {
	encoded, err := json.Marshal(application.DesiredState)
	if err != nil || len(encoded) > 2<<20 {
		return nil, "", ErrBuildPublicationUnavailable
	}
	var desired map[string]any
	if json.Unmarshal(encoded, &desired) != nil {
		return nil, "", ErrBuildPublicationUnavailable
	}
	for key, want := range map[string]string{"workspaceId": application.WorkspaceID.Hex(), "applicationId": application.ID.Hex(), "environmentId": application.EnvironmentID.Hex()} {
		if value, ok := desired[key]; ok && value != want {
			return nil, "", ErrBuildPublicationUnavailable
		}
	}
	nodes, ok := desired["nodes"].([]any)
	if !ok || len(nodes) == 0 || len(nodes) > 200 {
		return nil, "", ErrBuildPublicationUnavailable
	}
	seen := map[string]bool{}
	found := false
	for _, value := range nodes {
		node, ok := value.(map[string]any)
		if !ok {
			return nil, "", ErrBuildPublicationUnavailable
		}
		id, ok := node["id"].(string)
		if !ok || id == "" || len(id) > 1024 || seen[id] {
			return nil, "", ErrBuildPublicationUnavailable
		}
		seen[id] = true
		kind, ok := node["type"].(string)
		if !ok || managedKinds[kind] == "" {
			return nil, "", ErrBuildPublicationUnavailable
		}
		if id != componentID {
			continue
		}
		found = true
		if kind != "deployment" && kind != "statefulset" && kind != "daemonset" && kind != "job" && kind != "cronjob" {
			return nil, "", ErrBuildPublicationUnavailable
		}
		data, ok := node["data"].(map[string]any)
		if !ok {
			return nil, "", ErrBuildPublicationUnavailable
		}
		values, templated := data["templateValues"].(map[string]any)
		manifest, raw := data["manifest"].(map[string]any)
		if templated == raw {
			return nil, "", ErrBuildPublicationUnavailable
		}
		if templated {
			if current, ok := values["Image"].(string); !ok || strings.TrimSpace(current) == "" {
				return nil, "", ErrBuildPublicationUnavailable
			}
			values["Image"] = image
			continue
		}
		if manifest["kind"] != managedKinds[kind] {
			return nil, "", ErrBuildPublicationUnavailable
		}
		spec, ok := manifest["spec"].(map[string]any)
		if !ok {
			return nil, "", ErrBuildPublicationUnavailable
		}
		if kind == "cronjob" {
			job, ok := spec["jobTemplate"].(map[string]any)
			if !ok {
				return nil, "", ErrBuildPublicationUnavailable
			}
			spec, ok = job["spec"].(map[string]any)
			if !ok {
				return nil, "", ErrBuildPublicationUnavailable
			}
		}
		template, ok := spec["template"].(map[string]any)
		if !ok {
			return nil, "", ErrBuildPublicationUnavailable
		}
		pod, ok := template["spec"].(map[string]any)
		if !ok {
			return nil, "", ErrBuildPublicationUnavailable
		}
		containers, ok := pod["containers"].([]any)
		if !ok || len(containers) != 1 {
			return nil, "", ErrBuildPublicationUnavailable
		}
		container, ok := containers[0].(map[string]any)
		if !ok {
			return nil, "", ErrBuildPublicationUnavailable
		}
		if current, ok := container["image"].(string); !ok || strings.TrimSpace(current) == "" {
			return nil, "", ErrBuildPublicationUnavailable
		}
		container["image"] = image
	}
	if !found {
		return nil, "", ErrBuildPublicationUnavailable
	}
	encoded, err = json.Marshal(desired)
	if err != nil || len(encoded) > 2<<20 {
		return nil, "", ErrBuildPublicationUnavailable
	}
	sum := sha256.Sum256(encoded)
	return desired, fmt.Sprintf("r-build-%x", sum), nil
}
