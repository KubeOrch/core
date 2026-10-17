package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var ErrImportAuthorization = errors.New("current import membership required")
var ErrInvalidImportRequest = errors.New("invalid import request")

type ImportAccess interface {
	WorkspaceID() primitive.ObjectID
	UserID() primitive.ObjectID
	Role() models.MembershipRole
	AccessScopeRevision() int64
	Restricted() bool
	AllowsNamespace(primitive.ObjectID, string) bool
}
type BoundedImportAnalyzer interface {
	ValidateInput(models.WorkspaceImportInput) error
	Analyze(context.Context, models.WorkspaceImportInput) (*models.WorkspaceImportAnalysis, error)
	ValidateAnalysis(*models.WorkspaceImportAnalysis) error
}
type ImportEnvironmentStore interface {
	GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error)
}
type ImportApplicationService interface {
	CreateApplication(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, models.CreateApplicationRequest, string) (models.ApplicationResponse, bool, error)
	GetApplication(context.Context, primitive.ObjectID, primitive.ObjectID) (models.ApplicationResponse, error)
}

var workspaceImportWorkers sync.Map

func ShutdownWorkspaceImportWorkers(ctx context.Context) error {
	var workers []*WorkspaceImportService
	workspaceImportWorkers.Range(func(key, value any) bool {
		s := key.(*WorkspaceImportService)
		workers = append(workers, s)
		s.StopWorker()
		return true
	})
	done := make(chan struct{})
	go func() {
		for _, s := range workers {
			s.workers.Wait()
		}
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type WorkspaceImportService struct {
	Jobs         *repositories.WorkspaceImportRepository
	Memberships  ExtensionMemberships
	Environments ImportEnvironmentStore
	Applications ImportApplicationService
	Cipher       CredentialCipher
	Decryptor    CredentialDecryptor
	Analyzer     BoundedImportAnalyzer
	once         sync.Once
	stop         chan struct{}
	closeOnce    sync.Once
	workers      sync.WaitGroup
}

func (s *WorkspaceImportService) available() error {
	if s == nil || !s.Jobs.Ready() || s.Memberships == nil || s.Environments == nil || s.Analyzer == nil || s.Cipher == nil || s.Decryptor == nil {
		return repositories.ErrImportUnavailable
	}
	return nil
}
func (s *WorkspaceImportService) membership(ctx context.Context, w, u primitive.ObjectID) (models.Membership, error) {
	if w.IsZero() || u.IsZero() || s.Memberships == nil {
		return models.Membership{}, ErrImportAuthorization
	}
	m, found, err := s.Memberships.FindMembership(ctx, w, u)
	if err != nil {
		return m, err
	}
	if !found || m.ID.IsZero() || m.WorkspaceID != w || m.UserID != u || m.Status != models.MembershipStatusActive || !m.Role.IsValid() || m.AccessScope.Validate() != nil {
		return m, ErrImportAuthorization
	}
	return m, nil
}
func (s *WorkspaceImportService) authorize(ctx context.Context, a ImportAccess, manage bool) (models.Membership, error) {
	if a == nil {
		return models.Membership{}, ErrImportAuthorization
	}
	m, err := s.membership(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return m, err
	}
	if m.Role != a.Role() || m.AccessScopeRevision != a.AccessScopeRevision() || manage && (!m.Role.CanManageMembers() || m.AccessScope != nil || a.Restricted()) {
		return m, ErrImportAuthorization
	}
	return m, nil
}
func (s *WorkspaceImportService) environment(ctx context.Context, w, e primitive.ObjectID) error {
	env, err := s.Environments.GetEnvironment(ctx, w, e)
	if err != nil || env == nil || env.ID != e || env.WorkspaceID != w {
		return ErrImportAuthorization
	}
	return nil
}
func importDefinitive(err error) bool {
	var quota *models.WorkspaceQuotaExceeded
	if errors.As(err, &quota) || errors.Is(err, models.ErrWorkspaceQuotaConflict) {
		return true
	}
	return err == nil || errors.Is(err, repositories.ErrImportConflict) || errors.Is(err, repositories.ErrImportNotFound) || errors.Is(err, repositories.ErrImportUnavailable) || errors.Is(err, ErrInvalidImportRequest) || errors.Is(err, ErrImportAuthorization) || errors.Is(err, ErrInvalidApplicationData) || errors.Is(err, ErrDomainIdempotencyConflict)
}
func (s *WorkspaceImportService) beginActor(ctx context.Context, w, u primitive.ObjectID) (context.Context, func(error), error) {
	ctx, cancel := context.WithTimeout(ctx, repositories.ImportOperationTimeout)
	m, err := s.membership(ctx, w, u)
	if err != nil || !m.Role.CanManageMembers() || m.AccessScope != nil {
		cancel()
		if err == nil {
			err = ErrImportAuthorization
		}
		return ctx, nil, err
	}
	claim := primitive.NewObjectID()
	err = s.Memberships.AcquireBuildPublicationPolicy(ctx, w, u, claim)
	if err != nil {
		cancel()
		if errors.Is(err, repositories.ErrBuildPublicationConflict) {
			err = repositories.ErrImportConflict
		}
		return ctx, nil, err
	}
	return ctx, func(outcome error) {
		defer cancel()
		if ctx.Err() != nil || !importDefinitive(outcome) {
			return
		}
		clean, c := context.WithTimeout(context.Background(), 3*time.Second)
		defer c()
		_ = s.Memberships.ReleaseBuildPublicationPolicy(clean, w, claim)
	}, nil
}
func importKey(key string) (string, error) {
	id, err := uuid.Parse(key)
	if err != nil || id == uuid.Nil || id.String() != key {
		return "", ErrInvalidImportRequest
	}
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:]), nil
}
func importHash(value any) string {
	raw, _ := json.Marshal(value)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}
func (s *WorkspaceImportService) input(req models.StartWorkspaceImportRequest) (primitive.ObjectID, models.WorkspaceImportInput, error) {
	e, err := primitive.ObjectIDFromHex(req.EnvironmentID)
	input := models.WorkspaceImportInput{FileName: req.FileName, FileContent: req.FileContent, Namespace: req.Namespace}
	if err != nil || e.IsZero() || e.Hex() != req.EnvironmentID || s.Analyzer.ValidateInput(input) != nil {
		return e, input, ErrInvalidImportRequest
	}
	return e, input, nil
}
func importBinding(j *models.WorkspaceImportJob, input models.WorkspaceImportInput) map[string]string {
	return map[string]string{"version": "1", "job": j.ID.Hex(), "workspace": j.WorkspaceID.Hex(), "environment": j.EnvironmentID.Hex(), "user": j.UserID.Hex(), "namespace": j.Namespace, "fileName": j.FileName, "sourceSHA256": j.SourceSHA256, "fileContent": input.FileContent}
}
func (s *WorkspaceImportService) Start(ctx context.Context, a ImportAccess, req models.StartWorkspaceImportRequest, key string) (result models.WorkspaceImportResponse, replayed bool, outcome error) {
	return s.start(ctx, a, req, key, primitive.NilObjectID, 0)
}
func (s *WorkspaceImportService) Migrate(ctx context.Context, a ImportAccess, req models.MigrateWorkspaceImportRequest, key string, expected int64) (result models.WorkspaceImportResponse, replayed bool, outcome error) {
	id, err := primitive.ObjectIDFromHex(req.LegacyID)
	if err != nil || id.IsZero() || id.Hex() != req.LegacyID || expected < 0 || expected > 1<<53-2 {
		return result, false, ErrInvalidImportRequest
	}
	return s.start(ctx, a, req.StartWorkspaceImportRequest, key, id, expected)
}
func (s *WorkspaceImportService) start(ctx context.Context, a ImportAccess, req models.StartWorkspaceImportRequest, key string, legacy primitive.ObjectID, expected int64) (result models.WorkspaceImportResponse, replayed bool, outcome error) {
	ctx, bound := context.WithTimeout(ctx, repositories.ImportOperationTimeout)
	defer bound()
	if err := s.available(); err != nil {
		return result, false, err
	}
	m, err := s.authorize(ctx, a, true)
	if err != nil {
		return result, false, err
	}
	e, input, err := s.input(req)
	if err != nil {
		return result, false, err
	}
	kh, err := importKey(key)
	if err != nil {
		return result, false, err
	}
	ctx, release, err := s.beginActor(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return result, false, err
	}
	defer func() { release(outcome) }()
	if _, err = s.authorize(ctx, a, true); err != nil {
		return result, false, err
	}
	if err = s.environment(ctx, a.WorkspaceID(), e); err != nil {
		return result, false, err
	}
	digest := importHash(struct {
		Request  models.StartWorkspaceImportRequest
		Legacy   string
		Revision int64
	}{req, legacy.Hex(), expected})
	if old, findErr := s.Jobs.Existing(ctx, a.WorkspaceID(), a.UserID(), kh); findErr == nil {
		if old.CreationHash != digest || old.Migration != !legacy.IsZero() || !legacy.IsZero() && old.ID != legacy {
			return result, false, repositories.ErrImportConflict
		}
		result, err = s.dto(old, true)
		return result, true, err
	} else if !errors.Is(findErr, repositories.ErrImportNotFound) {
		return result, false, findErr
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	id := primitive.NewObjectID()
	if !legacy.IsZero() {
		id = legacy
	}
	source := sha256.Sum256([]byte(input.FileContent))
	j := &models.WorkspaceImportJob{ID: id, SchemaVersion: 1, WorkspaceID: a.WorkspaceID(), EnvironmentID: e, UserID: a.UserID(), MembershipRevision: m.AccessScopeRevision, Namespace: input.Namespace, FileName: input.FileName, SourceSHA256: hex.EncodeToString(source[:]), Status: "queued", Stage: "queued", Revision: 1, Active: true, CreatedAt: now, UpdatedAt: now, CreationKey: kh, CreationHash: digest, Migration: !legacy.IsZero()}
	if err = s.Jobs.ReserveAdmission(ctx, j); err != nil {
		return result, false, err
	}
	j.EncryptedInput, err = s.Cipher.Encrypt(importBinding(j, input))
	if err != nil || j.EncryptedInput == "" {
		return result, false, repositories.ErrImportUnavailable
	}
	if legacy.IsZero() {
		err = s.Jobs.Create(ctx, j)
	} else {
		err = s.Jobs.Migrate(ctx, j, expected)
	}
	if err != nil {
		if errors.Is(err, repositories.ErrImportConflict) {
			if old, e := s.Jobs.Existing(ctx, a.WorkspaceID(), a.UserID(), kh); e == nil && old.CreationHash == digest {
				result, e = s.dto(old, true)
				return result, true, e
			}
		}
		return result, false, err
	}
	result, err = s.dto(j, false)
	s.StartWorker()
	return result, false, err
}
func (s *WorkspaceImportService) readable(ctx context.Context, a ImportAccess, j *models.WorkspaceImportJob) error {
	m, err := s.authorize(ctx, a, false)
	if err != nil {
		return err
	}
	if j == nil || j.SchemaVersion != 1 || j.WorkspaceID != a.WorkspaceID() || !m.AccessScope.AllowsNamespace(j.EnvironmentID, j.Namespace) || !a.AllowsNamespace(j.EnvironmentID, j.Namespace) {
		return ErrImportAuthorization
	}
	return s.environment(ctx, j.WorkspaceID, j.EnvironmentID)
}
func (s *WorkspaceImportService) Get(ctx context.Context, a ImportAccess, id primitive.ObjectID) (models.WorkspaceImportResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, repositories.ImportOperationTimeout)
	defer cancel()
	if err := s.available(); err != nil {
		return models.WorkspaceImportResponse{}, err
	}
	if _, err := s.authorize(ctx, a, false); err != nil {
		return models.WorkspaceImportResponse{}, err
	}
	j, err := s.Jobs.Get(ctx, a.WorkspaceID(), id)
	if err != nil {
		return models.WorkspaceImportResponse{}, err
	}
	if err = s.readable(ctx, a, j); err != nil {
		return models.WorkspaceImportResponse{}, err
	}
	result, err := s.dto(j, true)
	if err != nil {
		return result, err
	}
	if err = s.readable(ctx, a, j); err != nil {
		return models.WorkspaceImportResponse{}, err
	}
	return result, nil
}
func (s *WorkspaceImportService) List(ctx context.Context, a ImportAccess, limit int, cursor string) ([]models.WorkspaceImportResponse, models.PageInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, repositories.ImportOperationTimeout)
	defer cancel()
	empty := models.PageInfo{}
	if err := s.available(); err != nil {
		return nil, empty, err
	}
	m, err := s.authorize(ctx, a, false)
	if err != nil {
		return nil, empty, err
	}
	if limit < 1 || limit > 50 {
		return nil, empty, ErrInvalidImportRequest
	}
	var before primitive.ObjectID
	if cursor != "" {
		before, err = repositories.ParseImportContinuation(cursor, a.WorkspaceID(), a.UserID(), m.AccessScopeRevision, m.AccessScope)
		if err != nil {
			return nil, empty, ErrInvalidImportRequest
		}
	}
	rows, err := s.Jobs.List(ctx, a.WorkspaceID(), m.AccessScope, limit+1, before)
	if err != nil {
		return nil, empty, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	result := []models.WorkspaceImportResponse{}
	for i := range rows {
		if err = s.readable(ctx, a, &rows[i]); err != nil {
			return nil, empty, err
		}
		dto, e := s.dto(&rows[i], false)
		if e != nil {
			return nil, empty, e
		}
		result = append(result, dto)
	}
	if _, err = s.authorize(ctx, a, false); err != nil {
		return nil, empty, err
	}
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		next := repositories.ImportContinuation(a.WorkspaceID(), a.UserID(), m.AccessScopeRevision, m.AccessScope, last.ID, last.CreatedAt)
		empty.NextCursor = &next
		empty.HasMore = true
	}
	return result, empty, nil
}
func (s *WorkspaceImportService) Legacy(ctx context.Context, a ImportAccess) ([]models.LegacyWorkspaceImportResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, repositories.ImportOperationTimeout)
	defer cancel()
	if err := s.available(); err != nil {
		return nil, err
	}
	if _, err := s.authorize(ctx, a, true); err != nil {
		return nil, err
	}
	rows, err := s.Jobs.Legacy(ctx, a.UserID())
	if err != nil {
		return nil, err
	}
	if _, err = s.authorize(ctx, a, true); err != nil {
		return nil, err
	}
	return rows, nil
}
func (s *WorkspaceImportService) Cancel(ctx context.Context, a ImportAccess, id primitive.ObjectID, key string, expected int64) (result models.WorkspaceImportResponse, replayed bool, outcome error) {
	ctx, bound := context.WithTimeout(ctx, repositories.ImportOperationTimeout)
	defer bound()
	if err := s.available(); err != nil {
		return result, false, err
	}
	if _, err := s.authorize(ctx, a, true); err != nil {
		return result, false, err
	}
	kh, err := importKey(key)
	if err != nil || expected < 1 || expected > 1<<53-2 {
		return result, false, ErrInvalidImportRequest
	}
	ctx, release, err := s.beginActor(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return result, false, err
	}
	defer func() { release(outcome) }()
	j, err := s.Jobs.Get(ctx, a.WorkspaceID(), id)
	if err != nil {
		return result, false, err
	}
	if err = s.readable(ctx, a, j); err != nil {
		return result, false, err
	}
	if j.CancelReceipt != nil {
		r := j.CancelReceipt
		if r.Key == kh && r.ActorID == a.UserID() && r.ExpectedRevision == expected {
			result, err = s.dto(j, true)
			return result, true, err
		}
		return result, false, repositories.ErrImportConflict
	}
	if err = s.Jobs.Cancel(ctx, a.WorkspaceID(), id, models.ImportCancelReceipt{Key: kh, ActorID: a.UserID(), ExpectedRevision: expected}); err != nil {
		return result, false, err
	}
	j, err = s.Jobs.Get(ctx, a.WorkspaceID(), id)
	if err != nil {
		return result, false, err
	}
	result, err = s.dto(j, true)
	return result, false, err
}
func normalizeImportAnalysis(a *models.WorkspaceImportAnalysis) (*models.WorkspaceImportAnalysis, error) {
	if a == nil {
		return nil, repositories.ErrImportUnavailable
	}
	copy := *a
	copy.DraftManifests = append([]models.ImportDraftManifest(nil), a.DraftManifests...)
	for i := range copy.DraftManifests {
		value, err := cloneDesiredValue(copy.DraftManifests[i].Manifest, 0, "/manifest")
		if err != nil {
			return nil, repositories.ErrImportUnavailable
		}
		manifest, ok := value.(map[string]any)
		if !ok {
			return nil, repositories.ErrImportUnavailable
		}
		copy.DraftManifests[i].Manifest = manifest
	}
	return &copy, nil
}
func (s *WorkspaceImportService) dto(j *models.WorkspaceImportJob, analysis bool) (models.WorkspaceImportResponse, error) {
	result := models.WorkspaceImportResponse{}
	if j == nil || j.SchemaVersion != 1 || j.ID.IsZero() || j.WorkspaceID.IsZero() || j.EnvironmentID.IsZero() || j.UserID.IsZero() || j.Revision < 1 || j.Revision > 1<<53-1 || len(j.FileName) > 128 || !buildCommit.MatchString(j.SourceSHA256) || len(j.SourceSHA256) != 64 {
		return result, repositories.ErrImportUnavailable
	}
	if err := s.Analyzer.ValidateInput(models.WorkspaceImportInput{FileName: j.FileName, FileContent: "services: {}", Namespace: j.Namespace}); err != nil {
		return result, repositories.ErrImportUnavailable
	}
	switch j.Status {
	case "queued", "running", "completed", "failed", "cancelled":
	default:
		return result, repositories.ErrImportUnavailable
	}
	if j.Stage != "queued" && j.Stage != "analysis" && j.Stage != "completed" && j.Stage != "failed" && j.Stage != "cancelled" {
		return result, repositories.ErrImportUnavailable
	}
	result = models.WorkspaceImportResponse{ID: j.ID.Hex(), WorkspaceID: j.WorkspaceID.Hex(), EnvironmentID: j.EnvironmentID.Hex(), CreatedBy: j.UserID.Hex(), Namespace: j.Namespace, FileName: j.FileName, SourceSHA256: j.SourceSHA256, Status: j.Status, Stage: j.Stage, Revision: j.Revision, CancelRequested: j.CancelRequested, CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt, CompletedAt: j.CompletedAt}
	if j.FailureCode != "" {
		switch j.FailureCode {
		case "cancelled", "worker_lease_expired", "authorization_changed", "input_unavailable", "analysis_failed", "analysis_invalid", "analysis_unsupported", "analysis_limit_exceeded", "analysis_timeout", "IMPORT_INPUT_INVALID", "IMPORT_INPUT_TOO_LARGE", "IMPORT_YAML_INVALID", "IMPORT_YAML_LIMIT", "IMPORT_YAML_UNSUPPORTED", "IMPORT_INTERPOLATION_UNSUPPORTED", "IMPORT_COMPOSE_UNSUPPORTED", "IMPORT_IMAGE_INVALID", "IMPORT_PORT_UNSUPPORTED", "IMPORT_DEPENDENCY_INVALID", "IMPORT_ANALYSIS_CANCELLED", "IMPORT_ANALYSIS_FAILED":
			result.FailureCode = j.FailureCode
		default:
			return result, repositories.ErrImportUnavailable
		}
	}
	if analysis && j.Status == "completed" {
		a, err := normalizeImportAnalysis(j.Analysis)
		if err != nil || a.Namespace != j.Namespace || a.SourceSHA256 != j.SourceSHA256 || s.Analyzer.ValidateAnalysis(a) != nil {
			return models.WorkspaceImportResponse{}, repositories.ErrImportUnavailable
		}
		result.Analysis = a
	}
	if j.CancelReceipt != nil {
		r := j.CancelReceipt
		if len(r.Key) != 64 || !buildCommit.MatchString(r.Key) || r.ActorID.IsZero() || r.ExpectedRevision < 1 || r.ExpectedRevision >= j.Revision {
			return models.WorkspaceImportResponse{}, repositories.ErrImportUnavailable
		}
	}
	if j.Draft != nil {
		r := j.Draft
		name, nameErr := validateDomainName(r.Name, ErrInvalidImportRequest)
		description, descriptionErr := validateDomainDescription(r.Description, ErrInvalidImportRequest)
		if j.Status != "completed" || len(r.Key) != 64 || !buildCommit.MatchString(r.Key) || r.ActorID.IsZero() || r.ExpectedRevision < 1 || r.ExpectedRevision >= j.Revision || len(r.AnalysisDigest) != 64 || !buildCommit.MatchString(r.AnalysisDigest) || nameErr != nil || descriptionErr != nil || name != r.Name || description != r.Description || !r.ClaimID.IsZero() && r.ClaimUntil.IsZero() {
			return models.WorkspaceImportResponse{}, repositories.ErrImportUnavailable
		}
	}
	if j.Draft != nil && !j.Draft.ApplicationID.IsZero() {
		result.DraftApplicationID = j.Draft.ApplicationID.Hex()
	}
	return result, nil
}
func (s *WorkspaceImportService) checkJob(ctx context.Context, j *models.WorkspaceImportJob) error {
	m, err := s.membership(ctx, j.WorkspaceID, j.UserID)
	if err != nil || !m.Role.CanManageMembers() || m.AccessScope != nil || m.AccessScopeRevision != j.MembershipRevision {
		return ErrImportAuthorization
	}
	return s.environment(ctx, j.WorkspaceID, j.EnvironmentID)
}
func (s *WorkspaceImportService) StartWorker() {
	if s.available() != nil {
		return
	}
	s.once.Do(func() {
		s.stop = make(chan struct{})
		capacity := make(chan struct{}, 4)
		s.workers.Add(1)
		workspaceImportWorkers.Store(s, struct{}{})
		go func() {
			defer s.workers.Done()

			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			for {
				select {
				case <-s.stop:
					return
				case <-tick.C:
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
						s.workers.Add(1)
						go func() { defer s.workers.Done(); defer func() { <-capacity }(); s.run(j) }()
					} else {
						<-capacity
					}
				}
			}
		}()
	})
}
func (s *WorkspaceImportService) StopWorker() {
	if s.stop != nil {
		s.closeOnce.Do(func() { close(s.stop); go func() { s.workers.Wait(); workspaceImportWorkers.Delete(s) }() })
	}
}
func (s *WorkspaceImportService) run(j *models.WorkspaceImportJob) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-s.stop:
				cancel()
				return
			case <-ctx.Done():
				return
			case <-tick.C:
				if s.checkJob(ctx, j) != nil || s.Jobs.Heartbeat(ctx, j) != nil {
					cancel()
					return
				}
			}
		}
	}()
	code := "analysis_failed"
	_, err := s.dto(j, false)
	if err == nil {
		err = s.checkJob(ctx, j)
	}
	var analysis *models.WorkspaceImportAnalysis
	if err == nil {
		values, e := s.Decryptor.Decrypt(j.EncryptedInput)
		input := models.WorkspaceImportInput{FileName: j.FileName, Namespace: j.Namespace, FileContent: values["fileContent"]}
		if e != nil || !reflect.DeepEqual(values, importBinding(j, input)) || s.Analyzer.ValidateInput(input) != nil || importHashRaw(input.FileContent) != j.SourceSHA256 {
			err = errors.New("input unavailable")
			code = "input_unavailable"
		} else {
			analysis, err = s.Analyzer.Analyze(ctx, input)
			if err != nil {
				code = ImportAnalysisFailureCode(err)
			}
		}
	} else {
		code = "authorization_changed"
	}
	if err == nil {
		bound, e := normalizeImportAnalysis(analysis)
		if e != nil || bound.Namespace != j.Namespace || bound.SourceSHA256 != j.SourceSHA256 || s.Analyzer.ValidateAnalysis(bound) != nil {
			err = errors.New("invalid analysis")
			code = "analysis_failed"
		} else {
			analysis = bound
		}
	}
	if err == nil {
		work, release, e := s.beginActor(ctx, j.WorkspaceID, j.UserID)
		if e == nil {
			e = s.checkJob(work, j)
			if e == nil {
				e = s.Jobs.Complete(work, j, analysis)
			}
			release(e)
		}
		err = e
		if errors.Is(err, ErrImportAuthorization) {
			code = "authorization_changed"
		}
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = "analysis_timeout"
		}
		finish, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = s.Jobs.Fail(finish, j, code)
	}
}
func importHashRaw(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}
func (s *WorkspaceImportService) Draft(ctx context.Context, a ImportAccess, id primitive.ObjectID, request models.WorkspaceImportDraftRequest, key string, expected int64) (application models.ApplicationResponse, result models.WorkspaceImportResponse, replayed bool, outcome error) {
	ctx, bound := context.WithTimeout(ctx, repositories.ImportOperationTimeout)
	defer bound()
	if err := s.available(); err != nil {
		return application, result, false, err
	}
	if s.Applications == nil {
		return application, result, false, repositories.ErrImportUnavailable
	}
	if _, err := s.authorize(ctx, a, true); err != nil {
		return application, result, false, err
	}
	kh, err := importKey(key)
	if err != nil || expected < 1 || expected > 1<<53-2 {
		return application, result, false, ErrInvalidImportRequest
	}
	name, err := validateDomainName(request.Name, ErrInvalidImportRequest)
	if err != nil {
		return application, result, false, ErrInvalidImportRequest
	}
	description, err := validateDomainDescription(request.Description, ErrInvalidImportRequest)
	if err != nil {
		return application, result, false, ErrInvalidImportRequest
	}
	ctx, release, err := s.beginActor(ctx, a.WorkspaceID(), a.UserID())
	if err != nil {
		return application, result, false, err
	}
	defer func() { release(outcome) }()
	j, err := s.Jobs.Get(ctx, a.WorkspaceID(), id)
	if err != nil {
		return application, result, false, err
	}
	if err = s.readable(ctx, a, j); err != nil {
		return application, result, false, err
	}
	result, err = s.dto(j, true)
	if err != nil {
		return application, result, false, err
	}
	if j.Status != "completed" || result.Analysis == nil || result.Analysis.Digest != request.AnalysisDigest {
		return application, result, false, repositories.ErrImportConflict
	}
	receipt := models.ImportDraftReceipt{Key: kh, ActorID: a.UserID(), ExpectedRevision: expected, Name: name, Description: description, AnalysisDigest: request.AnalysisDigest}
	if j.Draft != nil {
		old := j.Draft
		if old.Key != kh || old.ActorID != receipt.ActorID || old.ExpectedRevision != expected || old.Name != name || old.Description != description || old.AnalysisDigest != request.AnalysisDigest {
			return application, result, false, repositories.ErrImportConflict
		}
		replayed = true
		if !old.ApplicationID.IsZero() {
			application, err = s.Applications.GetApplication(ctx, j.WorkspaceID, old.ApplicationID)
			if err != nil {
				return application, result, true, err
			}
			if application.WorkspaceID != j.WorkspaceID.Hex() || application.EnvironmentID != j.EnvironmentID.Hex() {
				return models.ApplicationResponse{}, models.WorkspaceImportResponse{}, true, repositories.ErrImportUnavailable
			}
			return application, result, true, nil
		}
	} else {
		if j.Revision != expected {
			return application, result, false, repositories.ErrImportConflict
		}
		if err = s.Jobs.ReserveDraft(ctx, j.WorkspaceID, j.ID, receipt); err != nil {
			return application, result, false, err
		}
	}
	claim := primitive.NewObjectID()
	if err = s.Jobs.ClaimDraft(ctx, j.WorkspaceID, j.ID, claim, kh); err != nil {
		return application, result, replayed, err
	}
	nodes := []any{}
	for i, draft := range result.Analysis.DraftManifests {
		kind := ""
		switch draft.Kind {
		case "Deployment":
			kind = "deployment"
		case "Service":
			kind = "service"
		default:
			return application, result, replayed, repositories.ErrImportUnavailable
		}
		nodes = append(nodes, map[string]any{"id": fmt.Sprintf("import-%s-%d", j.ID.Hex(), i), "type": kind, "position": map[string]any{"x": float64(i%4) * 300, "y": float64(i/4) * 200}, "data": map[string]any{"label": draft.ServiceName, "manifest": draft.Manifest}})
	}
	// A stable internal key plus immutable publication actor metadata makes retries across
	// actors and instances converge on one Application, even after a lost write.
	appRequest := models.CreateApplicationRequest{Name: name, Description: description, EnvironmentID: j.EnvironmentID.Hex(), DesiredState: models.DesiredState{"nodes": nodes, "edges": []any{}, "workspaceId": j.WorkspaceID.Hex(), "environmentId": j.EnvironmentID.Hex()}}
	application, _, err = s.Applications.CreateApplication(ctx, receipt.ActorID, j.WorkspaceID, j.EnvironmentID, appRequest, "import-draft:"+j.ID.Hex())
	if err != nil {
		return application, result, replayed, err
	}
	appID, err := primitive.ObjectIDFromHex(application.ID)
	if err != nil || appID.IsZero() || application.WorkspaceID != j.WorkspaceID.Hex() || application.EnvironmentID != j.EnvironmentID.Hex() {
		return models.ApplicationResponse{}, result, replayed, repositories.ErrImportUnavailable
	}
	if err = s.Jobs.FinishDraft(ctx, j.WorkspaceID, j.ID, claim, appID); err != nil {
		return application, result, replayed, err
	}
	j, err = s.Jobs.Get(ctx, j.WorkspaceID, j.ID)
	if err != nil {
		return application, result, replayed, err
	}
	result, err = s.dto(j, true)
	return application, result, replayed, err
}
