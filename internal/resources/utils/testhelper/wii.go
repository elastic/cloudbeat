// Licensed to Elasticsearch B.V. under one or more contributor
// license agreements. See the NOTICE file distributed with
// this work for additional information regarding copyright
// ownership. Elasticsearch B.V. licenses this file to you under
// the Apache License, Version 2.0 (the "License"); you may
// not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package testhelper

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/elastic/beats/v7/x-pack/libbeat/common/identityfederation"
	"github.com/stretchr/testify/require"
)

// FakeWIIToken is the token a FakeWII returns for every request.
const FakeWIIToken = "wii-header.wii-payload.wii-signature"

// FakeWIIRequest is one token request a FakeWII received.
type FakeWIIRequest struct {
	Path     string
	Audience string
	// ClientCert reports whether the request presented a TLS client certificate.
	ClientCert bool
}

// FakeWII is a workload identity issuer for tests. It answers every request with FakeWIIToken
// and records the request.
type FakeWII struct {
	mu       sync.Mutex
	requests []FakeWIIRequest
}

// NewFakeWII starts the issuer over TLS and points the WORKLOAD_IDENTITY_* environment variables
// at it, together with a client certificate made for the test. The test must not run in parallel.
func NewFakeWII(t *testing.T) *FakeWII {
	t.Helper()

	f := &FakeWII{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(f.handle))
	srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	serverCert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	certPEM, keyPEM := newWIIClientCertificate(t)

	t.Setenv(identityfederation.WIIIssuerURLEnvVar, srv.URL)
	t.Setenv(identityfederation.WIISSLCAFileEnvVar, WriteTempFile(t, "ca.crt", serverCert))
	t.Setenv(identityfederation.WIISSLCertFileEnvVar, WriteTempFile(t, "client.crt", certPEM))
	t.Setenv(identityfederation.WIISSLKeyFileEnvVar, WriteTempFile(t, "client.key", keyPEM))
	return f
}

// Requests returns the token requests received so far.
func (f *FakeWII) Requests() []FakeWIIRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeWIIRequest(nil), f.requests...)
}

func (f *FakeWII) handle(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Audience string `json:"aud"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	f.mu.Lock()
	f.requests = append(f.requests, FakeWIIRequest{
		Path:       r.URL.Path,
		Audience:   body.Audience,
		ClientCert: r.TLS != nil && len(r.TLS.PeerCertificates) > 0,
	})
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"token":      FakeWIIToken,
		"expires_at": time.Now().Add(time.Hour).Unix(),
	})
}

// ClearWIIEnv unsets the WORKLOAD_IDENTITY_* environment variables for the test,
// so that the variables of the machine it runs on do not select the Workload Identity flow.
func ClearWIIEnv(t *testing.T) {
	t.Helper()

	for _, name := range []string{
		identityfederation.WIIIssuerURLEnvVar,
		identityfederation.WIISSLCertFileEnvVar,
		identityfederation.WIISSLKeyFileEnvVar,
		identityfederation.WIISSLCAFileEnvVar,
	} {
		t.Setenv(name, "")
	}
}

// WriteTempFile writes content to a file in a directory that is removed when the test ends,
// and returns its path.
func WriteTempFile(t *testing.T, name string, content []byte) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, content, 0o600))
	return path
}

func newWIIClientCertificate(t *testing.T) (certPEM []byte, keyPEM []byte) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "agentless-test-wii-client"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)

	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}
