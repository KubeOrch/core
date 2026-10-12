package agenttransport

import (
	"crypto/tls"
	"crypto/x509"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestRegistrationIdentityRequiresVerifiedSingleAudience(t *testing.T) {
	id := primitive.NewObjectID()
	uri, _ := url.Parse(IdentityPrefix + id.Hex())
	wrong, _ := url.Parse("spiffe://another-service/agent/" + id.Hex())
	for _, tt := range []struct {
		name string
		tls  *tls.ConnectionState
		good bool
	}{
		{"no TLS", nil, false},
		{"unverified", &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{uri}}}}, false},
		{"wrong audience", &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{URIs: []*url.URL{wrong}}}}}, false},
		{"duplicate identity", &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{URIs: []*url.URL{uri, uri}}}}}, false},
		{"valid", &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{URIs: []*url.URL{uri}}}}}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "https://core.test", nil)
			r.TLS = tt.tls
			got, err := RegistrationIdentity(r)
			if tt.good {
				require.NoError(t, err)
				require.Equal(t, id, got)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestServerTLSConfigFailsClosed(t *testing.T) {
	_, err := ServerTLSConfig("", "", "")
	require.Error(t, err)
	_, err = ServerTLSConfig("missing.pem", "missing-key.pem", "missing-ca.pem")
	require.Error(t, err)
}
