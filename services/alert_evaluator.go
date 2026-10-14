package services

import (
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

// Compatibility constructors never scan, evaluate, persist or deliver legacy alerts.
type AlertEvaluator struct{}

func NewAlertEvaluator(time.Duration) *AlertEvaluator             { return &AlertEvaluator{} }
func GetAlertEvaluator() *AlertEvaluator                          { return &AlertEvaluator{} }
func (*AlertEvaluator) Start()                                    {}
func (*AlertEvaluator) Stop()                                     {}
func (*AlertEvaluator) EvaluateWorkflowEvent(*models.WorkflowRun) {}
func (*AlertEvaluator) EvaluateClusterStatusChange(primitive.ObjectID, string, models.ClusterStatus, models.ClusterStatus) {
}
