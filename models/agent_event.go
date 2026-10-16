package models

import (
	"errors"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// AgentEvent is a read-only, source-scoped observation. It intentionally has
// no Kubernetes object payload, labels, annotations, or secret-bearing fields.
type AgentEvent struct {
	ID             primitive.ObjectID `bson:"_id" json:"id"`
	WorkspaceID    primitive.ObjectID `bson:"workspace_id" json:"workspaceId"`
	EnvironmentID  primitive.ObjectID `bson:"environment_id" json:"environmentId"`
	Namespace      string             `bson:"namespace" json:"namespace"`
	RegistrationID primitive.ObjectID `bson:"registration_id" json:"registrationId"`
	SessionID      primitive.ObjectID `bson:"session_id" json:"sessionId"`
	Source         string             `bson:"source" json:"source"`
	Sequence       uint64             `bson:"sequence" json:"sequence"`
	Kind           string             `bson:"kind" json:"kind"`
	Reason         string             `bson:"reason,omitempty" json:"reason,omitempty"`
	Message        string             `bson:"message,omitempty" json:"message,omitempty"`
	OccurredAt     time.Time          `bson:"occurred_at" json:"occurredAt"`
	Fields         map[string]string  `bson:"fields,omitempty" json:"fields,omitempty"`
}

// AgentLogLine is a bounded, read-only log line. Text is untrusted and is
// never interpreted as a command or returned with Kubernetes metadata.
type AgentLogLine struct {
	ID             primitive.ObjectID `bson:"_id" json:"id"`
	WorkspaceID    primitive.ObjectID `bson:"workspace_id" json:"workspaceId"`
	EnvironmentID  primitive.ObjectID `bson:"environment_id" json:"environmentId"`
	Namespace      string             `bson:"namespace" json:"namespace"`
	RegistrationID primitive.ObjectID `bson:"registration_id" json:"registrationId"`
	SessionID      primitive.ObjectID `bson:"session_id" json:"sessionId"`
	Source         string             `bson:"source" json:"source"`
	Stream         string             `bson:"stream" json:"stream"`
	Sequence       uint64             `bson:"sequence" json:"sequence"`
	Line           string             `bson:"line" json:"line"`
	OccurredAt     time.Time          `bson:"occurred_at" json:"occurredAt"`
}

const (
	MaxAgentEventMessageBytes = 4 * 1024
	MaxAgentLogLineBytes      = 4 * 1024
	MaxAgentEventFields       = 16
	MaxAgentEventFieldBytes   = 256
	MaxAgentPageSize          = 100
	MaxAgentPageBytes         = 256 * 1024
	MaxAgentRetentionRows     = 100000
)

var ErrInvalidAgentEvent = errors.New("invalid agent event")
var ErrInvalidAgentLogLine = errors.New("invalid agent log line")

// AgentEventListQuery is an internal storage query. BeforeAt/BeforeID are
// populated only after a signed service cursor has been verified.
type AgentEventListQuery struct {
	WorkspaceID    primitive.ObjectID
	RegistrationID primitive.ObjectID
	EnvironmentID  primitive.ObjectID
	Namespace      string
	Kind           string
	Source         string
	From           time.Time
	To             time.Time
	Limit          int
	BeforeAt       time.Time
	BeforeID       primitive.ObjectID
}

type AgentLogListQuery struct {
	WorkspaceID    primitive.ObjectID
	RegistrationID primitive.ObjectID
	EnvironmentID  primitive.ObjectID
	Namespace      string
	Stream         string
	From           time.Time
	To             time.Time
	Limit          int
	BeforeAt       time.Time
	BeforeID       primitive.ObjectID
}

type AgentEventPage struct {
	Items      []AgentEvent `json:"items"`
	NextCursor *string      `json:"nextCursor"`
	HasMore    bool         `json:"hasMore"`
}

type AgentLogPage struct {
	Items      []AgentLogLine `json:"items"`
	NextCursor *string        `json:"nextCursor"`
	HasMore    bool           `json:"hasMore"`
}

func (e AgentEvent) Validate() error {
	if e.ID.IsZero() || e.WorkspaceID.IsZero() || e.EnvironmentID.IsZero() || e.RegistrationID.IsZero() || e.SessionID.IsZero() || e.Source == "" || e.Sequence == 0 || e.Kind == "" || e.OccurredAt.IsZero() {
		return ErrInvalidAgentEvent
	}
	if len(e.Source) > 128 || len(e.Kind) > 128 || len(e.Reason) > 256 || len(e.Message) > MaxAgentEventMessageBytes || strings.ContainsAny(e.Source+e.Kind+e.Reason, "\x00\r\n") {
		return ErrInvalidAgentEvent
	}
	if len(e.Fields) > MaxAgentEventFields {
		return ErrInvalidAgentEvent
	}
	for key, value := range e.Fields {
		if key == "" || len(key) > 64 || len(value) > MaxAgentEventFieldBytes || strings.ContainsRune(key, '\x00') || strings.ContainsRune(value, '\x00') {
			return ErrInvalidAgentEvent
		}
	}
	return nil
}

func (l AgentLogLine) Validate() error {
	if l.ID.IsZero() || l.WorkspaceID.IsZero() || l.EnvironmentID.IsZero() || l.RegistrationID.IsZero() || l.SessionID.IsZero() || l.Source == "" || l.Stream == "" || l.Sequence == 0 || l.OccurredAt.IsZero() || len(l.Line) > MaxAgentLogLineBytes {
		return ErrInvalidAgentLogLine
	}
	if len(l.Source) > 128 || len(l.Stream) > 32 || strings.ContainsAny(l.Source+l.Stream, "\x00\r\n") || strings.ContainsRune(l.Line, '\x00') {
		return ErrInvalidAgentLogLine
	}
	return nil
}
