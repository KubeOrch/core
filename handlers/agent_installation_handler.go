package handlers

import (
	"errors"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"gopkg.in/yaml.v3"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

type agentInstallationRequest struct {
	Endpoint              string   `json:"endpoint"`
	ReleaseName           string   `json:"releaseName"`
	InstallationNamespace string   `json:"installationNamespace"`
	ImageRepository       string   `json:"imageRepository"`
	ImageDigest           string   `json:"imageDigest"`
	TLSSecretName         string   `json:"tlsSecretName"`
	EnrollmentSecretName  string   `json:"enrollmentSecretName"`
	ControlPlaneCIDRs     []string `json:"controlPlaneCIDRs"`
	ControlPlanePort      int      `json:"controlPlanePort"`
	KubeAPICIDRs          []string `json:"kubeAPICIDRs"`
	KubeAPIPort           int      `json:"kubeAPIPort"`
}

var imageRepoPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9./:_-]*$`)
var imageDigestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func validAgentCIDRs(items []string) bool {
	if len(items) == 0 || len(items) > 32 {
		return false
	}
	for _, s := range items {
		_, _, err := net.ParseCIDR(s)
		if err != nil {
			return false
		}
	}
	return true
}

// InstallationPreview returns public configuration only. Credentials must be
// provisioned in existing Kubernetes Secrets outside Helm's release history.
func (h *AgentRegistrationHandler) InstallationPreview(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	w, err := primitive.ObjectIDFromHex(c.Param("workspaceId"))
	a, ok := middleware.WorkspaceAuthorizationFromContext(c.Request.Context())
	if err != nil || !ok || a.WorkspaceID() != w {
		writeAgentProblem(c, 404, "not_found", "Not found")
		return
	}
	if !a.Role().CanManageMembers() {
		writeAgentProblem(c, 403, "forbidden", "Owner or admin role required")
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("registrationId"))
	if err != nil {
		writeAgentProblem(c, 404, "not_found", "Not found")
		return
	}
	r, err := h.Service.GetScopedContext(c.Request.Context(), w, id)
	if err != nil {
		if err == services.ErrAgentPersistence {
			writeAgentProblem(c, 500, "internal_error", "Agent persistence unavailable")
		} else {
			writeAgentProblem(c, 404, "not_found", "Not found")
		}
		return
	}
	if r.Status == models.AgentRevoked || !services.ValidAgentNamespace(r.Namespace) || r.EnvironmentID == primitive.NilObjectID || len(r.Resources) == 0 {
		writeAgentProblem(c, 400, "explicit_grants_required", "Create a registration with an explicit environment, namespace and resource selection")
		return
	}
	observeAllowed := false
	for _, capability := range r.Capabilities {
		if capability == "observe" {
			observeAllowed = true
		}
	}
	if !observeAllowed {
		writeAgentProblem(c, 400, "observe_capability_required", "Installation preview requires the persisted observe capability")
		return
	}
	for _, resource := range r.Resources {
		if resource.Resource == "secrets" {
			writeAgentProblem(c, 400, "secret_read_denied", "Installation never grants Secret read")
			return
		}
	}
	var req agentInstallationRequest
	if err = decodeAgent(c, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeAgentProblem(c, 413, "request_too_large", "Request too large")
			return
		}
		writeAgentProblem(c, 400, "invalid_request", "Invalid installation request")
		return
	}
	u, err := url.Parse(req.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(req.Endpoint, " \n\r\t") || !services.ValidAgentNamespace(req.ReleaseName) || len(req.ReleaseName) > 53 || !services.ValidAgentNamespace(req.InstallationNamespace) || !services.ValidAgentNamespace(req.TLSSecretName) || (req.EnrollmentSecretName != "" && !services.ValidAgentNamespace(req.EnrollmentSecretName)) || !imageRepoPattern.MatchString(req.ImageRepository) || !imageDigestPattern.MatchString(req.ImageDigest) || !validAgentCIDRs(req.ControlPlaneCIDRs) || !validAgentCIDRs(req.KubeAPICIDRs) || req.ControlPlanePort < 1 || req.ControlPlanePort > 65535 || req.KubeAPIPort < 1 || req.KubeAPIPort > 65535 {
		writeAgentProblem(c, 400, "invalid_installation", "Valid image digest, HTTPS endpoint, names and explicit destination CIDRs/ports required")
		return
	}
	name := req.ReleaseName + "-agent"
	rules := []map[string]any{}
	for _, resource := range r.Resources {
		rules = append(rules, map[string]any{"apiGroups": []string{resource.Group}, "resources": []string{resource.Resource}, "verbs": []string{"get", "list", "watch"}})
	}
	eventsEnabled, logsEnabled, podsGranted := false, false, false
	for _, capability := range r.Capabilities {
		if capability == models.AgentEventsCapability {
			eventsEnabled = true
		}
		if capability == models.AgentLogsCapability {
			logsEnabled = true
		}
	}
	for _, resource := range r.Resources {
		if resource.Group == "" && resource.Version == "v1" && resource.Resource == "pods" {
			podsGranted = true
		}
	}
	if logsEnabled && podsGranted {
		rules = append(rules, map[string]any{"apiGroups": []string{""}, "resources": []string{"pods/log"}, "verbs": []string{"get"}})
	}
	role := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": map[string]any{"name": name, "namespace": r.Namespace}, "rules": rules}
	binding := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": map[string]any{"name": name, "namespace": r.Namespace}, "roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name}, "subjects": []any{map[string]any{"kind": "ServiceAccount", "name": name, "namespace": req.InstallationNamespace}}}
	roleBytes, _ := yaml.Marshal(role)
	bindingBytes, _ := yaml.Marshal(binding)
	values := map[string]any{"image": map[string]any{"repository": req.ImageRepository, "digest": req.ImageDigest}, "endpoint": req.Endpoint, "registrationId": r.ID.Hex(), "tls": map[string]any{"existingSecret": req.TLSSecretName}, "enrollment": map[string]any{"existingSecret": req.EnrollmentSecretName}, "observe": map[string]any{"enabled": true, "namespace": r.Namespace, "resources": r.Resources}, "networkPolicy": map[string]any{"enabled": true, "controlPlaneCIDRs": req.ControlPlaneCIDRs, "controlPlanePort": req.ControlPlanePort, "kubeAPICIDRs": req.KubeAPICIDRs, "kubeAPIPort": req.KubeAPIPort}}
	values["events"] = map[string]any{"enabled": eventsEnabled}
	rolloutsEnabled := false
	for _, capability := range r.Capabilities {
		if capability == models.AgentRolloutCapability {
			rolloutsEnabled = true
		}
	}
	values["rollouts"] = map[string]any{"enabled": rolloutsEnabled}
	values["logs"] = map[string]any{"enabled": logsEnabled && podsGranted, "dataPolicy": "kubeorch.workload-log.v1"}
	c.JSON(200, gin.H{"helmValues": values, "rbacYaml": string(roleBytes) + "---\n" + string(bindingBytes), "command": "helm upgrade --install " + req.ReleaseName + " ./charts/kubeorch-agent --namespace " + req.InstallationNamespace + " --create-namespace --values install-values.json --wait --timeout 5m", "certificateIdentity": "spiffe://kubeorch/agent/" + id.Hex(), "secretInstructions": "Provision TLS and optional enrollment files in the named Secrets in the installation namespace before running Helm. Save helmValues as install-values.json in your Agent checkout. Never place credential values in Helm values."})
}
