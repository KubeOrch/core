package models

import (
	"errors"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

const WorkspaceUsageProfile = "kubeorch.metadata-admission.v1"
const WorkspaceUsageMaxReservations = 4096
const WorkspaceUsageMaxBytes = 2 * 1024 * 1024

var ErrWorkspaceQuotaUnavailable = errors.New("workspace admission unavailable")
var ErrWorkspaceQuotaConflict = errors.New("workspace admission payload changed")

type WorkspaceQuotaExceeded struct {
	Family string
	Limit  int64
}

func (e *WorkspaceQuotaExceeded) Error() string {
	return "workspace metadata admission capacity reached"
}

type WorkspaceQuotaLimits map[string]int64

func DefaultWorkspaceQuotaLimits() WorkspaceQuotaLimits {
	return WorkspaceQuotaLimits{"members": 128, "environments": 32, "applications": 128, "api_tokens": 128, "agent_registrations": 32, "integrations": 32, "artifacts": 512, "releases": 512, "plans": 512, "build_jobs": 128, "import_jobs": 128, "build_publications": 128, "desired_revisions": 128, "inbox_recipients": 128}
}

type WorkspaceQuotaFamily struct {
	Family    string `json:"family"`
	Limit     int64  `json:"limit"`
	Committed int64  `json:"committed"`
	Pending   int64  `json:"pending"`
	Remaining int64  `json:"remaining"`
	OverLimit bool   `json:"overLimit"`
}
type WorkspaceUsageResponse struct {
	SchemaVersion string                 `json:"schemaVersion"`
	WorkspaceID   primitive.ObjectID     `json:"workspaceId"`
	Profile       string                 `json:"profile"`
	ProfileHash   string                 `json:"profileHash"`
	Revision      int64                  `json:"revision"`
	CapturedAt    time.Time              `json:"capturedAt"`
	ActivatedAt   time.Time              `json:"activatedAt"`
	Families      []WorkspaceQuotaFamily `json:"families"`
	Boundaries    []string               `json:"boundaries"`
}
