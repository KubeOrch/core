package services

import (
	"encoding/json"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/KubeOrch/core/models"
	"k8s.io/apimachinery/pkg/util/validation"
)

type workflowField func(any) bool

func wfString(value any) bool {
	s, ok := value.(string)
	return ok && utf8.ValidString(s) && len(s) <= 8192 && !strings.ContainsRune(s, '\x00')
}
func wfBool(value any) bool { _, ok := value.(bool); return ok }
func wfNumber(value any) bool {
	n, ok := value.(float64)
	return ok && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 && n <= math.MaxInt32 && math.Trunc(n) == n
}
func wfNumberOrString(value any) bool { return wfNumber(value) || wfString(value) }
func wfMap(value any) bool {
	m, ok := value.(map[string]any)
	if !ok || len(m) > 128 {
		return false
	}
	for k, v := range m {
		if k == "" || len(k) > 253 || !wfString(k) || !wfString(v) {
			return false
		}
	}
	return true
}
func wfObject(fields map[string]workflowField) workflowField {
	return func(value any) bool {
		m, ok := value.(map[string]any)
		if !ok || len(m) > len(fields) {
			return false
		}
		for k, v := range m {
			f, ok := fields[k]
			if !ok || !f(v) {
				return false
			}
		}
		return true
	}
}
func wfArray(f workflowField) workflowField {
	return func(value any) bool {
		items, ok := value.([]any)
		if !ok || len(items) > 128 {
			return false
		}
		for _, v := range items {
			if !f(v) {
				return false
			}
		}
		return true
	}
}
func wfFields(keys string, f workflowField, into map[string]workflowField) {
	for _, key := range strings.Fields(keys) {
		into[key] = f
	}
}
func workflowNodeSchema(kind string) map[string]workflowField {
	f := map[string]workflowField{}
	wfFields("id name namespace templateId type", wfString, f)
	f["hasValidationError"] = wfBool
	resources := wfObject(map[string]workflowField{"limits": wfObject(map[string]workflowField{"cpu": wfString, "memory": wfString}), "requests": wfObject(map[string]workflowField{"cpu": wfString, "memory": wfString})})
	keyEntries := wfArray(wfObject(map[string]workflowField{"id": wfString, "name": wfString}))
	mounts := wfArray(wfObject(map[string]workflowField{"type": wfString, "name": wfString, "mountPath": wfString, "nodeId": wfString}))
	workload := func() {
		f["resources"], f["envKeys"], f["volumeMounts"] = resources, keyEntries, mounts
		f["image"] = wfString
	}
	switch kind {
	case "deployment":
		workload()
		wfFields("replicas port", wfNumber, f)
		f["labels"] = wfMap
		f["parameters"] = wfObject(map[string]workflowField{"image": wfString, "replicas": wfNumber, "port": wfNumber})
	case "statefulset":
		workload()
		wfFields("replicas port", wfNumber, f)
		wfFields("serviceName", wfString, f)
		f["labels"] = wfMap
		f["volumeClaimTemplates"] = wfArray(wfObject(map[string]workflowField{"id": wfString, "name": wfString, "storageClassName": wfString, "accessModes": wfArray(wfString), "storage": wfString}))
	case "service":
		wfFields("serviceType targetApp sessionAffinity", wfString, f)
		wfFields("port targetPort", wfNumber, f)
		wfFields("labels annotations selector", wfMap, f)
		f["ports"] = wfArray(wfObject(map[string]workflowField{"name": wfString, "protocol": wfString, "port": wfNumber, "targetPort": wfNumber, "nodePort": wfNumber}))
	case "ingress":
		wfFields("host ingressClassName tlsSecretName", wfString, f)
		f["tlsEnabled"] = wfBool
		f["tlsHosts"] = wfArray(wfString)
		f["annotations"] = wfMap
		f["paths"] = wfArray(wfObject(map[string]workflowField{"id": wfString, "path": wfString, "pathType": wfString, "serviceName": wfString, "servicePort": wfNumber, "_linkedService": wfString}))
	case "configmap":
		f["data"] = wfMap
		f["mountPath"] = wfString
	case "secret":
		wfFields("secretType mountPath", wfString, f)
		f["keys"] = keyEntries
	case "persistentvolumeclaim":
		wfFields("storageClassName storage volumeMode", wfString, f)
		f["accessModes"] = wfArray(wfString)
	case "job", "cronjob":
		workload()
		f["command"], f["args"] = wfArray(wfString), wfArray(wfString)
		wfFields("backoffLimit", wfNumber, f)
		f["restartPolicy"] = wfString
		if kind == "job" {
			wfFields("completions parallelism activeDeadlineSeconds ttlSecondsAfterFinished", wfNumber, f)
		} else {
			wfFields("schedule concurrencyPolicy", wfString, f)
			f["suspend"] = wfBool
			wfFields("successfulJobsHistoryLimit failedJobsHistoryLimit", wfNumber, f)
		}
	case "daemonset":
		workload()
		f["port"] = wfNumber
		f["updateStrategy"] = wfString
		f["maxUnavailable"] = wfNumberOrString
		f["nodeSelector"] = wfMap
		wfFields("hostNetwork hostPID", wfBool, f)
		f["tolerations"] = wfArray(wfObject(map[string]workflowField{"key": wfString, "operator": wfString, "value": wfString, "effect": wfString, "tolerationSeconds": wfNumber}))
	case "hpa":
		wfFields("scaleTargetKind scaleTargetName", wfString, f)
		wfFields("minReplicas maxReplicas targetCPUUtilization targetMemoryUtilization scaleDownStabilization scaleUpStabilization", wfNumber, f)
	case "networkpolicy":
		f["podSelector"] = wfMap
		f["policyTypes"] = wfArray(wfString)
		peer := wfObject(map[string]workflowField{"id": wfString, "type": wfString, "podSelector": wfMap, "namespaceSelector": wfMap, "ipBlock": wfObject(map[string]workflowField{"cidr": wfString, "except": wfArray(wfString)}), "_linkedWorkload": wfString})
		port := wfObject(map[string]workflowField{"id": wfString, "protocol": wfString, "port": wfNumberOrString})
		rule := wfArray(wfObject(map[string]workflowField{"id": wfString, "from": wfArray(peer), "to": wfArray(peer), "ports": wfArray(port)}))
		f["ingressRules"], f["egressRules"] = rule, rule
	default:
		return nil
	}
	return f
}

var workflowRuntimeFields = map[string]bool{"_status": true, "_secretCreated": true, "_linkedConfigMaps": true, "_linkedSecrets": true, "_linkedPVCs": true, "_linkedDeployment": true, "_linkedTarget": true, "_linkedWorkloads": true}

// NormalizeWorkspaceWorkflowGraph validates a positive saved-intent schema.
// Known presentation caches are stripped; unknown authored fields are rejected,
// never silently discarded. It cannot infer or change a namespace.
func NormalizeWorkspaceWorkflowGraph(nodes []models.WorkflowNode, edges []models.WorkflowEdge, namespace string) ([]models.WorkflowNode, []models.WorkflowEdge, error) {
	if len(validation.IsDNS1123Label(namespace)) != 0 || len(nodes) > 128 || len(edges) > 256 {
		return nil, nil, ErrWorkflowInvalid
	}
	raw, err := json.Marshal(nodes)
	if err != nil {
		return nil, nil, ErrWorkflowInvalid
	}
	var clean []models.WorkflowNode
	if json.Unmarshal(raw, &clean) != nil {
		return nil, nil, ErrWorkflowInvalid
	}
	if clean == nil {
		clean = []models.WorkflowNode{}
	}
	if edges == nil {
		edges = []models.WorkflowEdge{}
	}
	ids := map[string]bool{}
	for i := range clean {
		n := &clean[i]
		if n.ID == "" || len(n.ID) > 128 || !wfString(n.ID) || ids[n.ID] || math.IsNaN(n.Position.X) || math.IsNaN(n.Position.Y) || math.IsInf(n.Position.X, 0) || math.IsInf(n.Position.Y, 0) || math.Abs(n.Position.X) > 1e7 || math.Abs(n.Position.Y) > 1e7 {
			return nil, nil, ErrWorkflowInvalid
		}
		ids[n.ID] = true
		schema := workflowNodeSchema(n.Type)
		if schema == nil || n.Data == nil || n.Data["namespace"] != namespace {
			return nil, nil, ErrWorkflowInvalid
		}
		for k, v := range n.Data {
			if workflowRuntimeFields[k] {
				delete(n.Data, k)
				continue
			}
			field, ok := schema[k]
			if !ok || !field(v) {
				return nil, nil, ErrWorkflowInvalid
			}
		}
		// Linked child caches are presentation state too, including nested ingress
		// paths and NetworkPolicy peers. They are never persisted as authority.
		stripWorkflowNestedLinks(n.Type, n.Data)
	}
	edgeIDs := map[string]bool{}
	for _, e := range edges {
		if e.ID == "" || len(e.ID) > 128 || !wfString(e.ID) || edgeIDs[e.ID] || !ids[e.Source] || !ids[e.Target] || len(e.SourceHandle) > 128 || len(e.TargetHandle) > 128 || !wfString(e.SourceHandle) || !wfString(e.TargetHandle) || (e.Type != "" && e.Type != "default" && e.Type != "smoothstep" && e.Type != "step" && e.Type != "straight" && e.Type != "bezier") {
			return nil, nil, ErrWorkflowInvalid
		}
		edgeIDs[e.ID] = true
	}
	return clean, append([]models.WorkflowEdge{}, edges...), nil
}
func stripWorkflowNestedLinks(kind string, data map[string]any) {
	if kind == "ingress" {
		paths, _ := data["paths"].([]any)
		for _, value := range paths {
			if path, ok := value.(map[string]any); ok {
				delete(path, "_linkedService")
			}
		}
	}
	if kind == "networkpolicy" {
		for _, field := range []string{"ingressRules", "egressRules"} {
			rules, _ := data[field].([]any)
			for _, value := range rules {
				rule, _ := value.(map[string]any)
				for _, side := range []string{"from", "to"} {
					peers, _ := rule[side].([]any)
					for _, value := range peers {
						if peer, ok := value.(map[string]any); ok {
							delete(peer, "_linkedWorkload")
						}
					}
				}
			}
		}
	}
}
