// Package intentcheck runs a deterministic offline pass over saved application
// intent and the manifests generated from it. It holds no Kubernetes client and
// makes no network call, so the same input always produces the same ordered
// findings, including for clusters Core has never contacted.
package intentcheck

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/distribution/reference"
)

// Severity ranks how much attention a finding deserves. Severity never gates
// export; a finding is reported, not enforced.
type Severity string

const (
	SeverityHigh   Severity = "high"
	SeverityMedium Severity = "medium"
	SeverityLow    Severity = "low"
)

// Finding codes are the stable identifiers of the check pass. Their spelling
// never changes, so clients and tests can match on them.
const (
	// CodeImageTagMutable reports a container image that is not pinned to a
	// digest. The workspace import analyzer uses the same code for the same test.
	CodeImageTagMutable = "IMAGE_TAG_MUTABLE"
	// CodePrivilegedContainer reports a container that sets privileged: true.
	CodePrivilegedContainer = "PRIVILEGED_CONTAINER"
	// CodeAddedCapabilities reports a container that adds Linux capabilities.
	CodeAddedCapabilities = "CAPABILITIES_ADDED"
	// CodeHostNetworkEnabled reports a pod that runs in the host network namespace.
	CodeHostNetworkEnabled = "HOST_NETWORK_ENABLED"
	// CodeHostPIDEnabled reports a pod that shares the host PID namespace.
	CodeHostPIDEnabled = "HOST_PID_ENABLED"
	// CodeHostPathVolume reports a pod that mounts a host path.
	CodeHostPathVolume = "HOSTPATH_VOLUME"
	// CodeMissingResourceRequests reports a container with no CPU or memory requests.
	CodeMissingResourceRequests = "MISSING_RESOURCE_REQUESTS"
	// CodePublicServiceExposure reports a LoadBalancer or NodePort Service with no
	// loadBalancerSourceRanges.
	CodePublicServiceExposure = "PUBLIC_SERVICE_EXPOSURE"
	// CodeIngressWithoutTLS reports an Ingress with no TLS entry.
	CodeIngressWithoutTLS = "INGRESS_WITHOUT_TLS"
	// CodePlaintextCredentialEnv reports a credential-shaped environment variable
	// that carries an inline plaintext value.
	CodePlaintextCredentialEnv = "PLAINTEXT_CREDENTIAL_ENV"
	// CodeDefaultNamespace reports a workload generated in the default namespace.
	CodeDefaultNamespace = "DEFAULT_NAMESPACE"
)

// Node is one saved managed node with the manifests generated from it. NodeID
// and ComponentLabel attribute findings back to the canvas node.
type Node struct {
	ID             string
	Type           string
	ComponentLabel string
	Manifests      []map[string]any
}

// Finding reports one risky configuration in generated intent. FieldPath is a
// dotted path from the manifest root, for example
// spec.template.spec.containers[0].image.
type Finding struct {
	Code           string   `json:"code"`
	Severity       Severity `json:"severity"`
	NodeID         string   `json:"nodeId"`
	ComponentLabel string   `json:"componentLabel"`
	FieldPath      string   `json:"fieldPath"`
	Message        string   `json:"message"`
}

// workloadPodSpecPaths locates the pod spec of each supported workload kind.
var workloadPodSpecPaths = map[string][]string{
	"Deployment":  {"spec", "template", "spec"},
	"StatefulSet": {"spec", "template", "spec"},
	"DaemonSet":   {"spec", "template", "spec"},
	"Job":         {"spec", "template", "spec"},
	"CronJob":     {"spec", "jobTemplate", "spec", "template", "spec"},
}

// credentialNamePattern matches environment variable names that look like a
// credential. Matching is case-insensitive because the name is upper-cased first.
var credentialNamePattern = regexp.MustCompile(`(?:^|[^A-Z0-9])(?:PASSWORD|PASSWD|TOKEN|SECRET|KEY|APIKEY|CREDENTIALS?)(?:$|[^A-Z0-9])`)

// Check returns every finding for the given nodes, ordered by node ID, code and
// field path, so equal input always yields an equal result.
func Check(nodes []Node) []Finding {
	findings := []Finding{}
	for _, node := range nodes {
		for _, manifest := range node.Manifests {
			pass := &checker{node: node}
			pass.manifest(manifest)
			findings = append(findings, pass.findings...)
		}
	}
	sort.SliceStable(findings, func(i, j int) bool {
		left, right := findings[i], findings[j]
		if left.NodeID != right.NodeID {
			return left.NodeID < right.NodeID
		}
		if left.Code != right.Code {
			return left.Code < right.Code
		}
		return left.FieldPath < right.FieldPath
	})
	return findings
}

// checker collects the findings of one node manifest.
type checker struct {
	node     Node
	findings []Finding
}

func (c *checker) add(code string, severity Severity, fieldPath, message string) {
	c.findings = append(c.findings, Finding{Code: code, Severity: severity, NodeID: c.node.ID, ComponentLabel: c.node.ComponentLabel, FieldPath: fieldPath, Message: message})
}

func (c *checker) manifest(manifest map[string]any) {
	kind, _ := manifest["kind"].(string)
	if path, workload := workloadPodSpecPaths[kind]; workload {
		c.namespace(manifest)
		pod, ok := nestedObject(manifest, path...)
		if !ok {
			return
		}
		c.podSpec(strings.Join(path, "."), pod)
		return
	}
	switch kind {
	case "Service":
		c.service(manifest)
	case "Ingress":
		c.ingress(manifest)
	}
}

func (c *checker) namespace(manifest map[string]any) {
	namespace, _ := nestedString(manifest, "metadata", "namespace")
	if namespace != "" && namespace != "default" {
		return
	}
	c.add(CodeDefaultNamespace, SeverityLow, "metadata.namespace", "Workload is generated in the default namespace; set Namespace on the node to place it in a dedicated namespace.")
}

func (c *checker) podSpec(prefix string, pod map[string]any) {
	if hostNetwork, ok := pod["hostNetwork"].(bool); ok && hostNetwork {
		c.add(CodeHostNetworkEnabled, SeverityHigh, prefix+".hostNetwork", "Pod runs in the host network namespace, so it can reach node-local services and bind host ports.")
	}
	if hostPID, ok := pod["hostPID"].(bool); ok && hostPID {
		c.add(CodeHostPIDEnabled, SeverityHigh, prefix+".hostPID", "Pod shares the host PID namespace, so it can see and signal node processes.")
	}
	for i, volume := range sliceOfObjects(pod["volumes"]) {
		if _, mounted := volume["hostPath"]; !mounted {
			continue
		}
		path, _ := nestedString(volume, "hostPath", "path")
		c.add(CodeHostPathVolume, SeverityHigh, fmt.Sprintf("%s.volumes[%d].hostPath.path", prefix, i), fmt.Sprintf("Pod mounts the host path %q, which exposes node files to the container.", path))
	}
	for _, field := range []string{"containers", "initContainers"} {
		for i, container := range sliceOfObjects(pod[field]) {
			c.container(prefix+"."+field, i, container)
		}
	}
}

func (c *checker) container(base string, index int, container map[string]any) {
	name, _ := container["name"].(string)
	path := fmt.Sprintf("%s[%d]", base, index)
	if image, ok := container["image"].(string); ok && image != "" && !pinnedImage(image) {
		c.add(CodeImageTagMutable, SeverityMedium, path+".image", fmt.Sprintf("Container %q uses image %q, which is not pinned to a digest, so the deployed content can change under the same reference.", name, image))
	}
	securityContext, _ := container["securityContext"].(map[string]any)
	if privileged, ok := securityContext["privileged"].(bool); ok && privileged {
		c.add(CodePrivilegedContainer, SeverityHigh, path+".securityContext.privileged", fmt.Sprintf("Container %q runs privileged, which grants full access to the node.", name))
	}
	if capabilities, ok := securityContext["capabilities"].(map[string]any); ok {
		if added, ok := capabilities["add"].([]any); ok && len(added) > 0 {
			c.add(CodeAddedCapabilities, SeverityHigh, path+".securityContext.capabilities.add", fmt.Sprintf("Container %q adds Linux capabilities beyond the default set.", name))
		}
	}
	if !hasResourceRequests(container) {
		c.add(CodeMissingResourceRequests, SeverityLow, path+".resources.requests", fmt.Sprintf("Container %q sets no CPU or memory requests, so the pod has no scheduling guarantee.", name))
	}
	for i, env := range sliceOfObjects(container["env"]) {
		envName, _ := env["name"].(string)
		value, _ := env["value"].(string)
		if value == "" || !credentialNamePattern.MatchString(strings.ToUpper(envName)) {
			continue
		}
		c.add(CodePlaintextCredentialEnv, SeverityHigh, fmt.Sprintf("%s.env[%d].value", path, i), fmt.Sprintf("Environment variable %q looks like a credential and carries a plaintext value, which is written into exported YAML.", envName))
	}
}

func (c *checker) service(manifest map[string]any) {
	spec, ok := manifest["spec"].(map[string]any)
	if !ok {
		return
	}
	serviceType, _ := spec["type"].(string)
	if serviceType != "LoadBalancer" && serviceType != "NodePort" {
		return
	}
	if ranges, ok := spec["loadBalancerSourceRanges"].([]any); ok && len(ranges) > 0 {
		return
	}
	c.add(CodePublicServiceExposure, SeverityMedium, "spec.type", fmt.Sprintf("Service type %s accepts traffic from every source because loadBalancerSourceRanges is not set.", serviceType))
}

func (c *checker) ingress(manifest map[string]any) {
	spec, ok := manifest["spec"].(map[string]any)
	if !ok {
		return
	}
	if tls, ok := spec["tls"].([]any); ok && len(tls) > 0 {
		return
	}
	c.add(CodeIngressWithoutTLS, SeverityMedium, "spec.tls", "Ingress has no TLS entry, so its hosts are served over plaintext HTTP.")
}

// pinnedImage reports whether an image reference carries a digest. References
// this pass cannot parse are not judged here; export validation owns those.
func pinnedImage(image string) bool {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return true
	}
	_, digested := named.(reference.Digested)
	return digested
}

func hasResourceRequests(container map[string]any) bool {
	resources, ok := container["resources"].(map[string]any)
	if !ok {
		return false
	}
	requests, ok := resources["requests"].(map[string]any)
	if !ok {
		return false
	}
	for _, key := range []string{"cpu", "memory"} {
		if value, present := requests[key]; present && value != nil && value != "" {
			return true
		}
	}
	return false
}

func nestedObject(root map[string]any, path ...string) (map[string]any, bool) {
	current := root
	for _, key := range path {
		next, ok := current[key].(map[string]any)
		if !ok {
			return nil, false
		}
		current = next
	}
	return current, true
}

func nestedString(root map[string]any, path ...string) (string, bool) {
	parent, ok := nestedObject(root, path[:len(path)-1]...)
	if !ok {
		return "", false
	}
	value, ok := parent[path[len(path)-1]].(string)
	return value, ok
}

func sliceOfObjects(value any) []map[string]any {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	objects := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if object, ok := item.(map[string]any); ok {
			objects = append(objects, object)
		}
	}
	return objects
}
