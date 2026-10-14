package services

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func directTestTLS(t *testing.T, handler http.HandlerFunc, certificateIP string) (*httptest.Server, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "direct fixture root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "direct fixture"}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, IPAddresses: []net.IP{net.ParseIP(certificateIP)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER, caDER}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
}

func directTestList(kind directClusterKind, items []map[string]any) map[string]any {
	return map[string]any{"apiVersion": kind.groupVersion, "kind": kind.kind + "List", "metadata": map[string]any{"resourceVersion": "123"}, "items": items}
}

func directTestObject(name, namespace, uid string) map[string]any {
	return map[string]any{"metadata": map[string]any{"name": name, "namespace": namespace, "uid": uid, "resourceVersion": "123", "generation": 1}, "spec": map[string]any{"sensitive": "must-never-be-returned"}, "status": map[string]any{"phase": "Failed", "failed": 1, "active": 0, "replicas": 3, "readyReplicas": 2, "message": "must-never-be-returned", "conditions": []any{map[string]any{"message": "must-never-be-returned"}}}}
}

func directTestRead(ctx context.Context, endpoint, ca string) ([]models.ObservedResource, error) {
	return NewDirectClusterReader().Read(ctx, primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), "fixture", endpoint, "fixture.token", ca)
}

func TestDirectClusterReadUsesFinitePositiveProjection(t *testing.T) {
	workspace, environment, source := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	paths := []string{}
	var pathsMu sync.Mutex
	kinds := directClusterKinds("fixture")
	server, ca := directTestTLS(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RawQuery != "limit=129" || r.Header.Get("Authorization") != "Bearer fixture.token" {
			t.Error("request escaped fixed GET contract")
			w.WriteHeader(400)
			return
		}
		pathsMu.Lock()
		paths = append(paths, r.URL.Path)
		pathsMu.Unlock()
		for index, kind := range kinds {
			if kind.path != r.URL.Path {
				continue
			}
			object := directTestObject("resource", "fixture", fmt.Sprintf("uid-%d", index))
			metadata := object["metadata"].(map[string]any)
			metadata["labels"] = map[string]string{"kubeorch.io/workspace-id": workspace.Hex(), "kubeorch.io/environment-id": environment.Hex(), "app": "must-never-be-returned"}
			metadata["annotations"] = map[string]string{"arbitrary": "must-never-be-returned"}
			_ = json.NewEncoder(w).Encode(directTestList(kind, []map[string]any{object}))
			return
		}
		w.WriteHeader(404)
	}, "127.0.0.1")
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL)
	// Ambient proxy configuration cannot redirect this credentialed request.
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	objects, err := NewDirectClusterReader().Read(context.Background(), workspace, environment, source, "fixture", server.URL, "fixture.token", ca)
	if err != nil || len(objects) != 4 {
		t.Fatalf("complete projection: count=%d error=%v", len(objects), err)
	}
	wantPaths := []string{kinds[0].path, kinds[1].path, kinds[2].path, kinds[3].path}
	pathsMu.Lock()
	defer pathsMu.Unlock()
	if !reflect.DeepEqual(paths, wantPaths) {
		t.Fatalf("unexpected path catalogue: %v", paths)
	}
	encoded, _ := json.Marshal(objects)
	if strings.Contains(string(encoded), "must-never-be-returned") || strings.Contains(string(encoded), "annotations") || strings.Contains(string(encoded), "labels") || strings.Contains(string(encoded), "spec") || strings.Contains(string(encoded), "message") {
		t.Fatal("sensitive/free-form fields survived positive projection")
	}
	for _, object := range objects {
		if len(object.ID) != 64 || object.ID != directClusterResourceID(source, object.AgentObservedObject) || object.ObservedAt.IsZero() || object.Namespace != "fixture" {
			t.Fatal("invalid source-bound identity")
		}
		if object.ID == directClusterResourceID(primitive.NewObjectID(), object.AgentObservedObject) {
			t.Fatal("resource identity crossed source boundary")
		}
		switch object.Resource {
		case "pods":
			if object.Fields["phase"] != "Failed" || object.Fields["failed"] != nil || object.Fields["replicas"] != nil {
				t.Fatal("pod projection contains other-kind status")
			}
		case "services":
			if len(object.Fields) != 1 || object.Fields["generation"] != int64(1) {
				t.Fatal("service projection includes free-form state")
			}
		case "deployments":
			if object.Fields["replicas"] != int64(3) || object.Fields["readyReplicas"] != int64(2) || object.Fields["phase"] != nil || object.Fields["failed"] != nil {
				t.Fatal("deployment projection contains other-kind status")
			}
		case "jobs":
			if object.Fields["failed"] != int64(1) || object.Fields["active"] != int64(0) || object.Fields["phase"] != nil || object.Fields["replicas"] != nil {
				t.Fatal("job projection contains other-kind status")
			}
		}
	}
}

func TestDirectClusterOriginAndCredentialPolicy(t *testing.T) {
	server, ca := directTestTLS(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, "127.0.0.1")
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", "")
	if DirectClusterTransportConfigured() {
		t.Fatal("missing operator policy enabled transport")
	}
	if _, err := ValidateDirectClusterCredentials(server.URL, "token", ca); !errors.Is(err, ErrDirectClusterOriginDenied) {
		t.Fatal("missing approval did not deny credentials")
	}
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL)
	if !DirectClusterTransportConfigured() {
		t.Fatal("valid operator policy unavailable")
	}
	if canonical, err := ValidateDirectClusterCredentials(server.URL, "token", ca); err != nil || canonical != server.URL {
		t.Fatal("approved static credentials rejected")
	}
	for _, origin := range []string{"https://127.0.0.1", "https://10.0.0.1:6443", "https://192.168.1.1:6443", "https://[::1]:6443", "https://[fd00::1]:6443"} {
		if canonical, err := directClusterOrigin(origin); err != nil || canonical != origin {
			t.Errorf("canonical explicit Community origin rejected: %q", origin)
		}
		if _, err := ValidateDirectClusterOrigin(origin); !errors.Is(err, ErrDirectClusterOriginDenied) {
			t.Errorf("private/loopback origin implicitly approved: %q", origin)
		}
	}
	invalidOrigins := []string{"http://127.0.0.1:443", "https://localhost:443", "https://user@127.0.0.1:443", "https://127.0.0.1:443/", "https://127.0.0.1:443?", "https://127.0.0.1:443?token=secret", "https://127.0.0.1:443#fragment", "https://127.0.0.1:0443", "https://127.0.0.1:0", "https://127.0.0.1:65536", "https://169.254.169.254", "https://100.100.100.200", "https://0.0.0.1", "https://0.0.0.0", "https://224.0.0.1", "https://255.255.255.255", "https://[::]", "https://[ff02::1]", "https://[fe80::1]", "https://[fe80::1%25eth0]", "https://[::ffff:127.0.0.1]", "https://[0:0:0:0:0:0:0:1]", "https://127.0.0.1:", " https://127.0.0.1"}
	for _, origin := range invalidOrigins {
		if _, err := directClusterOrigin(origin); err == nil {
			t.Errorf("invalid origin accepted: %q", origin)
		}
		t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL+","+origin)
		if DirectClusterTransportConfigured() && strings.TrimSpace(origin) == origin {
			t.Errorf("invalid policy entry silently skipped: %q", origin)
		}
	}
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL+",")
	if DirectClusterTransportConfigured() {
		t.Fatal("empty policy entry accepted")
	}
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL)
	for _, token := range []string{"", " token", "token\n", "token\r\nInjected: yes", "token:secret", strings.Repeat("x", 16385)} {
		if _, err := ValidateDirectClusterCredentials(server.URL, token, ca); !errors.Is(err, ErrDirectClusterTransportInvalid) {
			t.Error("invalid bearer token accepted")
		}
	}
	for _, invalidCA := range []string{"", "C:/secret/ca.pem", "garbage" + ca, ca + "garbage", strings.Replace(ca, "CERTIFICATE", "PRIVATE KEY", -1), strings.Repeat("x", 65537)} {
		if _, err := ValidateDirectClusterCredentials(server.URL, "token", invalidCA); !errors.Is(err, ErrDirectClusterTransportInvalid) {
			t.Error("invalid inline trust accepted")
		}
	}
}

func TestDirectClusterTLSMustMatchInlineCAAndIP(t *testing.T) {
	for _, certificateIP := range []string{"127.0.0.1", "127.0.0.2"} {
		t.Run(certificateIP, func(t *testing.T) {
			var requests atomic.Int32
			server, ca := directTestTLS(t, func(w http.ResponseWriter, _ *http.Request) { requests.Add(1); w.WriteHeader(500) }, certificateIP)
			t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL)
			if certificateIP == "127.0.0.1" {
				_, wrongCA := directTestTLS(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, "127.0.0.1")
				ca = wrongCA
			}
			objects, err := directTestRead(context.Background(), server.URL, ca)
			if !errors.Is(err, ErrDirectClusterTransportUnavailable) || objects != nil || requests.Load() != 0 {
				t.Fatal("untrusted/mismatched TLS allowed a credentialed request")
			}
		})
	}
}

func TestDirectClusterRedirectDoesNotForwardCredential(t *testing.T) {
	var targetCalls atomic.Int32
	target, _ := directTestTLS(t, func(w http.ResponseWriter, _ *http.Request) { targetCalls.Add(1); w.WriteHeader(200) }, "127.0.0.1")
	server, ca := directTestTLS(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/capture", http.StatusTemporaryRedirect)
	}, "127.0.0.1")
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL+","+target.URL)
	objects, err := directTestRead(context.Background(), server.URL, ca)
	if objects != nil || !errors.Is(err, ErrDirectClusterTransportUnavailable) || targetCalls.Load() != 0 {
		t.Fatal("redirect followed or partial inventory returned")
	}
}

func TestDirectClusterReadRejectsIncompleteAndMalformedInventory(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(map[string]any) string
	}{
		{"continuation", func(list map[string]any) string {
			list["metadata"] = map[string]any{"continue": "more"}
			data, _ := json.Marshal(list)
			return string(data)
		}},
		{"excess-count", func(list map[string]any) string {
			items := []map[string]any{}
			for i := 0; i < 129; i++ {
				items = append(items, directTestObject(fmt.Sprintf("pod-%d", i), "fixture", fmt.Sprintf("uid-%d", i)))
			}
			list["items"] = items
			data, _ := json.Marshal(list)
			return string(data)
		}},
		{"excess-body", func(_ map[string]any) string { return strings.Repeat(" ", directClusterResponseLimit+1) }},
		{"null-items", func(list map[string]any) string {
			list["items"] = nil
			data, _ := json.Marshal(list)
			return string(data)
		}},
		{"wrong-kind", func(list map[string]any) string {
			list["kind"] = "SecretList"
			data, _ := json.Marshal(list)
			return string(data)
		}},
		{"wrong-version", func(list map[string]any) string {
			list["apiVersion"] = "invalid/v1"
			data, _ := json.Marshal(list)
			return string(data)
		}},
		{"duplicate-key", func(_ map[string]any) string { return `{"apiVersion":"v1","kind":"PodList","items":[],"items":[]}` }},
		{"trailing-value", func(list map[string]any) string { data, _ := json.Marshal(list); return string(data) + `{}` }},
		{"wrong-namespace", func(list map[string]any) string {
			list["items"] = []map[string]any{directTestObject("resource", "other", "uid")}
			data, _ := json.Marshal(list)
			return string(data)
		}},
		{"missing-uid", func(list map[string]any) string {
			list["items"] = []map[string]any{directTestObject("resource", "fixture", "")}
			data, _ := json.Marshal(list)
			return string(data)
		}},
		{"invalid-name", func(list map[string]any) string {
			list["items"] = []map[string]any{directTestObject("../../secrets", "fixture", "uid")}
			data, _ := json.Marshal(list)
			return string(data)
		}},
		{"duplicate-uid", func(list map[string]any) string {
			list["items"] = []map[string]any{directTestObject("one", "fixture", "uid"), directTestObject("two", "fixture", "uid")}
			data, _ := json.Marshal(list)
			return string(data)
		}},
		{"negative-count", func(list map[string]any) string {
			item := directTestObject("resource", "fixture", "uid")
			item["metadata"].(map[string]any)["generation"] = -1
			list["items"] = []map[string]any{item}
			data, _ := json.Marshal(list)
			return string(data)
		}},
		{"deep-json", func(_ map[string]any) string { return strings.Repeat("[", 66) + `0` + strings.Repeat("]", 66) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server, ca := directTestTLS(t, func(w http.ResponseWriter, r *http.Request) {
				for index, kind := range directClusterKinds("fixture") {
					if kind.path != r.URL.Path {
						continue
					}
					list := directTestList(kind, []map[string]any{directTestObject("resource", "fixture", fmt.Sprintf("uid-%d", index))})
					if index == 1 {
						_, _ = w.Write([]byte(test.mutate(list)))
						return
					}
					_ = json.NewEncoder(w).Encode(list)
					return
				}
				w.WriteHeader(404)
			}, "127.0.0.1")
			t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL)
			objects, err := directTestRead(context.Background(), server.URL, ca)
			if objects != nil || !errors.Is(err, ErrDirectClusterTransportUnavailable) {
				t.Fatalf("incomplete inventory exposed: count=%d error=%v", len(objects), err)
			}
		})
	}
}

func TestDirectClusterManagedScopeExclusionAndFreshPolicy(t *testing.T) {
	workspace, environment := primitive.NewObjectID(), primitive.NewObjectID()
	var calls atomic.Int32
	server, ca := directTestTLS(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		for _, kind := range directClusterKinds("fixture") {
			if kind.path != r.URL.Path {
				continue
			}
			items := []map[string]any{}
			if kind.resource == "pods" {
				for _, labels := range []map[string]string{
					{"kubeorch.io/workspace-id": primitive.NewObjectID().Hex()},
					{"kubeorch.io/environment-id": primitive.NewObjectID().Hex()},
					{"kubeorch_io_workspace_id": strings.Repeat("x", 64)},
					{"kubeorch_io_environment_id": strings.Repeat("x", 64)},
				} {
					item := directTestObject("resource", "fixture", fmt.Sprintf("uid-%d", len(items)))
					item["metadata"].(map[string]any)["labels"] = labels
					items = append(items, item)
				}
				item := directTestObject("resource", "fixture", "uid-annotation")
				item["metadata"].(map[string]any)["annotations"] = map[string]string{"kubeorch.io/environment-id": primitive.NewObjectID().Hex()}
				items = append(items, item)
			}
			_ = json.NewEncoder(w).Encode(directTestList(kind, items))
			return
		}
		w.WriteHeader(404)
	}, "127.0.0.1")
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL)
	reader := NewDirectClusterReader()
	objects, err := reader.Read(context.Background(), workspace, environment, primitive.NewObjectID(), "fixture", server.URL, "fixture.token", ca)
	if err != nil || len(objects) != 0 || objects == nil || calls.Load() != 4 {
		t.Fatal("managed ownership mismatches were not excluded")
	}
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", "")
	objects, err = reader.Read(context.Background(), workspace, environment, primitive.NewObjectID(), "fixture", server.URL, "fixture.token", ca)
	if objects != nil || !errors.Is(err, ErrDirectClusterOriginDenied) || calls.Load() != 4 {
		t.Fatal("reader cached a withdrawn operator approval")
	}
}

func TestDirectClusterCancellationAndUpstreamErrorAreSanitized(t *testing.T) {
	server, ca := directTestTLS(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"Bearer fixture.token private source"}`))
	}, "127.0.0.1")
	t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL)
	for _, canceled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		if canceled {
			cancel()
		}
		objects, err := directTestRead(ctx, server.URL, ca)
		cancel()
		if objects != nil || err != ErrDirectClusterTransportUnavailable || strings.Contains(err.Error(), "fixture.token") || strings.Contains(err.Error(), server.URL) {
			t.Fatal("upstream/cancellation error escaped finite contract")
		}
	}
}

func TestDirectClusterProjectionRejectsUnsafeNumbersAndPodPhases(t *testing.T) {
	integer := func(value int64) *int64 { return &value }
	for _, kind := range directClusterKinds("fixture") {
		item := directClusterObject{}
		item.Metadata.Name, item.Metadata.Namespace = "resource", "fixture"
		item.Metadata.UID, item.Metadata.ResourceVersion = "uid", "123"
		item.Metadata.Generation = integer(9007199254740991)
		item.Status.Replicas, item.Status.Failed = integer(2147483647), integer(2147483647)
		item.Status.ObservedGeneration = integer(9007199254740991)
		projected, err := directClusterProject(item, kind, "fixture", time.Now())
		if err != nil || projected.Fields["generation"] != int64(9007199254740991) {
			t.Fatal("valid boundary counters rejected")
		}
		if kind.resource == "pods" && projected.Fields["phase"] != "Unknown" {
			t.Fatal("missing pod phase fabricated healthy state")
		}
		item.Metadata.Generation = integer(9007199254740992)
		if _, err := directClusterProject(item, kind, "fixture", time.Now()); err == nil {
			t.Fatal("generation exceeded JSON-safe integer limit")
		}
		item.Metadata.Generation = nil
		if kind.resource == "deployments" || kind.resource == "jobs" {
			item.Status.ObservedGeneration = integer(9007199254740992)
			if _, err := directClusterProject(item, kind, "fixture", time.Now()); err == nil {
				t.Fatal("observed generation exceeded JSON-safe integer limit")
			}
			item.Status.ObservedGeneration = nil
			item.Status.Replicas, item.Status.Failed = integer(2147483648), integer(2147483648)
			if _, err := directClusterProject(item, kind, "fixture", time.Now()); err == nil {
				t.Fatal("Kubernetes int32 count limit exceeded")
			}
		}
		if kind.resource == "pods" {
			for _, phase := range []string{"Ready", "Bound", "private exception message"} {
				item.Status.Phase = phase
				if _, err := directClusterProject(item, kind, "fixture", time.Now()); err == nil {
					t.Fatal("unknown nonempty pod phase accepted")
				}
			}
		}
	}
}

func TestDirectClusterActiveReadHonorsDeadlineAndPolicyWithdrawal(t *testing.T) {
	for _, withdrawal := range []bool{false, true} {
		t.Run(fmt.Sprintf("withdrawal-%t", withdrawal), func(t *testing.T) {
			var calls atomic.Int32
			server, ca := directTestTLS(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if withdrawal {
					_ = os.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", "")
					_ = json.NewEncoder(w).Encode(directTestList(directClusterKinds("fixture")[0], []map[string]any{}))
					return
				}
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}, "127.0.0.1")
			t.Setenv("DIRECT_CLUSTER_ALLOWED_ORIGINS", server.URL)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			start := time.Now()
			objects, err := directTestRead(ctx, server.URL, ca)
			want := ErrDirectClusterTransportUnavailable
			if withdrawal {
				want = ErrDirectClusterOriginDenied
			}
			if objects != nil || !errors.Is(err, want) || calls.Load() != 1 || time.Since(start) > 3*time.Second {
				t.Fatalf("in-flight boundary ignored: calls=%d error=%v", calls.Load(), err)
			}
		})
	}
}
