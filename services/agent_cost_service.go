package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
	"time"
)

var ErrAgentCostInvalid = errors.New("invalid agent cost task")

type AgentCostTaskStore interface {
	Enqueue(context.Context, models.AgentCostTask, time.Time) error
	Claim(context.Context, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, primitive.ObjectID, string, time.Time) (*models.AgentCostTask, error)
	Get(context.Context, primitive.ObjectID) (models.AgentCostTask, error)
	Complete(context.Context, models.AgentCostTask, primitive.ObjectID, models.AgentCostResult, string, time.Time) error
}
type AgentCostService struct {
	agents      AgentStore
	tasks       AgentCostTaskStore
	now         func() time.Time
	audit       AuditRecorder
	connections IntegrationConnectionStore
}

func (s *AgentCostService) WithAudit(a AuditRecorder) *AgentCostService { s.audit = a; return s }
func (s *AgentCostService) WithConnections(c IntegrationConnectionStore) *AgentCostService {
	s.connections = c
	return s
}

func NewAgentCostService(agents AgentStore, tasks AgentCostTaskStore) *AgentCostService {
	return &AgentCostService{agents: agents, tasks: tasks, now: time.Now}
}

type agentCostScope struct {
	workspace, environment, registration primitive.ObjectID
	connection                           primitive.ObjectID
	revision                             int64
}
type agentCostScopeKey struct{}

func agentCostContext(ctx context.Context, w, e, r primitive.ObjectID) context.Context {
	return context.WithValue(ctx, agentCostScopeKey{}, agentCostScope{workspace: w, environment: e, registration: r})
}
func agentCostConnectionContext(ctx context.Context, i models.IntegrationConnection) context.Context {
	return context.WithValue(ctx, agentCostScopeKey{}, agentCostScope{workspace: i.WorkspaceID, environment: i.EnvironmentID, registration: i.AgentRegistrationID, connection: i.ID, revision: i.Revision})
}
func (s *AgentCostService) validateLiveConnection(ctx context.Context, scope agentCostScope) error {
	if scope.connection.IsZero() {
		return nil
	} // Creation checks precede persistence.
	if s.connections == nil {
		return ErrOpenCostDisconnected
	}
	i, err := s.connections.Find(ctx, scope.workspace, scope.connection)
	if err != nil || i.RevokedAt != nil || i.Revision != scope.revision || i.Transport != "agent" || i.AgentRegistrationID != scope.registration || i.EnvironmentID != scope.environment {
		return ErrOpenCostDisconnected
	}
	return nil
}
func (s *AgentCostService) validateTaskConnection(ctx context.Context, task models.AgentCostTask) error {
	return s.validateLiveConnection(ctx, agentCostScope{workspace: task.WorkspaceID, environment: task.EnvironmentID, registration: task.RegistrationID, connection: task.ConnectionID, revision: task.ConnectionRevision})
}

func (s *AgentCostService) ValidateConnection(ctx context.Context, w, e, id primitive.ObjectID, credentials map[string]string) error {
	if w.IsZero() || e.IsZero() || id.IsZero() || len(credentials) != 1 || !validCostCurrency(credentials["currency"]) {
		return ErrOpenCostInvalidConfig
	}
	p, ok := s.agents.(AgentPersistence)
	if !ok {
		return ErrAgentPersistence
	}
	r, found, err := p.LookupRegistrationContext(ctx, id)
	if err != nil {
		return ErrAgentPersistence
	}
	if !found || r.WorkspaceID != w || r.EnvironmentID != e || r.Namespace == "" || r.Status == models.AgentRevoked || r.RevokedAt != nil || !observationContains(r.Capabilities, models.AgentCostCapability) {
		return ErrOpenCostInvalidConfig
	}
	return nil
}
func validCostCurrency(v string) bool {
	if len(v) != 3 {
		return false
	}
	for _, c := range v {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return true
}

func validAgentCostRequest(req models.AgentCostRequest, now time.Time) bool {
	switch req.Operation {
	case "installInfo":
		return req.Start.IsZero() && req.End.IsZero() && req.Aggregate == ""
	case "allocation":
		return !req.Start.IsZero() && req.End.After(req.Start) && req.End.Sub(req.Start) <= 7*24*time.Hour && !req.End.After(now.Add(time.Minute)) && (req.Aggregate == "namespace" || req.Aggregate == "container")
	default:
		return false
	}
}
func (s *AgentCostService) registration(ctx context.Context, scope agentCostScope) (models.AgentRegistration, error) {
	p, ok := s.agents.(AgentPersistence)
	if !ok {
		return models.AgentRegistration{}, ErrAgentPersistence
	}
	r, found, err := p.LookupRegistrationContext(ctx, scope.registration)
	if err != nil {
		return r, ErrAgentPersistence
	}
	if !found || scope.workspace.IsZero() || scope.environment.IsZero() || r.WorkspaceID != scope.workspace || r.EnvironmentID != scope.environment || r.Namespace == "" {
		return r, ErrAgentCapability
	}
	if r.Status != models.AgentActive || r.RevokedAt != nil {
		return r, ErrAgentRevoked
	}
	if !observationContains(r.Capabilities, models.AgentCostCapability) {
		return r, ErrAgentCapability
	}
	return r, nil
}
func (s *AgentCostService) authenticate(ctx context.Context, id, identity primitive.ObjectID, credential string) (models.AgentSession, models.AgentRegistration, error) {
	if identity.IsZero() {
		return models.AgentSession{}, models.AgentRegistration{}, ErrAgentNotFound
	}
	sess, r, err := NewAgentRegistrationService(s.agents).AuthorizeSessionContext(ctx, id, identity, credential)
	if err != nil {
		return sess, r, err
	}
	_, err = s.registration(ctx, agentCostScope{workspace: sess.WorkspaceID, environment: sess.EnvironmentID, registration: sess.RegistrationID})
	if err != nil {
		return sess, r, err
	}
	if sess.Namespace != r.Namespace || !observationContains(sess.Capabilities, models.AgentCostCapability) {
		return sess, r, ErrAgentCapability
	}
	return sess, r, nil
}
func (s *AgentCostService) Poll(ctx context.Context, id, identity primitive.ObjectID, credential string) (*models.AgentCostTask, error) {
	sess, r, err := s.authenticate(ctx, id, identity, credential)
	if err != nil {
		return nil, err
	}
	task, err := s.tasks.Claim(ctx, r.ID, r.WorkspaceID, r.EnvironmentID, sess.ID, r.Namespace, s.now())
	if err != nil {
		return nil, err
	}
	// A concurrent revoke cannot make a claimed task readable through this poll.
	if _, _, err = s.authenticate(ctx, id, identity, credential); err != nil {
		return nil, err
	}
	if task != nil {
		if err := s.validateTaskConnection(ctx, *task); err != nil {
			return nil, err
		}
	}
	return task, nil
}
func (s *AgentCostService) Complete(ctx context.Context, id, identity, taskID primitive.ObjectID, credential string, result models.AgentCostResult) error {
	sess, r, err := s.authenticate(ctx, id, identity, credential)
	if err != nil {
		return err
	}
	if len(result.Body) > models.MaxAgentCostResponse || (len(result.Body) > 0 && !json.Valid(result.Body)) {
		return ErrAgentCostInvalid
	}
	if result.ErrorCode != "" {
		switch result.ErrorCode {
		case "unavailable", "unauthorized", "unsupported", "invalid_response", "deadline", "invalid_task":
		default:
			return ErrAgentCostInvalid
		}
		if len(result.Body) != 0 || result.StatusCode != 0 {
			return ErrAgentCostInvalid
		}
	} else if result.StatusCode != http.StatusOK || len(result.Body) == 0 {
		return ErrAgentCostInvalid
	}
	task, err := s.tasks.Get(ctx, taskID)
	if err != nil {
		return err
	}
	if task.SessionID != sess.ID || task.RegistrationID != r.ID || task.WorkspaceID != r.WorkspaceID || task.EnvironmentID != r.EnvironmentID || task.Namespace != r.Namespace || !task.ExpiresAt.After(s.now()) {
		return ErrAgentCapability
	}
	if err := s.validateTaskConnection(ctx, task); err != nil {
		return err
	}
	if result.ErrorCode == "" && !validAgentCostBody(task, result.Body) {
		return ErrAgentCostInvalid
	}
	raw, _ := json.Marshal(result)
	sum := sha256.Sum256(raw)
	return s.tasks.Complete(ctx, task, sess.ID, result, hex.EncodeToString(sum[:]), s.now())
}

// Request waits only for this durable task, and checks current tenant grant both
// before enqueue and on consume. Claimed work is never reassigned after reconnect.
func (s *AgentCostService) Request(ctx context.Context, req models.AgentCostRequest) (*http.Response, []byte, error) {
	scope, ok := ctx.Value(agentCostScopeKey{}).(agentCostScope)
	if !ok || !validAgentCostRequest(req, s.now()) {
		return nil, nil, ErrOpenCostInvalidConfig
	}
	if err := s.validateLiveConnection(ctx, scope); err != nil {
		return nil, nil, err
	}
	r, err := s.registration(ctx, scope)
	if err != nil {
		return nil, nil, ErrOpenCostDisconnected
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	task := models.AgentCostTask{ID: primitive.NewObjectID(), RegistrationID: r.ID, WorkspaceID: r.WorkspaceID, EnvironmentID: r.EnvironmentID, Namespace: r.Namespace, Request: req, ExpiresAt: deadline, PurgeAt: deadline.Add(time.Minute), State: "pending", ConnectionID: scope.connection, ConnectionRevision: scope.revision}
	event := models.AuditEvent{WorkspaceID: r.WorkspaceID, ActorID: r.ID, ResourceID: r.ID, OperationID: task.ID, Action: "agent_cost.requested", Outcome: "attempted"}
	if s.audit != nil {
		if err := s.audit.Record(ctx, event); err != nil {
			return nil, nil, ErrOpenCostDisconnected
		}
	}
	succeeded := false
	defer func() {
		if s.audit != nil && !succeeded {
			auditCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			event.Outcome = "failed"
			_ = s.audit.Record(auditCtx, event)
		}
	}()
	if err = s.tasks.Enqueue(ctx, task, s.now()); err != nil {
		return nil, nil, ErrOpenCostDisconnected
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, nil, ErrOpenCostDisconnected
		case <-ticker.C:
		}
		current, err := s.tasks.Get(ctx, task.ID)
		if err != nil {
			return nil, nil, ErrOpenCostDisconnected
		}
		if err := s.validateLiveConnection(ctx, scope); err != nil {
			return nil, nil, err
		}
		if !current.ExpiresAt.After(s.now()) {
			return nil, nil, ErrOpenCostDisconnected
		}
		if current.State != "complete" || current.Result == nil || !current.LeaseReleased {
			continue
		}
		live, err := s.registration(ctx, scope)
		if err != nil || live.Namespace != task.Namespace || (!live.CurrentSessionID.IsZero() && live.CurrentSessionID != current.SessionID) {
			return nil, nil, ErrOpenCostDisconnected
		}
		p := s.agents.(AgentPersistence)
		sess, found, err := p.LookupSessionContext(ctx, current.SessionID)
		if err != nil || !found || sess.RevokedAt != nil || !sess.ExpiresAt.After(s.now()) || sess.RegistrationID != r.ID || sess.WorkspaceID != r.WorkspaceID || sess.EnvironmentID != r.EnvironmentID || sess.Namespace != r.Namespace || !observationContains(sess.Capabilities, models.AgentCostCapability) {
			return nil, nil, ErrOpenCostDisconnected
		}
		switch current.Result.ErrorCode {
		case "":
			if s.audit != nil {
				event.Outcome = "succeeded"
				if err := s.audit.Record(ctx, event); err != nil {
					return nil, nil, ErrOpenCostDisconnected
				}
			}
			succeeded = true
			return &http.Response{StatusCode: current.Result.StatusCode}, current.Result.Body, nil
		case "unauthorized":
			return nil, nil, ErrOpenCostUnauthorized
		case "unsupported":
			return nil, nil, ErrOpenCostUnsupported
		case "invalid_response", "invalid_task":
			return nil, nil, ErrOpenCostUnavailable
		default:
			return nil, nil, ErrOpenCostDisconnected
		}
	}
}
