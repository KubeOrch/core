package agentinstall

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// This acceptance test uses only the explicitly provided disposable kind
// context, random namespace/release, locally built images and ephemeral TLS.
func TestHelmInstallRestartAndNamespaceRBAC(t *testing.T) {
	kubeconfig, agentRoot := os.Getenv("AGENT_INSTALL_TEST_KUBECONFIG"), os.Getenv("AGENT_INSTALL_AGENT_REPO")
	if kubeconfig == "" || agentRoot == "" {
		t.Skip("set explicit disposable kind kubeconfig and Agent repository path")
	}
	cluster := os.Getenv("AGENT_INSTALL_TEST_CLUSTER")
	if cluster == "" {
		cluster = "kubeorch-install-validate-1012"
	}
	run := func(dir, bin string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s failed: %v\n%s", bin, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	kube := func(args ...string) string {
		t.Helper()
		return run("", "kubectl", append([]string{"--kubeconfig", kubeconfig}, args...)...)
	}
	if got := kube("config", "current-context"); got != "kind-"+cluster {
		t.Fatal("refusing non-validation cluster")
	}
	coreRoot, _ := filepath.Abs("../..")
	temp := t.TempDir()
	id := primitive.NewObjectID().Hex()
	ns := "agent-install-" + id[:10]
	release := "acceptance"
	for _, tool := range []string{"go", "docker", "kind", "helm", "kubectl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s required", tool)
		}
	}
	build := exec.Command("go", "build", "-tags", "integration", "-o", filepath.Join(temp, "gateway"), "./cmd/agent-test-gateway")
	build.Dir = coreRoot
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("fixture build: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(temp, "Dockerfile"), []byte("FROM gcr.io/distroless/static-debian12:nonroot\nCOPY gateway /gateway\nENTRYPOINT [\"/gateway\"]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gatewayImage := "kubeorch-acceptance-gateway:" + id
	agentImage := "kubeorch-acceptance-agent:" + id
	run(temp, "docker", "build", "-t", gatewayImage, ".")
	run(agentRoot, "docker", "build", "-t", agentImage, ".")
	t.Log("Built local fixture and Agent images")
	run("", "kind", "load", "docker-image", gatewayImage, agentImage, "--name", cluster)
	kube("create", "namespace", ns)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = exec.CommandContext(ctx, "helm", "uninstall", release, "--kubeconfig", kubeconfig, "--namespace", ns).Run()
		_ = exec.CommandContext(ctx, "kubectl", "--kubeconfig", kubeconfig, "delete", "namespace", ns, "--wait=true", "--timeout=50s").Run()
		_ = exec.Command("docker", "image", "rm", gatewayImage, agentImage).Run()
	})
	createCertificates(t, temp, "gateway."+ns+".svc", id)
	if err := os.WriteFile(filepath.Join(temp, "enrollment-token"), []byte("disposable-fixture-"+id), 0600); err != nil {
		t.Fatal(err)
	}
	kube("-n", ns, "create", "secret", "generic", "fixture-tls", "--from-file=ca.crt="+filepath.Join(temp, "ca.crt"), "--from-file=tls.crt="+filepath.Join(temp, "client.crt"), "--from-file=tls.key="+filepath.Join(temp, "client.key"), "--from-file=server.crt="+filepath.Join(temp, "server.crt"), "--from-file=server.key="+filepath.Join(temp, "server.key"))
	kube("-n", ns, "create", "secret", "generic", "fixture-enrollment", "--from-file=enrollment-token="+filepath.Join(temp, "enrollment-token"))
	manifest := []any{
		map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "gateway", "namespace": ns, "labels": map[string]string{"app": "gateway"}}, "spec": map[string]any{"automountServiceAccountToken": false, "containers": []any{map[string]any{"name": "gateway", "image": gatewayImage, "imagePullPolicy": "Never", "env": []any{map[string]string{"name": "FIXTURE_REGISTRATION_ID", "value": id}, map[string]string{"name": "FIXTURE_NAMESPACE", "value": ns}}, "volumeMounts": []any{map[string]any{"name": "fixture", "mountPath": "/fixture", "readOnly": true}}}}, "volumes": []any{map[string]any{"name": "fixture", "projected": map[string]any{"sources": []any{map[string]any{"secret": map[string]string{"name": "fixture-tls"}}, map[string]any{"secret": map[string]string{"name": "fixture-enrollment"}}}}}}}},
		map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "gateway", "namespace": ns}, "spec": map[string]any{"selector": map[string]string{"app": "gateway"}, "ports": []any{map[string]any{"port": 8443, "targetPort": 8443}}}},
	}
	for i, item := range manifest {
		b, _ := json.Marshal(item)
		p := filepath.Join(temp, "fixture-"+string(rune('0'+i))+".json")
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		kube("apply", "-f", p)
	}
	kube("-n", ns, "wait", "--for=condition=Ready", "pod/gateway", "--timeout=90s")
	ipCIDR := func(ip string) string {
		t.Helper()
		parsed := net.ParseIP(ip)
		if parsed == nil {
			t.Fatalf("invalid discovered destination IP: %q", ip)
		}
		if parsed.To4() != nil {
			return ip + "/32"
		}
		return ip + "/128"
	}
	gatewayPodIP := kube("-n", ns, "get", "pod", "gateway", "-o", "jsonpath={.status.podIP}")
	gatewayServiceIP := kube("-n", ns, "get", "service", "gateway", "-o", "jsonpath={.spec.clusterIP}")
	apiServiceIP := kube("-n", "default", "get", "service", "kubernetes", "-o", "jsonpath={.spec.clusterIP}")
	var apiEndpoints struct {
		Items []struct {
			Endpoints []struct {
				Addresses []string `json:"addresses"`
			} `json:"endpoints"`
			Ports []struct {
				Port int `json:"port"`
			} `json:"ports"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(kube("-n", "default", "get", "endpointslice", "-l", "kubernetes.io/service-name=kubernetes", "-o", "json")), &apiEndpoints); err != nil {
		t.Fatal(err)
	}
	apiCIDRs := []string{ipCIDR(apiServiceIP)}
	apiPort := 0
	for _, slice := range apiEndpoints.Items {
		for _, port := range slice.Ports {
			if apiPort != 0 && apiPort != port.Port {
				t.Fatal("acceptance requires one actual Kubernetes API backend port")
			}
			apiPort = port.Port
		}
		for _, endpoint := range slice.Endpoints {
			for _, address := range endpoint.Addresses {
				apiCIDRs = append(apiCIDRs, ipCIDR(address))
			}
		}
	}
	if apiPort == 0 || len(apiCIDRs) < 2 {
		t.Fatal("no Kubernetes API backend destinations discovered")
	}
	controlCIDRs := []string{ipCIDR(gatewayPodIP), ipCIDR(gatewayServiceIP)}
	policy := map[string]any{"enabled": true, "controlPlaneCIDRs": controlCIDRs, "controlPlanePort": 8443, "kubeAPICIDRs": apiCIDRs, "kubeAPIPort": apiPort}
	values := map[string]any{"image": map[string]any{"repository": "kubeorch-acceptance-agent", "tag": id, "localTest": true, "pullPolicy": "Never"}, "endpoint": "https://gateway." + ns + ".svc:8443/v1", "registrationId": id, "tls": map[string]any{"existingSecret": "fixture-tls"}, "enrollment": map[string]any{"existingSecret": "fixture-enrollment"}, "observe": map[string]any{"namespace": ns, "resources": []any{map[string]string{"group": "", "version": "v1", "resource": "configmaps"}}}, "networkPolicy": policy}
	b, _ := json.Marshal(values)
	valuesPath := filepath.Join(temp, "values.json")
	if err := os.WriteFile(valuesPath, b, 0600); err != nil {
		t.Fatal(err)
	}
	run(agentRoot, "helm", "upgrade", "--install", release, "charts/kubeorch-agent", "--kubeconfig", kubeconfig, "--namespace", ns, "-f", valuesPath, "--wait", "--timeout", "2m")
	t.Logf("Helm installation ready with NetworkPolicy enabled: gateway=%v port=8443 Kubernetes API=%v backend-port=%d; DNS limited to kube-dns", controlCIDRs, apiCIDRs, apiPort)
	account := "system:serviceaccount:" + ns + ":" + release + "-agent"
	if kube("auth", "can-i", "list", "configmaps", "--as", account, "-n", ns) != "yes" {
		t.Fatal("selected read denied")
	}
	for _, query := range [][]string{{"get", "secrets", "-n", ns}, {"create", "configmaps", "-n", ns}, {"create", "pods/exec", "-n", ns}, {"list", "pods", "-n", ns}, {"list", "configmaps", "-n", "default"}, {"list", "nodes"}} {
		cmd := exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig, "auth", "can-i"}, append(query, "--as", account)...)...)
		out, _ := cmd.Output()
		if strings.TrimSpace(string(out)) != "no" {
			t.Fatalf("forbidden permission: %v %s", query, out)
		}
	}
	old := kube("-n", ns, "get", "pod", "-l", "app.kubernetes.io/instance="+release, "-o", "jsonpath={.items[0].metadata.name}")
	kube("-n", ns, "delete", "pod", old, "--wait=true")
	kube("-n", ns, "rollout", "status", "deployment/"+release+"-agent", "--timeout=90s")
	newPod := kube("-n", ns, "get", "pod", "-l", "app.kubernetes.io/instance="+release, "-o", "jsonpath={.items[0].metadata.name}")
	if old == newPod {
		t.Fatal("pod did not restart")
	}
	kube("-n", ns, "exec", newPod, "--", "/agent", "probe", "-ready")
	// An A/B check proves that this CNI enforces the policy, rather than merely
	// accepting its Kubernetes object. Preserve DNS/API rules, deny Core egress,
	// and restart into fresh connections with no existing conntrack state.
	policy["controlPlaneCIDRs"] = []string{"192.0.2.99/32"}
	b, _ = json.Marshal(values)
	if err := os.WriteFile(valuesPath, b, 0600); err != nil {
		t.Fatal(err)
	}
	run(agentRoot, "helm", "upgrade", release, "charts/kubeorch-agent", "--kubeconfig", kubeconfig, "--namespace", ns, "-f", valuesPath)
	// Policy programming is asynchronous. Settle the existing-pod rule update
	// before creating a fresh pod/connection for the negative check.
	time.Sleep(3 * time.Second)
	kube("-n", ns, "delete", "pod", newPod, "--wait=true")
	var blockedPod string
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		blockedPod = kube("-n", ns, "get", "pod", "-l", "app.kubernetes.io/instance="+release, "-o", "jsonpath={.items[0].metadata.name}")
		if blockedPod != "" && blockedPod != newPod {
			break
		}
		time.Sleep(time.Second)
	}
	if blockedPod == "" || blockedPod == newPod {
		t.Fatal("no fresh pod for policy denial check")
	}
	kube("-n", ns, "wait", "--for=jsonpath={.status.phase}=Running", "pod/"+blockedPod, "--timeout=30s")
	// Pod-policy programming is eventually consistent. Wait for this exact Pod
	// IP in kindnet's enforced set, then restart only its owned CRI container.
	// Keeping the Pod IP removes an initial IP-programming race from the fresh
	// TLS negative check; no generic network probe is added to the Agent image.
	node := kube("-n", ns, "get", "pod", blockedPod, "-o", "jsonpath={.spec.nodeName}")
	if node != cluster+"-control-plane" {
		t.Fatal("refusing CRI operation outside validation control-plane")
	}
	podIP := kube("-n", ns, "get", "pod", blockedPod, "-o", "jsonpath={.status.podIP}")
	set := "podips-v4"
	if net.ParseIP(podIP).To4() == nil {
		set = "podips-v6"
	}
	deadline = time.Now().Add(20 * time.Second)
	programmed := false
	for time.Now().Before(deadline) {
		rules := run("", "docker", "exec", node, "nft", "list", "set", "inet", "kindnet-network-policies", set)
		if strings.Contains(rules, podIP) {
			programmed = true
			break
		}
		time.Sleep(time.Second)
	}
	if !programmed {
		t.Fatal("kindnet did not program blocked Agent Pod IP")
	}
	containerID := strings.TrimPrefix(kube("-n", ns, "get", "pod", blockedPod, "-o", "jsonpath={.status.containerStatuses[0].containerID}"), "containerd://")
	decoded, err := hex.DecodeString(containerID)
	if err != nil || len(decoded) != 32 {
		t.Fatal("invalid owned Agent container identity")
	}
	run("", "docker", "exec", node, "crictl", "stop", "--timeout", "1", containerID)
	deadline = time.Now().Add(30 * time.Second)
	restarted := false
	for time.Now().Before(deadline) {
		next := kube("-n", ns, "get", "pod", blockedPod, "-o", "jsonpath={.status.containerStatuses[0].containerID}")
		if next != "" && next != "containerd://"+containerID {
			restarted = true
			break
		}
		time.Sleep(time.Second)
	}
	if !restarted {
		t.Fatal("owned Agent container did not restart for fresh policy check")
	}
	deadline = time.Now().Add(20 * time.Second)
	checks := 0
	for time.Now().Before(deadline) {
		kube("-n", ns, "exec", blockedPod, "--", "/agent", "probe")
		probeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(probeCtx, "kubectl", "--kubeconfig", kubeconfig, "-n", ns, "exec", blockedPod, "--", "/agent", "probe", "-ready")
		_, err := cmd.CombinedOutput()
		cancel()
		if err == nil {
			t.Log(kube("-n", ns, "get", "networkpolicy", release+"-agent", "-o", "yaml"))
			t.Log(run("", "docker", "exec", cluster+"-control-plane", "nft", "list", "table", "inet", "kindnet-network-policies"))
			t.Fatal("Agent became ready with Core egress forbidden: CNI policy not enforced")
		}
		checks++
		if ready := kube("-n", ns, "get", "pod", blockedPod, "-o", "jsonpath={.status.conditions[?(@.type=='Ready')].status}"); ready == "True" {
			t.Fatal("blocked Agent PodReady remained true")
		}
		if ready := kube("-n", ns, "get", "pod", "gateway", "-o", "jsonpath={.status.conditions[?(@.type=='Ready')].status}"); ready != "True" {
			t.Fatal("gateway failed during negative egress test")
		}
		time.Sleep(2 * time.Second)
	}
	if checks < 3 {
		t.Fatal("insufficient bounded policy-denial observations")
	}
	t.Logf("Fresh Agent stayed live but unready with Core egress blocked for 20 seconds (%d readiness checks); gateway remained ready", checks)
	policy["controlPlaneCIDRs"] = controlCIDRs
	b, _ = json.Marshal(values)
	if err := os.WriteFile(valuesPath, b, 0600); err != nil {
		t.Fatal(err)
	}
	run(agentRoot, "helm", "upgrade", release, "charts/kubeorch-agent", "--kubeconfig", kubeconfig, "--namespace", ns, "-f", valuesPath, "--wait", "--timeout", "2m")
	kube("-n", ns, "exec", blockedPod, "--", "/agent", "probe", "-ready")
	t.Log("Helm install, consumed-enrollment restart, RBAC negatives and enforced NetworkPolicy allow/deny/restore recovery passed")
}

func createCertificates(t *testing.T, dir, dns, id string) {
	t.Helper()
	now := time.Now()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "disposable acceptance CA"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0600); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"server", "client"} {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		c := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 2)), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
		if name == "server" {
			c.DNSNames = []string{dns}
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		} else {
			u, _ := url.Parse("spiffe://kubeorch/agent/" + id)
			c.URIs = []*url.URL{u}
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, c, ca, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		kd, _ := x509.MarshalPKCS8PrivateKey(key)
		if err := os.WriteFile(filepath.Join(dir, name+".crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
