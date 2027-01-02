package intentcheck

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pinnedDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type expected struct {
	code      string
	severity  Severity
	fieldPath string
}

func decode(t *testing.T, raw string) map[string]any {
	t.Helper()
	var manifest map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &manifest))
	return manifest
}

func TestCheckReportsEachCode(t *testing.T) {
	cases := []struct {
		name     string
		nodeType string
		manifest string
		want     []expected
	}{
		{
			name:     "clean deployment has no findings",
			nodeType: "deployment",
			manifest: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example/api@` + pinnedDigest + `",
				"resources":{"requests":{"cpu":"100m","memory":"128Mi"}}}]}}}}`,
			want: []expected{},
		},
		{
			name:     "image tag is mutable",
			nodeType: "deployment",
			manifest: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example/api:v1",
				"resources":{"requests":{"cpu":"100m"}}}]}}}}`,
			want: []expected{{CodeImageTagMutable, SeverityMedium, "spec.template.spec.containers[0].image"}},
		},
		{
			name:     "init container image is mutable",
			nodeType: "deployment",
			manifest: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example/api@` + pinnedDigest + `","resources":{"requests":{"memory":"1Gi"}}}],
				"initContainers":[{"name":"init","image":"busybox:1.36","resources":{"requests":{"memory":"64Mi"}}}]}}}}`,
			want: []expected{{CodeImageTagMutable, SeverityMedium, "spec.template.spec.initContainers[0].image"}},
		},
		{
			name:     "privileged container",
			nodeType: "daemonset",
			manifest: `{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"agent","namespace":"observability"},
				"spec":{"template":{"spec":{"containers":[{"name":"agent","image":"example/agent@` + pinnedDigest + `",
				"resources":{"requests":{"cpu":"100m"}},"securityContext":{"privileged":true}}]}}}}`,
			want: []expected{{CodePrivilegedContainer, SeverityHigh, "spec.template.spec.containers[0].securityContext.privileged"}},
		},
		{
			name:     "added capabilities",
			nodeType: "daemonset",
			manifest: `{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"agent","namespace":"observability"},
				"spec":{"template":{"spec":{"containers":[{"name":"agent","image":"example/agent@` + pinnedDigest + `",
				"resources":{"requests":{"cpu":"100m"}},"securityContext":{"capabilities":{"add":["SYS_ADMIN","NET_ADMIN"]}}}]}}}}`,
			want: []expected{{CodeAddedCapabilities, SeverityHigh, "spec.template.spec.containers[0].securityContext.capabilities.add"}},
		},
		{
			name:     "empty capability list is not reported",
			nodeType: "daemonset",
			manifest: `{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"agent","namespace":"observability"},
				"spec":{"template":{"spec":{"containers":[{"name":"agent","image":"example/agent@` + pinnedDigest + `",
				"resources":{"requests":{"cpu":"100m"}},"securityContext":{"capabilities":{"add":[]}}}]}}}}`,
			want: []expected{},
		},
		{
			name:     "host network and host pid",
			nodeType: "daemonset",
			manifest: `{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"agent","namespace":"observability"},
				"spec":{"template":{"spec":{"hostNetwork":true,"hostPID":true,
				"containers":[{"name":"agent","image":"example/agent@` + pinnedDigest + `","resources":{"requests":{"cpu":"100m"}}}]}}}}`,
			want: []expected{
				{CodeHostNetworkEnabled, SeverityHigh, "spec.template.spec.hostNetwork"},
				{CodeHostPIDEnabled, SeverityHigh, "spec.template.spec.hostPID"},
			},
		},
		{
			name:     "host path volume",
			nodeType: "daemonset",
			manifest: `{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"agent","namespace":"observability"},
				"spec":{"template":{"spec":{"containers":[{"name":"agent","image":"example/agent@` + pinnedDigest + `","resources":{"requests":{"cpu":"100m"}}}],
				"volumes":[{"name":"docker","hostPath":{"path":"/var/run/docker.sock"}}]}}}}`,
			want: []expected{{CodeHostPathVolume, SeverityHigh, "spec.template.spec.volumes[0].hostPath.path"}},
		},
		{
			name:     "missing resource requests",
			nodeType: "deployment",
			manifest: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example/api@` + pinnedDigest + `"}]}}}}`,
			want: []expected{{CodeMissingResourceRequests, SeverityLow, "spec.template.spec.containers[0].resources.requests"}},
		},
		{
			name:     "limits without requests are still reported",
			nodeType: "deployment",
			manifest: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example/api@` + pinnedDigest + `",
				"resources":{"limits":{"cpu":"1"}}}]}}}}`,
			want: []expected{{CodeMissingResourceRequests, SeverityLow, "spec.template.spec.containers[0].resources.requests"}},
		},
		{
			name:     "load balancer without source ranges",
			nodeType: "service",
			manifest: `{"apiVersion":"v1","kind":"Service","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"type":"LoadBalancer","ports":[{"port":80}]}}`,
			want: []expected{{CodePublicServiceExposure, SeverityMedium, "spec.type"}},
		},
		{
			name:     "load balancer with source ranges",
			nodeType: "service",
			manifest: `{"apiVersion":"v1","kind":"Service","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"type":"LoadBalancer","loadBalancerSourceRanges":["10.0.0.0/8"],"ports":[{"port":80}]}}`,
			want: []expected{},
		},
		{
			name:     "node port is public",
			nodeType: "service",
			manifest: `{"apiVersion":"v1","kind":"Service","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"type":"NodePort","ports":[{"port":80}]}}`,
			want: []expected{{CodePublicServiceExposure, SeverityMedium, "spec.type"}},
		},
		{
			name:     "cluster ip service is not public",
			nodeType: "service",
			manifest: `{"apiVersion":"v1","kind":"Service","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"type":"ClusterIP","ports":[{"port":80}]}}`,
			want: []expected{},
		},
		{
			name:     "ingress without tls",
			nodeType: "ingress",
			manifest: `{"apiVersion":"networking.k8s.io/v1","kind":"Ingress","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"rules":[{"host":"api.example.com"}]}}`,
			want: []expected{{CodeIngressWithoutTLS, SeverityMedium, "spec.tls"}},
		},
		{
			name:     "ingress with tls",
			nodeType: "ingress",
			manifest: `{"apiVersion":"networking.k8s.io/v1","kind":"Ingress","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"tls":[{"hosts":["api.example.com"]}],"rules":[{"host":"api.example.com"}]}}`,
			want: []expected{},
		},
		{
			name:     "plaintext credential environment variable",
			nodeType: "deployment",
			manifest: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example/api@` + pinnedDigest + `",
				"resources":{"requests":{"cpu":"100m"}},
				"env":[{"name":"LOG_LEVEL","value":"debug"},{"name":"DATABASE_PASSWORD","value":"hunter2"}]}]}}}}`,
			want: []expected{{CodePlaintextCredentialEnv, SeverityHigh, "spec.template.spec.containers[0].env[1].value"}},
		},
		{
			name:     "credential from a secret reference is not plaintext",
			nodeType: "deployment",
			manifest: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example/api@` + pinnedDigest + `",
				"resources":{"requests":{"cpu":"100m"}},
				"env":[{"name":"DATABASE_PASSWORD","valueFrom":{"secretKeyRef":{"name":"db","key":"password"}}}]}]}}}}`,
			want: []expected{},
		},
		{
			name:     "empty credential value is not plaintext",
			nodeType: "deployment",
			manifest: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"checkout"},
				"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example/api@` + pinnedDigest + `",
				"resources":{"requests":{"cpu":"100m"}},"env":[{"name":"API_TOKEN","value":""}]}]}}}}`,
			want: []expected{},
		},
		{
			name:     "missing namespace is the default namespace",
			nodeType: "deployment",
			manifest: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api"},
				"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example/api@` + pinnedDigest + `","resources":{"requests":{"cpu":"100m"}}}]}}}}`,
			want: []expected{{CodeDefaultNamespace, SeverityLow, "metadata.namespace"}},
		},
		{
			name:     "explicit default namespace is reported",
			nodeType: "deployment",
			manifest: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"default"},
				"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example/api@` + pinnedDigest + `","resources":{"requests":{"cpu":"100m"}}}]}}}}`,
			want: []expected{{CodeDefaultNamespace, SeverityLow, "metadata.namespace"}},
		},
		{
			name:     "cron job pod spec path",
			nodeType: "cronjob",
			manifest: `{"apiVersion":"batch/v1","kind":"CronJob","metadata":{"name":"batch","namespace":"jobs"},
				"spec":{"schedule":"0 * * * *","jobTemplate":{"spec":{"template":{"spec":{"containers":[
				{"name":"batch","image":"busybox:1.36","resources":{"requests":{"memory":"64Mi"}}}]}}}}}}`,
			want: []expected{{CodeImageTagMutable, SeverityMedium, "spec.jobTemplate.spec.template.spec.containers[0].image"}},
		},
		{
			name:     "config map has no pod spec checks",
			nodeType: "configmap",
			manifest: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"settings"},"data":{"logLevel":"debug"}}`,
			want:     []expected{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Check([]Node{{ID: "node", Type: tc.nodeType, ComponentLabel: "node", Manifests: []map[string]any{decode(t, tc.manifest)}}})
			require.Len(t, findings, len(tc.want))
			for i, want := range tc.want {
				assert.Equal(t, want.code, findings[i].Code)
				assert.Equal(t, want.severity, findings[i].Severity)
				assert.Equal(t, want.fieldPath, findings[i].FieldPath)
				assert.Equal(t, "node", findings[i].NodeID)
				assert.Equal(t, "node", findings[i].ComponentLabel)
				assert.NotEmpty(t, findings[i].Message)
			}
		})
	}
}

func TestCheckOrdersByNodeCodeAndFieldPath(t *testing.T) {
	risky := decode(t, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api"},
		"spec":{"template":{"spec":{"hostPID":true,"hostNetwork":true,"containers":[
		{"name":"api","image":"example/api:v1","env":[{"name":"DB_PASSWORD","value":"hunter2"}]}]}}}}`)
	nodes := []Node{
		{ID: "b-node", ComponentLabel: "b-node", Manifests: []map[string]any{risky}},
		{ID: "a-node", ComponentLabel: "a-node", Manifests: []map[string]any{risky}},
	}
	findings := Check(nodes)
	require.NotEmpty(t, findings)
	var order []string
	for _, finding := range findings {
		order = append(order, finding.NodeID+"|"+finding.Code+"|"+finding.FieldPath)
	}
	assert.Equal(t, []string{
		"a-node|DEFAULT_NAMESPACE|metadata.namespace",
		"a-node|HOST_NETWORK_ENABLED|spec.template.spec.hostNetwork",
		"a-node|HOST_PID_ENABLED|spec.template.spec.hostPID",
		"a-node|IMAGE_TAG_MUTABLE|spec.template.spec.containers[0].image",
		"a-node|MISSING_RESOURCE_REQUESTS|spec.template.spec.containers[0].resources.requests",
		"a-node|PLAINTEXT_CREDENTIAL_ENV|spec.template.spec.containers[0].env[0].value",
		"b-node|DEFAULT_NAMESPACE|metadata.namespace",
		"b-node|HOST_NETWORK_ENABLED|spec.template.spec.hostNetwork",
		"b-node|HOST_PID_ENABLED|spec.template.spec.hostPID",
		"b-node|IMAGE_TAG_MUTABLE|spec.template.spec.containers[0].image",
		"b-node|MISSING_RESOURCE_REQUESTS|spec.template.spec.containers[0].resources.requests",
		"b-node|PLAINTEXT_CREDENTIAL_ENV|spec.template.spec.containers[0].env[0].value",
	}, order)
	assert.Equal(t, order, func() []string {
		var again []string
		for _, finding := range Check(nodes) {
			again = append(again, finding.NodeID+"|"+finding.Code+"|"+finding.FieldPath)
		}
		return again
	}())
}

func TestCheckReturnsEmptyNonNilFindings(t *testing.T) {
	findings := Check([]Node{{ID: "empty", ComponentLabel: "empty"}})
	require.NotNil(t, findings)
	assert.Empty(t, findings)
	assert.Empty(t, Check(nil))
}
