// Package agenttransport provides the mandatory TLS trust boundary for the
// outbound agent transport. TLS terminates in Core; forwarded certificate
// headers are intentionally ignored.
package agenttransport

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

const IdentityPrefix = "spiffe://kubeorch/agent/"

// ServerTLSConfig returns a fail-closed TLS 1.3 agent listener configuration.
// Certificate signing and CA distribution are deployment responsibilities.
func ServerTLSConfig(certFile, keyFile, clientCAFile string) (*tls.Config, error) {
	if certFile == "" || keyFile == "" || clientCAFile == "" {
		return nil, errors.New("agent TLS certificate, key, and client CA are required")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load agent server certificate: %w", err)
	}
	ca, err := os.ReadFile(clientCAFile)
	if err != nil {
		return nil, fmt.Errorf("read agent client CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("agent client CA contains no certificates")
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}, nil
}

// RegistrationIdentity extracts a single well-formed SPIFFE URI from the
// authenticated client leaf certificate. The exact audience prevents a valid
// certificate issued for a different service from enrolling as an agent.
func RegistrationIdentity(r *http.Request) (primitive.ObjectID, error) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		return primitive.NilObjectID, errors.New("verified agent certificate required")
	}
	leaf := r.TLS.VerifiedChains[0][0]
	var id primitive.ObjectID
	count := 0
	for _, uri := range leaf.URIs {
		if !strings.HasPrefix(uri.String(), IdentityPrefix) {
			continue
		}
		if uri.RawQuery != "" || uri.Fragment != "" {
			return primitive.NilObjectID, errors.New("invalid agent certificate identity")
		}
		candidate, err := primitive.ObjectIDFromHex(strings.TrimPrefix(uri.String(), IdentityPrefix))
		if err != nil || candidate == primitive.NilObjectID {
			return primitive.NilObjectID, errors.New("invalid agent certificate identity")
		}
		id = candidate
		count++
	}
	if count != 1 {
		return primitive.NilObjectID, errors.New("agent certificate must have exactly one registration identity")
	}
	return id, nil
}
