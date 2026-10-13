package models

import (
	"encoding/json"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

const AgentCostCapability = "costs.read"
const MaxAgentCostResponse = 4 << 20
const AgentCostQueueSlots = 8

// AgentCostRequest carries no URL, HTTP method, provider credential or tenant input.
type AgentCostRequest struct {
	Operation string    `bson:"operation" json:"operation"`
	Start     time.Time `bson:"start,omitempty" json:"start,omitempty"`
	End       time.Time `bson:"end,omitempty" json:"end,omitempty"`
	Aggregate string    `bson:"aggregate,omitempty" json:"aggregate,omitempty"`
}
type AgentCostTask struct {
	SlotKey            string             `bson:"slot_key" json:"-"`
	ID                 primitive.ObjectID `bson:"task_id" json:"id"`
	RegistrationID     primitive.ObjectID `bson:"registration_id" json:"-"`
	WorkspaceID        primitive.ObjectID `bson:"workspace_id" json:"workspaceId"`
	EnvironmentID      primitive.ObjectID `bson:"environment_id" json:"environmentId"`
	Namespace          string             `bson:"namespace" json:"namespace"`
	SessionID          primitive.ObjectID `bson:"session_id,omitempty" json:"sessionId"`
	Request            AgentCostRequest   `bson:"request" json:"request"`
	ExpiresAt          time.Time          `bson:"expires_at" json:"expiresAt"`
	PurgeAt            time.Time          `bson:"purge_at" json:"-"`
	State              string             `bson:"state" json:"-"`
	Result             *AgentCostResult   `bson:"result,omitempty" json:"-"`
	ResultHash         string             `bson:"result_hash,omitempty" json:"-"`
	LeaseReleased      bool               `bson:"lease_released" json:"-"`
	ConnectionID       primitive.ObjectID `bson:"connection_id,omitempty" json:"-"`
	ConnectionRevision int64              `bson:"connection_revision" json:"-"`
}
type AgentCostResult struct {
	StatusCode int             `bson:"status_code" json:"statusCode"`
	Body       json.RawMessage `bson:"body,omitempty" json:"body,omitempty"`
	ErrorCode  string          `bson:"error_code,omitempty" json:"errorCode,omitempty"`
}
type AgentCostPollResponse struct {
	Task *AgentCostTask `json:"task"`
}
