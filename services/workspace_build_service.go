package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/utils/config"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

var ErrBuildUnavailable = errors.New("confined builds unavailable")
var ErrInvalidBuildRequest = errors.New("invalid confined build request")
var ErrBuildStateChanged = errors.New("build authority revision changed")
var ErrBuildAuthorization = errors.New("build authorization changed")

type BuildPublisher interface {
	PublishBuild(context.Context, models.BuildPublication) (models.BuildPublicationResult, error)
}
type BuildAccess interface {
	WorkspaceID() primitive.ObjectID
	UserID() primitive.ObjectID
	Role() models.MembershipRole
	Restricted() bool
	AccessScopeRevision() int64
	AllowsApplicationState(primitive.ObjectID, primitive.ObjectID, map[string]any) bool
}
type BuildMembershipStore interface {
	FindMembership(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error)
}
type WorkspaceBuildExecutor interface {
	Execute(context.Context, *models.WorkspaceBuildJob, RegistryBuildCredential, func(string) error) (string, string, error)
}
type WorkspaceBuildService struct {
	Jobs         *repositories.WorkspaceBuildRepository
	Applications ApplicationDeliveryStore
	Memberships  BuildMembershipStore
	Registry     BuildRegistryCredentialResolver
	Executor     WorkspaceBuildExecutor
	Publisher    BuildPublisher
	Enabled      bool
	once         sync.Once
}

var buildSafeKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{7,127}$`)
var buildCommit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
var buildRepository = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)

func buildToken() string {
	var raw [24]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}
func (s *WorkspaceBuildService) available() error {
	if config.RequireCommunityExecution() != nil || !s.Enabled || s.Registry == nil || s.Executor == nil {
		return ErrBuildUnavailable
	}
	return nil
}
func (s *WorkspaceBuildService) membership(ctx context.Context, w, u primitive.ObjectID) (models.Membership, error) {
	m, found, err := s.Memberships.FindMembership(ctx, w, u)
	if err != nil || !found || m.WorkspaceID != w || m.UserID != u || m.Status != models.MembershipStatusActive || !m.Role.IsValid() {
		return m, ErrBuildAuthorization
	}
	return m, nil
}
func (s *WorkspaceBuildService) writeActor(ctx context.Context, w, u primitive.ObjectID) (models.Membership, error) {
	m, err := s.membership(ctx, w, u)
	if err != nil || !m.Role.CanManageMembers() || m.AccessScope != nil {
		return m, ErrBuildAuthorization
	}
	return m, nil
}
func (s *WorkspaceBuildService) authorizedApplication(ctx context.Context, a BuildAccess, id primitive.ObjectID) (*models.Application, error) {
	if a == nil {
		return nil, ErrBuildAuthorization
	}
	m, err := s.membership(ctx, a.WorkspaceID(), a.UserID())
	if err != nil || m.AccessScopeRevision != a.AccessScopeRevision() || m.Role != a.Role() {
		return nil, ErrBuildAuthorization
	}
	app, err := s.Applications.GetApplication(ctx, a.WorkspaceID(), id)
	if err != nil || app == nil || app.ID != id || app.WorkspaceID != a.WorkspaceID() || app.EnvironmentID.IsZero() || app.ArchivedAt != nil || !a.AllowsApplicationState(app.EnvironmentID, app.ID, app.DesiredState) {
		return nil, ErrBuildAuthorization
	}
	env, err := s.Applications.GetEnvironment(ctx, app.WorkspaceID, app.EnvironmentID)
	if err != nil || env == nil || env.ID != app.EnvironmentID || env.WorkspaceID != app.WorkspaceID {
		return nil, ErrBuildAuthorization
	}
	for key, expected := range map[string]string{"workspaceId": app.WorkspaceID.Hex(), "applicationId": app.ID.Hex(), "environmentId": app.EnvironmentID.Hex()} {
		if value, present := app.DesiredState[key]; present && value != expected {
			return nil, ErrBuildAuthorization
		}
	}
	return app, nil
}
func (s *WorkspaceBuildService) Start(ctx context.Context, a BuildAccess, id primitive.ObjectID, req models.StartWorkspaceBuildRequest, key string) (*models.WorkspaceBuildJob, bool, error) {
	if err := s.available(); err != nil {
		return nil, false, err
	}
	if a == nil || a.Restricted() {
		return nil, false, ErrBuildAuthorization
	}
	m, err := s.writeActor(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return nil, false, err
	}
	app, err := s.authorizedApplication(ctx, a, id)
	if err != nil {
		return nil, false, err
	}
	if !buildSafeKey.MatchString(key) || req.ComponentID == "" || len(req.ComponentID) > 1024 || !buildCommit.MatchString(req.SourceCommit) || req.ExpectedApplicationRevision < 0 || !buildRepository.MatchString(req.ImageRepository) || len(req.ImageRepository) > 200 {
		return nil, false, ErrInvalidBuildRequest
	}
	if req.ExpectedApplicationRevision != app.AuthorizationRevision {
		return nil, false, ErrBuildStateChanged
	}
	registryID, valid := req.RegistryCredential.RegistryID()
	if !valid {
		return nil, false, ErrInvalidBuildRequest
	}
	if req.ContextPath == "" {
		req.ContextPath = "."
	}
	if req.DockerfilePath == "" {
		req.DockerfilePath = "Dockerfile"
	}
	if !safeBuildPath(req.ContextPath, true) || !safeBuildPath(req.DockerfilePath, false) || validateBuildSource(req.SourceURL) != nil {
		return nil, false, ErrInvalidBuildRequest
	}
	nodes, _, err := applicationNodes(app)
	if err != nil {
		return nil, false, ErrInvalidBuildRequest
	}
	found := false
	for _, n := range nodes {
		if n.ID == req.ComponentID && (n.Type == "deployment" || n.Type == "statefulset" || n.Type == "daemonset" || n.Type == "job" || n.Type == "cronjob") {
			found = true
		}
	}
	if !found {
		return nil, false, ErrInvalidBuildRequest
	}
	if _, _, err = buildDesiredSnapshot(app, req.ComponentID, "registry.example/kubeorch/placeholder@sha256:"+strings.Repeat("0", 64)); err != nil {
		return nil, false, ErrInvalidBuildRequest
	}
	encoded, _ := json.Marshal(struct {
		Application string
		Request     models.StartWorkspaceBuildRequest
	}{id.Hex(), req})
	hash := sha256.Sum256(encoded)
	requestHash := hex.EncodeToString(hash[:])
	if old, e := s.Jobs.Existing(ctx, a.WorkspaceID(), a.UserID(), key); e == nil {
		if old.CreationHash != requestHash {
			return nil, false, repositories.ErrBuildConflict
		}
		return old, true, nil
	} else if !errors.Is(e, mongo.ErrNoDocuments) {
		return nil, false, e
	}
	// Validate current registry authority without returning or retaining secrets.
	err = s.Registry.WithBuildRegistry(ctx, a.WorkspaceID(), a.UserID(), req.RegistryCredential, func(context.Context, RegistryBuildCredential) error { return nil })
	if err != nil {
		return nil, false, ErrBuildAuthorization
	}
	latest, err := s.Applications.GetApplication(models.WithApplicationAuthorization(ctx, *app), app.WorkspaceID, app.ID)
	if err != nil || latest == nil || latest.AuthorizationRevision != app.AuthorizationRevision {
		return nil, false, ErrBuildAuthorization
	}
	m2, err := s.writeActor(ctx, a.WorkspaceID(), a.UserID())
	if err != nil || m2.AccessScopeRevision != m.AccessScopeRevision {
		return nil, false, ErrBuildAuthorization
	}
	now := time.Now().UTC()
	job := &models.WorkspaceBuildJob{ID: primitive.NewObjectID(), WorkspaceID: app.WorkspaceID, ApplicationID: app.ID, EnvironmentID: app.EnvironmentID, ActorID: a.UserID(), ComponentID: req.ComponentID, ApplicationRevision: app.AuthorizationRevision, MembershipRevision: m.AccessScopeRevision, SourceURL: req.SourceURL, SourceCommit: req.SourceCommit, ContextPath: req.ContextPath, DockerfilePath: req.DockerfilePath, RegistryCredential: req.RegistryCredential, RegistryID: registryID, RegistryRevision: req.RegistryCredential.Revision, ImageRepository: req.ImageRepository, Status: "queued", Stage: "queued", Revision: 1, Events: []models.WorkspaceBuildEvent{{Stage: "queued", Code: "accepted", At: now}}, CreationKey: key, CreationHash: requestHash, Active: true, CreatedAt: now, UpdatedAt: now}
	if err = s.Jobs.Create(ctx, job); err != nil {
		if old, e := s.Jobs.Existing(ctx, a.WorkspaceID(), a.UserID(), key); e == nil && old.CreationHash == requestHash {
			return old, true, nil
		}
		return nil, false, err
	}
	s.StartWorker()
	return job, false, nil
}
func (s *WorkspaceBuildService) Get(ctx context.Context, a BuildAccess, app, id primitive.ObjectID) (*models.WorkspaceBuildJob, error) {
	snapshot, err := s.authorizedApplication(ctx, a, app)
	if err != nil {
		return nil, err
	}
	job, err := s.Jobs.Get(ctx, a.WorkspaceID(), app, id)
	if err != nil {
		return nil, err
	}
	if _, err = s.authorizedApplication(models.WithApplicationAuthorization(ctx, *snapshot), a, app); err != nil {
		return nil, err
	}
	return job, nil
}
func (s *WorkspaceBuildService) List(ctx context.Context, a BuildAccess, app primitive.ObjectID, limit int, before primitive.ObjectID) ([]models.WorkspaceBuildJob, error) {
	snapshot, err := s.authorizedApplication(ctx, a, app)
	if err != nil {
		return nil, err
	}
	jobs, err := s.Jobs.List(ctx, a.WorkspaceID(), app, limit, before)
	if err != nil {
		return nil, err
	}
	if _, err = s.authorizedApplication(models.WithApplicationAuthorization(ctx, *snapshot), a, app); err != nil {
		return nil, err
	}
	return jobs, nil
}
func (s *WorkspaceBuildService) Cancel(ctx context.Context, a BuildAccess, app, id primitive.ObjectID, expectedRevision int64) error {
	if err := s.available(); err != nil {
		return err
	}
	if _, err := s.writeActor(ctx, a.WorkspaceID(), a.UserID()); err != nil {
		return err
	}
	if _, err := s.authorizedApplication(ctx, a, app); err != nil {
		return err
	}
	return s.Jobs.Cancel(ctx, a.WorkspaceID(), app, id, expectedRevision)
}
func (s *WorkspaceBuildService) check(ctx context.Context, j *models.WorkspaceBuildJob) error {
	if err := s.available(); err != nil {
		return err
	}
	m, err := s.writeActor(ctx, j.WorkspaceID, j.ActorID)
	if err != nil || m.AccessScopeRevision != j.MembershipRevision {
		return ErrBuildAuthorization
	}
	app, err := s.Applications.GetApplication(ctx, j.WorkspaceID, j.ApplicationID)
	if err != nil || app == nil || app.ID != j.ApplicationID || app.WorkspaceID != j.WorkspaceID || app.EnvironmentID != j.EnvironmentID || app.AuthorizationRevision != j.ApplicationRevision || app.ArchivedAt != nil {
		return ErrBuildAuthorization
	}
	env, err := s.Applications.GetEnvironment(ctx, j.WorkspaceID, j.EnvironmentID)
	if err != nil || env == nil || env.ID != j.EnvironmentID || env.WorkspaceID != j.WorkspaceID {
		return ErrBuildAuthorization
	}
	return nil
}

// Every instance may poll: Mongo claim and the workspace active index serialize
// execution. Expired executing jobs are failed, never automatically rebuilt.
func (s *WorkspaceBuildService) StartWorker() {
	if s.available() != nil {
		return
	}
	s.once.Do(func() {
		capacity := make(chan struct{}, 4)
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for range ticker.C {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = s.Jobs.RecoverExpired(ctx)
				select {
				case capacity <- struct{}{}:
				default:
					cancel()
					continue
				}
				j, err := s.Jobs.Claim(ctx, buildToken())
				cancel()
				if err == nil {
					go func() { defer func() { <-capacity }(); s.run(j) }()
				} else {
					<-capacity
				}
			}
		}()
	})
}
func (s *WorkspaceBuildService) run(j *models.WorkspaceBuildJob) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if s.check(ctx, j) != nil || s.Jobs.Heartbeat(ctx, j.ID, j.LeaseToken, "running") != nil {
					cancel()
					return
				}
			}
		}
	}()
	err := s.check(ctx, j)
	if err == nil {
		err = s.Registry.WithBuildRegistry(ctx, j.WorkspaceID, j.ActorID, j.RegistryCredential, func(work context.Context, cred RegistryBuildCredential) error {
			stage := func(name string) error {
				if err := s.check(work, j); err != nil {
					return err
				}
				return s.Jobs.Stage(work, j.ID, j.LeaseToken, name)
			}
			image, digest, e := s.Executor.Execute(work, j, cred, stage)
			if e != nil {
				return e
			}
			if e = s.check(work, j); e != nil {
				return e
			}
			if e = s.Jobs.ImageReady(work, j.ID, j.LeaseToken, image, digest); e != nil {
				return e
			}
			j.Image = image
			j.ImageDigest = digest
			return nil
		})
	}
	if err == nil {
		cancel()
		_ = s.publish(j, false, 0)
		return
	}
	finish, c := context.WithTimeout(context.Background(), 5*time.Second)
	defer c()
	status, code := "failed", "execution_failed"
	if current, e := s.Jobs.Get(finish, j.WorkspaceID, j.ApplicationID, j.ID); e == nil && current.CancelRequested {
		status, code = "cancelled", "cancelled"
	}
	_ = s.Jobs.Finish(finish, j.ID, j.LeaseToken, status, nil, code)
}
func (s *WorkspaceBuildService) publish(j *models.WorkspaceBuildJob, retry bool, expectedRevision int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if s.check(ctx, j) != nil {
		return ErrBuildAuthorization
	}
	if !buildDigest.MatchString(j.ImageDigest) || !strings.HasSuffix(j.Image, "@"+j.ImageDigest) {
		return ErrInvalidBuildRequest
	}
	if retry {
		j.LeaseToken = buildToken()
	}
	claimed, err := s.Jobs.ClaimPublication(ctx, j.WorkspaceID, j.ApplicationID, j.ID, j.LeaseToken, retry, expectedRevision)
	if err != nil {
		return err
	}
	j = claimed
	code := "publication_unavailable"
	var result models.BuildPublicationResult
	result.Status = "unavailable"
	if s.Publisher != nil {
		result, err = s.Publisher.PublishBuild(ctx, models.BuildPublication{BuildID: j.ID, WorkspaceID: j.WorkspaceID, ApplicationID: j.ApplicationID, EnvironmentID: j.EnvironmentID, ComponentID: j.ComponentID, ApplicationRevision: j.ApplicationRevision, RegistryID: j.RegistryID, RegistryRevision: j.RegistryRevision, SourceURL: j.SourceURL, SourceRef: j.SourceCommit, SourceCommit: j.SourceCommit, ContextPath: j.ContextPath, DockerfilePath: j.DockerfilePath, ImageRepository: j.Image[:len(j.Image)-len(j.ImageDigest)-1], ImageDigest: j.ImageDigest, InitiatedByUserID: j.ActorID})
		if err == nil && result.Status == "ready-for-review" {
			code = "ready_for_review"
		}
	}
	status := "failed"
	if code == "ready_for_review" {
		status = "completed"
	}
	finish, c := context.WithTimeout(context.Background(), 5*time.Second)
	defer c()
	return s.Jobs.Finish(finish, j.ID, j.LeaseToken, status, &result, code)
}
func (s *WorkspaceBuildService) RetryPublication(ctx context.Context, a BuildAccess, app, id primitive.ObjectID, expectedRevision int64) (*models.WorkspaceBuildJob, error) {
	if s.available() != nil {
		return nil, ErrBuildUnavailable
	}
	if _, err := s.writeActor(ctx, a.WorkspaceID(), a.UserID()); err != nil {
		return nil, err
	}
	j, err := s.Get(ctx, a, app, id)
	if err != nil {
		return nil, err
	}
	if j.Revision != expectedRevision {
		return nil, repositories.ErrBuildConflict
	}
	if j.Status == "completed" {
		return j, nil
	}
	if j.Status != "failed" || j.ImageDigest == "" || j.CancelRequested || s.check(ctx, j) != nil {
		return nil, repositories.ErrBuildConflict
	}
	if err = s.publish(j, true, expectedRevision); err != nil {
		return nil, err
	}
	return s.Get(ctx, a, app, id)
}
