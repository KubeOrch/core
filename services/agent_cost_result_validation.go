package services

import (
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"math"
	"strings"
	"time"
)

// Repeat the positive response schema at Core's persistence boundary. A broken
// or malicious Agent cannot persist arbitrary provider headers/config/metadata.
func validAgentCostBody(task models.AgentCostTask, body json.RawMessage) bool {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	if task.Request.Operation == "installInfo" {
		var version string
		return len(envelope) == 1 && json.Unmarshal(envelope["version"], &version) == nil && len(version) <= 80 && !strings.ContainsAny(version, "\r\n")
	}
	for key := range envelope {
		if key != "data" && key != "currency" && key != "code" {
			return false
		}
	}
	if raw, ok := envelope["code"]; ok {
		var code int
		if json.Unmarshal(raw, &code) != nil || code != 200 {
			return false
		}
	}
	if raw, ok := envelope["currency"]; ok {
		var currency string
		if json.Unmarshal(raw, &currency) != nil || !validCostCurrency(currency) {
			return false
		}
	}
	var sets []map[string]map[string]json.RawMessage
	if json.Unmarshal(envelope["data"], &sets) != nil || sets == nil || len(sets) > 1000 {
		return false
	}
	count := 0
	for _, set := range sets {
		for name, allocation := range set {
			count++
			if count > 1000 || len(name) > 128 || !strings.HasPrefix(name, "allocation-") {
				return false
			}
			var properties struct {
				Namespace string            `json:"namespace"`
				Labels    map[string]string `json:"labels"`
			}
			var props map[string]json.RawMessage
			if json.Unmarshal(allocation["properties"], &props) != nil || len(props) != 2 || json.Unmarshal(allocation["properties"], &properties) != nil || properties.Namespace != task.Namespace {
				return false
			}
			labels := properties.Labels
			if labels["kubeorch.io/workspace-id"] != task.WorkspaceID.Hex() || labels["kubeorch.io/environment-id"] != task.EnvironmentID.Hex() {
				return false
			}
			app, err := primitive.ObjectIDFromHex(labels["kubeorch.io/application-id"])
			if err != nil || app.IsZero() {
				return false
			}
			for key, value := range labels {
				if !agentCostLabelAllowed(key) || len(value) > 253 || strings.ContainsAny(value, "\r\n") {
					return false
				}
			}
			for key, raw := range allocation {
				if key == "properties" {
					continue
				}
				if key == "end" {
					var end string
					if json.Unmarshal(raw, &end) != nil {
						return false
					}
					if _, err := time.Parse(time.RFC3339, end); err != nil {
						return false
					}
					continue
				}
				if !agentCostNumberAllowed(key) {
					return false
				}
				if string(raw) == "null" {
					continue
				}
				var number float64
				if json.Unmarshal(raw, &number) != nil || math.IsNaN(number) || math.IsInf(number, 0) {
					return false
				}
			}
		}
	}
	return true
}
func agentCostNumberAllowed(key string) bool {
	switch key {
	case "totalCost", "cost", "totalEfficiency", "efficiency", "cpuEfficiency", "ramEfficiency", "requestCost", "usageCost", "cpuCoreRequestAverage", "cpuCoreUsageAverage", "cpuCost", "cpuCostAdjustment", "ramByteRequestAverage", "ramByteUsageAverage", "ramCost", "ramCostAdjustment":
		return true
	}
	return false
}
func agentCostLabelAllowed(key string) bool {
	switch key {
	case "kubeorch.io/workspace-id", "kubeorch.io/workspace", "workspace_id", "workspace", "kubeorch.io/application-id", "kubeorch.io/application", "application", "app", "app.kubernetes.io/name", "kubeorch.io/environment-id", "kubeorch.io/environment", "environment", "env", "kubeorch.io/component", "component", "app.kubernetes.io/component", "kubeorch.io/release", "release", "app.kubernetes.io/version", "version":
		return true
	}
	return false
}
