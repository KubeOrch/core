package models

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"k8s.io/apimachinery/pkg/util/validation"
)

const AgentEventsCapability = "events.read"
const AgentLogsCapability = "logs.read"
const AgentEvidenceMaxSequence = uint64(9000000000000000)
const AgentEvidenceMaxBytes = 64 * 1024
const AgentEvidenceMaxBatches = 128
const AgentEvidenceMaxEntries = 64
const AgentEvidenceRetention = 15 * time.Minute

var ErrAgentEvidenceInvalid = errors.New("invalid structured agent evidence")
var ErrAgentEvidenceUnavailable = errors.New("agent evidence unavailable")
var ErrAgentEvidenceBusy = errors.New("agent evidence policy busy")
var ErrAgentEvidenceLimit = errors.New("agent evidence capacity reached")
var ErrAgentEvidenceReplay = errors.New("agent evidence sequence conflict")

type AgentEvidenceResource struct {
	Group    string `json:"group,omitempty" bson:"group,omitempty"`
	Version  string `json:"version" bson:"version"`
	Resource string `json:"resource" bson:"resource"`
	Name     string `json:"name" bson:"name"`
	UID      string `json:"uid" bson:"uid"`
}
type AgentEvidenceSource struct {
	RegistrationID string                `json:"registrationId" bson:"registration_id"`
	SessionID      string                `json:"sessionId" bson:"session_id"`
	WorkspaceID    string                `json:"workspaceId" bson:"workspace_id"`
	EnvironmentID  string                `json:"environmentId" bson:"environment_id"`
	Namespace      string                `json:"namespace" bson:"namespace"`
	ResourceID     string                `json:"resourceId" bson:"resource_id"`
	Resource       AgentEvidenceResource `json:"resource" bson:"resource"`
}
type AgentEventState struct {
	Phase              string `json:"phase"`
	Ready              *bool  `json:"ready,omitempty"`
	ReasonCode         string `json:"reasonCode,omitempty"`
	DesiredReplicas    *int64 `json:"desiredReplicas,omitempty"`
	AvailableReplicas  *int64 `json:"availableReplicas,omitempty"`
	ObservedGeneration *int64 `json:"observedGeneration,omitempty"`
}
type AgentEventEnvelope struct {
	SchemaVersion string              `json:"schemaVersion"`
	EventID       string              `json:"eventId"`
	Sequence      uint64              `json:"sequence"`
	OccurredAt    time.Time           `json:"occurredAt"`
	Source        AgentEvidenceSource `json:"source"`
	Kind          string              `json:"kind"`
	State         AgentEventState     `json:"state"`
}
type AgentEventBatch struct {
	SchemaVersion string               `json:"schemaVersion"`
	BatchID       string               `json:"batchId"`
	Sequence      uint64               `json:"sequence"`
	Source        AgentEvidenceSource  `json:"source"`
	Events        []AgentEventEnvelope `json:"events"`
}
type AgentLogEntry struct {
	Sequence   uint64    `json:"sequence"`
	Timestamp  time.Time `json:"timestamp"`
	Level      string    `json:"level"`
	EventCode  string    `json:"eventCode"`
	Count      int64     `json:"count"`
	DurationMs int64     `json:"durationMs"`
	Untrusted  bool      `json:"untrusted"`
}
type AgentLogBatch struct {
	SchemaVersion string              `json:"schemaVersion"`
	DataPolicy    string              `json:"dataPolicy"`
	BatchID       string              `json:"batchId"`
	Sequence      uint64              `json:"sequence"`
	Source        AgentEvidenceSource `json:"source"`
	WindowStart   time.Time           `json:"windowStart"`
	WindowEnd     time.Time           `json:"windowEnd"`
	Entries       []AgentLogEntry     `json:"entries"`
	OmittedCount  int64               `json:"omittedCount"`
}
type AgentEventsPage struct {
	SchemaVersion string               `json:"schemaVersion"`
	Source        AgentEvidenceSource  `json:"source"`
	ReceivedAt    time.Time            `json:"receivedAt"`
	Stale         bool                 `json:"stale"`
	Items         []AgentEventEnvelope `json:"items"`
	PageInfo      PageInfo             `json:"pageInfo"`
}
type AgentLogsPage struct {
	SchemaVersion string              `json:"schemaVersion"`
	DataPolicy    string              `json:"dataPolicy"`
	Source        AgentEvidenceSource `json:"source"`
	ReceivedAt    time.Time           `json:"receivedAt"`
	Stale         bool                `json:"stale"`
	Items         []AgentLogEntry     `json:"items"`
	PageInfo      PageInfo            `json:"pageInfo"`
}

func EvidenceResourceID(resource AgentEvidenceResource, namespace string) string {
	gv := resource.Version
	if resource.Group != "" {
		gv = resource.Group + "/" + resource.Version
	}
	digest := sha256.Sum256([]byte(gv + "\x00" + resource.Resource + "\x00" + namespace + "\x00" + resource.Name))
	return hex.EncodeToString(digest[:])
}
func CanonicalEvidenceID(text string) bool {
	id, err := primitive.ObjectIDFromHex(text)
	return err == nil && !id.IsZero() && id.Hex() == text
}
func CanonicalEvidenceUUID(text string) bool {
	id, err := uuid.Parse(text)
	return err == nil && id != uuid.Nil && id.String() == text
}
func (s AgentEvidenceSource) Valid() bool {
	if !CanonicalEvidenceID(s.RegistrationID) || !CanonicalEvidenceID(s.SessionID) || !CanonicalEvidenceID(s.WorkspaceID) || !CanonicalEvidenceID(s.EnvironmentID) || len(validation.IsDNS1123Label(s.Namespace)) > 0 || s.ResourceID != EvidenceResourceID(s.Resource, s.Namespace) {
		return false
	}
	r := s.Resource
	if r.Version != "v1" || len(validation.IsDNS1123Subdomain(r.Name)) > 0 || r.UID == "" || len(r.UID) > 128 || !utf8.ValidString(r.UID) || strings.ContainsAny(r.UID, " \x00\r\n\t/\\") {
		return false
	}
	return r.Group == "" && r.Resource == "pods" || r.Group == "batch" && r.Resource == "jobs"
}
func validEvidenceTime(at, now time.Time) bool {
	return !at.IsZero() && !at.Before(now.Add(-AgentEvidenceRetention)) && !at.After(now.Add(5*time.Second))
}
func validEvidenceSequence(v uint64) bool {
	return v > 0 && v <= AgentEvidenceMaxSequence && v <= math.MaxInt64
}
func enum(value string, options ...string) bool {
	for _, option := range options {
		if value == option {
			return true
		}
	}
	return false
}
func (e AgentEventEnvelope) Valid(now time.Time) bool {
	if e.SchemaVersion != "kubeorch.agent.event.v1" || !CanonicalEvidenceUUID(e.EventID) || !validEvidenceSequence(e.Sequence) || !validEvidenceTime(e.OccurredAt, now) || !e.Source.Valid() || !enum(e.Kind, "ADDED", "MODIFIED", "DELETED", "STATUS") || !enum(e.State.Phase, "Pending", "Running", "Succeeded", "Failed", "Unknown", "Active", "Terminating") {
		return false
	}
	if e.State.ReasonCode != "" && !enum(e.State.ReasonCode, "Ready", "NotReady", "Completed", "Failed", "Active", "Unknown") {
		return false
	}
	for _, v := range []*int64{e.State.DesiredReplicas, e.State.AvailableReplicas} {
		if v != nil && (*v < 0 || *v > 1000000) {
			return false
		}
	}
	return e.State.ObservedGeneration == nil || (*e.State.ObservedGeneration >= 0 && *e.State.ObservedGeneration <= 9000000000000000)
}
func (b AgentEventBatch) Valid(now time.Time) bool {
	if b.SchemaVersion != "kubeorch.agent.event-batch.v1" || !CanonicalEvidenceUUID(b.BatchID) || !validEvidenceSequence(b.Sequence) || !b.Source.Valid() || len(b.Events) < 1 || len(b.Events) > AgentEvidenceMaxEntries {
		return false
	}
	seen := map[string]bool{}
	var last uint64
	for _, e := range b.Events {
		if !e.Valid(now) || e.Source != b.Source || seen[e.EventID] || e.Sequence <= last {
			return false
		}
		seen[e.EventID] = true
		last = e.Sequence
	}
	return true
}
func (e AgentLogEntry) Valid(now time.Time) bool {
	return validEvidenceSequence(e.Sequence) && validEvidenceTime(e.Timestamp, now) && enum(e.Level, "debug", "info", "warn", "error") && enum(e.EventCode, "STARTED", "READY", "RETRY", "SUCCEEDED", "FAILED", "STOPPED") && e.Count >= 0 && e.Count <= 1000000 && e.DurationMs >= 0 && e.DurationMs <= 300000 && e.Untrusted
}
func (b AgentLogBatch) Valid(now time.Time) bool {
	if b.Source.Resource.Group != "" || b.Source.Resource.Version != "v1" || b.Source.Resource.Resource != "pods" {
		return false
	}
	if b.SchemaVersion != "kubeorch.agent.log-page.v1" || b.DataPolicy != "kubeorch.workload-log.v1" || !CanonicalEvidenceUUID(b.BatchID) || !validEvidenceSequence(b.Sequence) || !b.Source.Valid() || len(b.Entries) > AgentEvidenceMaxEntries || b.Entries == nil || b.OmittedCount < 0 || b.OmittedCount > 4096 || !validEvidenceTime(b.WindowStart, now) || !validEvidenceTime(b.WindowEnd, now) || b.WindowEnd.Before(b.WindowStart) || b.WindowEnd.Sub(b.WindowStart) > 5*time.Minute {
		return false
	}
	var last uint64
	for _, e := range b.Entries {
		if !e.Valid(now) || e.Sequence <= last || e.Timestamp.Before(b.WindowStart) || e.Timestamp.After(b.WindowEnd) {
			return false
		}
		last = e.Sequence
	}
	return len(b.Entries) > 0 || b.OmittedCount > 0
}

// DecodeAgentEvidence rejects duplicate keys, aliases, nulls, excessive depth,
// unknown fields, invalid UTF-8 and trailing data before typed decoding.
func DecodeAgentEvidence(raw []byte, out any) error {
	if len(raw) == 0 || len(raw) > AgentEvidenceMaxBytes || !utf8.Valid(raw) {
		return ErrAgentEvidenceInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := evidenceJSONValue(d, 0); err != nil {
		return ErrAgentEvidenceInvalid
	}
	if _, err := d.Token(); err != io.EOF {
		return ErrAgentEvidenceInvalid
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return ErrAgentEvidenceInvalid
	}
	// Standard encoding/json matches case aliases. Round-trip key checking
	// rejects aliases and missing required scalar keys (including false/zero).
	canonical, err := json.Marshal(out)
	if err != nil {
		return ErrAgentEvidenceInvalid
	}
	var supplied, expected any
	a := json.NewDecoder(bytes.NewReader(raw))
	a.UseNumber()
	_ = a.Decode(&supplied)
	a = json.NewDecoder(bytes.NewReader(canonical))
	a.UseNumber()
	_ = a.Decode(&expected)
	if !sameEvidenceKeys(supplied, expected) {
		return ErrAgentEvidenceInvalid
	}
	return nil
}
func evidenceJSONValue(d *json.Decoder, depth int) error {
	if depth > 12 {
		return ErrAgentEvidenceInvalid
	}
	token, err := d.Token()
	if err != nil || token == nil {
		return ErrAgentEvidenceInvalid
	}
	if delim, ok := token.(json.Delim); ok {
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				key, err := d.Token()
				s, ok := key.(string)
				if err != nil || !ok || seen[s] {
					return ErrAgentEvidenceInvalid
				}
				seen[s] = true
				if evidenceJSONValue(d, depth+1) != nil {
					return ErrAgentEvidenceInvalid
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim('}') {
				return ErrAgentEvidenceInvalid
			}
		case '[':
			for d.More() {
				if evidenceJSONValue(d, depth+1) != nil {
					return ErrAgentEvidenceInvalid
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim(']') {
				return ErrAgentEvidenceInvalid
			}
		default:
			return ErrAgentEvidenceInvalid
		}
	}
	return nil
}
func sameEvidenceKeys(a, b any) bool {
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for key, v := range av {
			w, ok := bv[key]
			if !ok || !sameEvidenceKeys(v, w) {
				return false
			}
		}
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i, v := range av {
			if !sameEvidenceKeys(v, bv[i]) {
				return false
			}
		}
	}
	return true
}
