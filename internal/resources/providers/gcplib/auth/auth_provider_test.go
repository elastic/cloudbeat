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

package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elastic/beats/v7/x-pack/libbeat/common/identityfederation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"google.golang.org/api/option"
	htransport "google.golang.org/api/transport/http"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
)

const (
	testWIIAudience       = "//iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/elastic-pool/providers/elastic-wii-provider"
	testWIIServiceAccount = "elastic-agent-sa@customer-project.iam.gserviceaccount.com"
)

func TestGoogleAuthProvider_FindIdentityFederationCredentials_WorkloadIdentity(t *testing.T) {
	tests := []struct {
		name string
		// ccConfig is the configuration of the flow through the Elastic AWS role, which Workload Identity must override.
		ccConfig config.CloudConnectorsConfig
		params   GCPIdentityFederationParams
	}{
		{
			name:   "only workload identity configured",
			params: GCPIdentityFederationParams{Audience: testWIIAudience, ServiceAccountEmail: testWIIServiceAccount},
		},
		{
			name: "workload identity takes priority over the flow through the AWS role",
			ccConfig: config.CloudConnectorsConfig{
				JWTFilePath:   "/abc/jwt.token",
				GlobalRoleARN: "arn:aws:iam::254766567737:role/cloud_connectors",
				ResourceID:    "resource-id",
			},
			params: GCPIdentityFederationParams{
				Audience:             testWIIAudience,
				ServiceAccountEmail:  testWIIServiceAccount,
				IdentityFederationID: "identity-federation-id",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			issuer := testhelper.NewFakeWII(t)
			gcp := newFakeGCP(t)
			ctx := context.WithValue(t.Context(), oauth2.HTTPClient, gcp.client(t))

			provider := &GoogleAuthProvider{}
			opts, err := provider.FindIdentityFederationCredentials(ctx, tt.ccConfig, tt.params)
			require.NoError(t, err)

			// A GCP API call made with the options carries the access token of the service account.
			assert.Equal(t, "Bearer gcp-service-account-token", gcp.callAPI(t, opts...))

			// GCP STS receives the token of the workload identity issuer, for the pool provider.
			exchanges, impersonated := gcp.recorded()
			require.Len(t, exchanges, 1)
			assert.Equal(t, "urn:ietf:params:oauth:grant-type:token-exchange", exchanges[0].Get("grant_type"))
			assert.Equal(t, testWIIAudience, exchanges[0].Get("audience"))
			assert.Equal(t, wiiGCPSubjectTokenType, exchanges[0].Get("subject_token_type"))
			assert.Equal(t, testhelper.FakeWIIToken, exchanges[0].Get("subject_token"))
			assert.Equal(t, []string{testWIIServiceAccount + ":generateAccessToken"}, impersonated)

			requests := issuer.Requests()
			require.Len(t, requests, 1)
			assert.Equal(t, "/token", requests[0].Path)
			assert.Equal(t, testWIIAudience, requests[0].Audience)
			assert.True(t, requests[0].ClientCert, "the token request must present the client certificate")
		})
	}
}

func TestGoogleAuthProvider_FindIdentityFederationCredentials_Errors(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		params  GCPIdentityFederationParams
		wantErr string
	}{
		{
			name:    "without workload identity the flow through the AWS role is used",
			params:  GCPIdentityFederationParams{Audience: testWIIAudience, ServiceAccountEmail: testWIIServiceAccount},
			wantErr: "JWTFilePath is required",
		},
		{
			name: "workload identity without the client certificate",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:  "https://issuer.example",
				identityfederation.WIISSLKeyFileEnvVar: "/wii/client.key",
			},
			params:  GCPIdentityFederationParams{Audience: testWIIAudience, ServiceAccountEmail: testWIIServiceAccount},
			wantErr: "WORKLOAD_IDENTITY_SSL_CERT_FILE and WORKLOAD_IDENTITY_SSL_KEY_FILE must be set",
		},
		{
			name: "workload identity without the client key",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:   "https://issuer.example",
				identityfederation.WIISSLCertFileEnvVar: "/wii/client.crt",
			},
			params:  GCPIdentityFederationParams{Audience: testWIIAudience, ServiceAccountEmail: testWIIServiceAccount},
			wantErr: "WORKLOAD_IDENTITY_SSL_CERT_FILE and WORKLOAD_IDENTITY_SSL_KEY_FILE must be set",
		},
		{
			name: "workload identity without an audience",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:   "https://issuer.example",
				identityfederation.WIISSLCertFileEnvVar: "/wii/client.crt",
				identityfederation.WIISSLKeyFileEnvVar:  "/wii/client.key",
			},
			params:  GCPIdentityFederationParams{ServiceAccountEmail: testWIIServiceAccount},
			wantErr: "Audience is required",
		},
		{
			name: "workload identity with an issuer URL that is not https",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:   "http://issuer.example",
				identityfederation.WIISSLCertFileEnvVar: "/wii/client.crt",
				identityfederation.WIISSLKeyFileEnvVar:  "/wii/client.key",
			},
			params:  GCPIdentityFederationParams{Audience: testWIIAudience, ServiceAccountEmail: testWIIServiceAccount},
			wantErr: "must use the https scheme",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testhelper.ClearWIIEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			provider := &GoogleAuthProvider{}
			opts, err := provider.FindIdentityFederationCredentials(t.Context(), config.CloudConnectorsConfig{}, tt.params)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Nil(t, opts)
		})
	}
}

// fakeGCP stands in for the GCP STS token endpoint, the IAM credentials endpoint and a GCP API.
// It records the token exchange requests and the service accounts that were impersonated.
type fakeGCP struct {
	srv *httptest.Server

	mu           sync.Mutex
	exchanges    []url.Values
	impersonated []string
}

func newFakeGCP(t *testing.T) *fakeGCP {
	t.Helper()

	const impersonationPrefix = "/v1/projects/-/serviceAccounts/"
	g := &fakeGCP{}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			g.mu.Lock()
			g.exchanges = append(g.exchanges, r.PostForm)
			g.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":      "gcp-federated-token",
				"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
				"token_type":        "Bearer",
				"expires_in":        3600,
			})
		case strings.HasPrefix(r.URL.Path, impersonationPrefix):
			if r.Header.Get("Authorization") != "Bearer gcp-federated-token" {
				http.Error(w, "impersonation must use the federated token", http.StatusUnauthorized)
				return
			}
			g.mu.Lock()
			g.impersonated = append(g.impersonated, strings.TrimPrefix(r.URL.Path, impersonationPrefix))
			g.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{
				"accessToken": "gcp-service-account-token",
				"expireTime":  time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		case r.URL.Path == "/api":
			// Echo the credentials of the call, so the test can see which token was used.
			_ = json.NewEncoder(w).Encode(map[string]string{"authorization": r.Header.Get("Authorization")})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

// client returns an HTTP client that sends the requests for the GCP token endpoints to the fake.
func (g *fakeGCP) client(t *testing.T) *http.Client {
	t.Helper()

	target, err := url.Parse(g.srv.URL)
	require.NoError(t, err)
	return &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "sts.googleapis.com", "iamcredentials.googleapis.com":
		default:
			return nil, fmt.Errorf("unexpected request to %s", r.URL.Host)
		}
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})}
}

// callAPI makes a GCP API call with the client options, and returns the Authorization header the API received.
func (g *fakeGCP) callAPI(t *testing.T, opts ...option.ClientOption) string {
	t.Helper()

	client, _, err := htransport.NewClient(t.Context(), opts...)
	require.NoError(t, err)
	resp, err := client.Get(g.srv.URL + "/api")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var body struct {
		Authorization string `json:"authorization"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	return body.Authorization
}

func (g *fakeGCP) recorded() (exchanges []url.Values, impersonated []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]url.Values(nil), g.exchanges...), append([]string(nil), g.impersonated...)
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
