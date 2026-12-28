package handlers

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/agenttransport"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func agentTLSFixtures(t *testing.T, identity string) (*x509.CertPool, tls.Certificate, tls.Certificate) {
	t.Helper()
	now := time.Now()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	ca, _ := x509.ParseCertificate(der)
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	leaf := func(serial int64, client bool) tls.Certificate {
		leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		c := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "test leaf"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
		if client {
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
			u, _ := url.Parse(identity)
			c.URIs = []*url.URL{u}
		} else {
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
			c.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		}
		der, err := x509.CreateCertificate(rand.Reader, c, ca, &leafKey.PublicKey, key)
		require.NoError(t, err)
		kd, _ := x509.MarshalECPrivateKey(leafKey)
		cert, err := tls.X509KeyPair(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}))
		require.NoError(t, err)
		return cert
	}
	return roots, leaf(2, false), leaf(3, true)
}

func TestAgentMTLSEnrollmentSessionAndRevocation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := services.NewMemoryAgentStore()
	svc := services.NewAgentRegistrationService(store)
	registration, secret, err := svc.Create(primitive.NewObjectID(), primitive.NilObjectID, "default", "test", []string{"observe"})
	require.NoError(t, err)
	roots, serverCert, clientCert := agentTLSFixtures(t, agenttransport.IdentityPrefix+registration.ID.Hex())
	r := gin.New()
	h := NewAgentRegistrationHandler(svc)
	r.POST("/api/agent-registrations/:registrationId/enroll", h.Enroll)
	r.POST("/api/agent-sessions/:sessionId/heartbeat", h.Heartbeat)
	r.GET("/api/agent-registrations/:registrationId/resume-info", h.ResumeInfo)
	r.POST("/api/agent-registrations/:registrationId/resume", h.Resume)
	s := httptest.NewUnstartedServer(r)
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCert}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	s.StartTLS()
	defer s.Close()
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{clientCert}}}}
	post := func(endpoint, bearer string, body any) (int, []byte) {
		b, _ := json.Marshal(body)
		req, err := http.NewRequest("POST", s.URL+endpoint, bytes.NewReader(b))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", bearer)
		}
		resp, err := c.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, raw
	}
	code, raw := post("/api/agent-registrations/"+registration.ID.Hex()+"/enroll", "", map[string]string{"secret": secret})
	require.Equal(t, 200, code, string(raw))
	var enrolled struct {
		Session    models.AgentSession `json:"session"`
		Credential string              `json:"credential"`
	}
	require.NoError(t, json.Unmarshal(raw, &enrolled))
	require.NotEmpty(t, enrolled.Credential)
	code, raw = post("/api/agent-sessions/"+enrolled.Session.ID.Hex()+"/heartbeat", "Basic "+enrolled.Credential, map[string]uint64{"sequence": 1})
	require.Equal(t, 401, code)
	require.NotContains(t, string(raw), enrolled.Credential)
	code, _ = post("/api/agent-sessions/"+enrolled.Session.ID.Hex()+"/heartbeat", "Bearer "+enrolled.Credential, map[string]uint64{"sequence": 1})
	require.Equal(t, 200, code)
	code, _ = post("/api/agent-sessions/"+enrolled.Session.ID.Hex()+"/heartbeat", "Bearer "+enrolled.Credential, map[string]uint64{"sequence": 1})
	require.Equal(t, 401, code, "replay accepted")
	session, _ := store.GetSession(enrolled.Session.ID)
	session.ExpiresAt = time.Now().Add(-time.Second)
	if err := store.PutSession(session); err != nil {
		t.Fatal(err)
	}
	code, _ = post("/api/agent-sessions/"+enrolled.Session.ID.Hex()+"/heartbeat", "Bearer "+enrolled.Credential, map[string]uint64{"sequence": 2})
	require.Equal(t, 401, code, "expired session accepted")
	session.ExpiresAt = time.Now().Add(time.Minute)
	if err := store.PutSession(session); err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(s.URL + "/api/agent-registrations/" + registration.ID.Hex() + "/resume-info")
	require.NoError(t, err)
	require.Equal(t, 200, resp.StatusCode)
	require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	raw, err = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NoError(t, err)
	require.NotContains(t, string(raw), enrolled.Credential)
	require.Contains(t, string(raw), enrolled.Session.ID.Hex())
	resumePath := "/api/agent-registrations/" + registration.ID.Hex() + "/resume"
	code, _ = post(resumePath, "", map[string]string{})
	require.Equal(t, 400, code, "missing CAS input accepted")
	code, raw = post(resumePath, "", map[string]string{"expectedSessionId": enrolled.Session.ID.Hex()})
	require.Equal(t, 200, code, string(raw))
	var resumed struct {
		Session    models.AgentSession `json:"session"`
		Credential string              `json:"credential"`
	}
	require.NoError(t, json.Unmarshal(raw, &resumed))
	require.NotEqual(t, enrolled.Session.ID, resumed.Session.ID)
	code, _ = post("/api/agent-sessions/"+enrolled.Session.ID.Hex()+"/heartbeat", "Bearer "+enrolled.Credential, map[string]uint64{"sequence": 3})
	require.Equal(t, 401, code, "superseded bearer accepted")
	code, _ = post(resumePath, "", map[string]string{"expectedSessionId": enrolled.Session.ID.Hex()})
	require.Equal(t, 409, code, "CAS replay accepted")
	code, _ = post("/api/agent-sessions/"+resumed.Session.ID.Hex()+"/heartbeat", "Bearer "+resumed.Credential, map[string]uint64{"sequence": 1})
	require.Equal(t, 200, code)
	require.NoError(t, svc.Revoke(registration.ID))
	code, _ = post(resumePath, "", map[string]string{"expectedSessionId": resumed.Session.ID.Hex()})
	require.Equal(t, 401, code, "revoked registration resumed")
	code, raw = post("/api/agent-sessions/"+enrolled.Session.ID.Hex()+"/heartbeat", "Bearer "+enrolled.Credential, map[string]uint64{"sequence": 3})
	require.Equal(t, 401, code)
	require.NotContains(t, string(raw), enrolled.Credential)
	require.NotContains(t, string(raw), secret)
}

func TestAgentHTTPAndWrongAudienceFailClosed(t *testing.T) {
	store := services.NewMemoryAgentStore()
	svc := services.NewAgentRegistrationService(store)
	registration, secret, err := svc.Create(primitive.NewObjectID(), primitive.NilObjectID, "", "test", []string{"observe"})
	require.NoError(t, err)
	r := gin.New()
	h := NewAgentRegistrationHandler(svc)
	r.POST("/api/agent-registrations/:registrationId/enroll", h.Enroll)
	r.GET("/api/agent-registrations/:registrationId/resume-info", h.ResumeInfo)
	r.POST("/api/agent-registrations/:registrationId/resume", h.Resume)
	path := "/api/agent-registrations/" + registration.ID.Hex() + "/enroll"
	for _, identity := range []string{"", "spiffe://another-service/agent/" + registration.ID.Hex(), agenttransport.IdentityPrefix + primitive.NewObjectID().Hex()} {
		req := httptest.NewRequest("POST", path, strings.NewReader(`{"secret":"`+secret+`"}`))
		if identity != "" {
			u, _ := url.Parse(identity)
			req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{URIs: []*url.URL{u}}}}}
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, 401, w.Code, identity)
		require.NotContains(t, w.Body.String(), secret)
		for _, operation := range []struct{ method, suffix string }{{"GET", "resume-info"}, {"POST", "resume"}} {
			attempt := httptest.NewRequest(operation.method, "/api/agent-registrations/"+registration.ID.Hex()+"/"+operation.suffix, strings.NewReader(`{"expectedSessionId":""}`))
			attempt.TLS = req.TLS
			attempt.Header.Set("X-Client-Cert", identity)
			response := httptest.NewRecorder()
			r.ServeHTTP(response, attempt)
			require.Equal(t, 401, response.Code, operation.suffix+identity)
		}
	}
	_, err = svc.Enroll(registration.ID, secret)
	require.NoError(t, err, "unauthorized attempts consumed enrollment secret")
}

func TestAgentBearerIsBoundToCertificateRegistration(t *testing.T) {
	store := services.NewMemoryAgentStore()
	svc := services.NewAgentRegistrationService(store)
	registration, secret, err := svc.Create(primitive.NewObjectID(), primitive.NilObjectID, "", "test", []string{"observe"})
	require.NoError(t, err)
	session, credential, err := svc.EnrollCredential(registration.ID, secret)
	require.NoError(t, err)
	_, err = svc.HeartbeatMTLS(session.ID, primitive.NewObjectID(), credential, 1)
	require.Error(t, err)
	_, err = svc.HeartbeatMTLS(session.ID, registration.ID, credential, 1)
	require.NoError(t, err)
}
