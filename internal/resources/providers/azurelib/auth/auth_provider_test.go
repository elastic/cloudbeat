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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/elastic/beats/v7/x-pack/libbeat/common/identityfederation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
)

const (
	testTenantID    = "00000000-0000-0000-0000-000000000000"
	testClientID    = "00000000-0000-0000-0000-000000000001"
	testLegacyToken = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.signature"
)

func TestAzureAuthProvider_FindClientAssertionCredentials(t *testing.T) {
	tests := []struct {
		name string
		// legacyToken sets CLOUD_CONNECTORS_ID_TOKEN_FILE to a file with the legacy token.
		legacyToken bool
		// workloadIdentity starts a workload identity issuer and sets the WORKLOAD_IDENTITY_* variables.
		workloadIdentity bool
		wantAssertion    string
	}{
		{
			name:          "legacy token file",
			legacyToken:   true,
			wantAssertion: testLegacyToken,
		},
		{
			name:             "workload identity",
			workloadIdentity: true,
			wantAssertion:    testhelper.FakeWIIToken,
		},
		{
			name:             "workload identity takes priority over the legacy token file",
			legacyToken:      true,
			workloadIdentity: true,
			wantAssertion:    testhelper.FakeWIIToken,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testhelper.ClearWIIEnv(t)
			t.Setenv(config.CloudConnectorsJWTPathEnvVar, "")
			if tt.legacyToken {
				t.Setenv(config.CloudConnectorsJWTPathEnvVar, testhelper.WriteTempFile(t, "jwt.token", []byte(testLegacyToken)))
			}
			var issuer *testhelper.FakeWII
			if tt.workloadIdentity {
				issuer = testhelper.NewFakeWII(t)
			}
			entra := newFakeEntra(t)

			provider := &AzureAuthProvider{}
			cred, err := provider.FindClientAssertionCredentials(testTenantID, testClientID, entra.options())
			require.NoError(t, err)

			token, err := cred.GetToken(t.Context(), policy.TokenRequestOptions{
				Scopes: []string{"https://management.azure.com/.default"},
			})
			require.NoError(t, err)
			assert.Equal(t, "azure-access-token", token.Token)

			// Entra receives the token of the selected flow as the client assertion.
			assert.Equal(t, []string{tt.wantAssertion}, entra.Assertions())

			if tt.workloadIdentity {
				requests := issuer.Requests()
				require.Len(t, requests, 1)
				assert.Equal(t, "/token", requests[0].Path)
				assert.Equal(t, wiiEntraAudience, requests[0].Audience)
				assert.True(t, requests[0].ClientCert, "the token request must present the client certificate")
			}
		})
	}
}

func TestAzureAuthProvider_FindClientAssertionCredentials_Errors(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "no token source",
			wantErr: "CLOUD_CONNECTORS_ID_TOKEN_FILE is required",
		},
		{
			name: "workload identity without the client certificate",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:  "https://issuer.example",
				identityfederation.WIISSLKeyFileEnvVar: "/wii/client.key",
			},
			wantErr: "WORKLOAD_IDENTITY_SSL_CERT_FILE and WORKLOAD_IDENTITY_SSL_KEY_FILE must be set",
		},
		{
			name: "workload identity without the client key",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:   "https://issuer.example",
				identityfederation.WIISSLCertFileEnvVar: "/wii/client.crt",
			},
			wantErr: "WORKLOAD_IDENTITY_SSL_CERT_FILE and WORKLOAD_IDENTITY_SSL_KEY_FILE must be set",
		},
		{
			name: "workload identity with an issuer URL that is not https",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:   "http://issuer.example",
				identityfederation.WIISSLCertFileEnvVar: "/wii/client.crt",
				identityfederation.WIISSLKeyFileEnvVar:  "/wii/client.key",
			},
			wantErr: "must use the https scheme",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testhelper.ClearWIIEnv(t)
			t.Setenv(config.CloudConnectorsJWTPathEnvVar, "")
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			provider := &AzureAuthProvider{}
			cred, err := provider.FindClientAssertionCredentials(testTenantID, testClientID, nil)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Nil(t, cred)
		})
	}
}

// fakeEntra is a Microsoft Entra token endpoint that records the client assertion of each token request.
type fakeEntra struct {
	srv *httptest.Server

	mu         sync.Mutex
	assertions []string
}

func newFakeEntra(t *testing.T) *fakeEntra {
	t.Helper()

	e := &fakeEntra{}
	tenantPath := "/" + testTenantID
	e.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case tenantPath + "/v2.0/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 e.srv.URL + tenantPath + "/v2.0",
				"authorization_endpoint": e.srv.URL + tenantPath + "/oauth2/v2.0/authorize",
				"token_endpoint":         e.srv.URL + tenantPath + "/oauth2/v2.0/token",
			})
		case tenantPath + "/oauth2/v2.0/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if r.PostForm.Get("client_id") != testClientID ||
				r.PostForm.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
				http.Error(w, "unexpected client assertion request", http.StatusBadRequest)
				return
			}
			e.mu.Lock()
			e.assertions = append(e.assertions, r.PostForm.Get("client_assertion"))
			e.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "azure-access-token",
				"token_type":   "Bearer",
				"expires_in":   3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(e.srv.Close)
	return e
}

// options makes the credential talk to the fake endpoint instead of Microsoft Entra.
func (e *fakeEntra) options() *azidentity.ClientAssertionCredentialOptions {
	return &azidentity.ClientAssertionCredentialOptions{
		ClientOptions: azcore.ClientOptions{
			Cloud:     cloud.Configuration{ActiveDirectoryAuthorityHost: e.srv.URL + "/"},
			Transport: e.srv.Client(),
		},
		DisableInstanceDiscovery: true,
	}
}

func (e *fakeEntra) Assertions() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.assertions...)
}

func TestReadJWTFromFile(t *testing.T) {
	tests := []struct {
		name        string
		setupFile   func() string
		expectError bool
		errorMsg    string
		expectedJWT string
	}{
		{
			name: "Should successfully read valid JWT",
			setupFile: func() string {
				tempDir := t.TempDir()
				jwtFile := filepath.Join(tempDir, "jwt.token")
				jwt := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.signature"
				require.NoError(t, os.WriteFile(jwtFile, []byte(jwt), 0644))
				return jwtFile
			},
			expectError: false,
			expectedJWT: "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.signature",
		},
		{
			name: "Should fail when file does not exist",
			setupFile: func() string {
				return "/path/that/does/not/exist/jwt.token"
			},
			expectError: true,
			errorMsg:    "reading JWT file",
		},
		{
			name: "Should fail when file is empty",
			setupFile: func() string {
				tempDir := t.TempDir()
				jwtFile := filepath.Join(tempDir, "empty.token")
				require.NoError(t, os.WriteFile(jwtFile, []byte(""), 0644))
				return jwtFile
			},
			expectError: true,
			errorMsg:    "is empty",
		},
		{
			name: "Should fail when JWT format is invalid",
			setupFile: func() string {
				tempDir := t.TempDir()
				jwtFile := filepath.Join(tempDir, "invalid.token")
				require.NoError(t, os.WriteFile(jwtFile, []byte("invalid.jwt"), 0644))
				return jwtFile
			},
			expectError: true,
			errorMsg:    "invalid JWT in",
		},
		{
			name: "Should trim whitespace from JWT",
			setupFile: func() string {
				tempDir := t.TempDir()
				jwtFile := filepath.Join(tempDir, "jwt_with_whitespace.token")
				jwt := "  eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.signature  \n"
				require.NoError(t, os.WriteFile(jwtFile, []byte(jwt), 0644))
				return jwtFile
			},
			expectError: false,
			expectedJWT: "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.signature",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jwtFile := tt.setupFile()

			jwt, err := identityfederation.AzureReadJWT(jwtFile)

			if tt.expectError {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errorMsg)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expectedJWT, jwt)
			}
		})
	}
}
