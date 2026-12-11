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

package awslib

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"

	libbeataws "github.com/elastic/beats/v7/x-pack/libbeat/common/aws"
	"github.com/elastic/beats/v7/x-pack/libbeat/common/identityfederation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
)

const (
	testRemoteRoleARN = "arn:aws:iam::111111111111:role/ElasticCloudConnectorsRole-test"
	testGlobalRoleARN = "arn:aws:iam::254766567737:role/cloud_connectors"
	testLegacyToken   = "legacy-header.legacy-payload.legacy-signature"
)

func TestInitializeAWSConfigCloudConnectors_WorkloadIdentity(t *testing.T) {
	tests := []struct {
		name string
		// legacyEnv also sets the IRSA and OIDC variables, which Workload Identity must override.
		legacyEnv bool
	}{
		{name: "only workload identity configured"},
		{name: "workload identity takes priority over IRSA and OIDC", legacyEnv: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateAWSEnv(t)
			stsAPI := newFakeSTS(t)
			issuer := testhelper.NewFakeWII(t)

			if tt.legacyEnv {
				tokenFile := testhelper.WriteTempFile(t, "legacy.jwt", []byte(testLegacyToken))
				t.Setenv(identityfederation.AWSIRSATokenFileEnvVar, tokenFile)
				t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::254766567737:role/local")
				t.Setenv(identityfederation.AWSIDTokenFileEnvVar, tokenFile)
			}

			awsConfig, err := InitializeAWSConfigCloudConnectors(t.Context(), config.AwsConfig{
				Cred: libbeataws.ConfigAWS{
					RoleArn:    testRemoteRoleARN,
					ExternalID: "external-id",
				},
				CloudConnectors: true,
				CloudConnectorsConfig: config.CloudConnectorsConfig{
					GlobalRoleARN: testGlobalRoleARN,
					ResourceID:    "resource-id",
				},
			})
			require.NoError(t, err)

			creds, err := awsConfig.Credentials.Retrieve(t.Context())
			require.NoError(t, err)
			assert.Equal(t, "AssumeRoleWithWebIdentity-key", creds.AccessKeyID)

			// One call, straight to the customer's role: no Elastic global role, no external ID.
			calls := stsAPI.Calls()
			require.Len(t, calls, 1)
			assert.Equal(t, "AssumeRoleWithWebIdentity", calls[0].Get("Action"))
			assert.Equal(t, testRemoteRoleARN, calls[0].Get("RoleArn"))
			assert.Equal(t, "cloudbeat-remote-role", calls[0].Get("RoleSessionName"))
			assert.Equal(t, testhelper.FakeWIIToken, calls[0].Get("WebIdentityToken"))
			assert.False(t, calls[0].Has("ExternalId"))

			requests := issuer.Requests()
			require.Len(t, requests, 1)
			assert.Equal(t, "/token", requests[0].Path)
			assert.Equal(t, wiiSTSAudience, requests[0].Audience)
			assert.True(t, requests[0].ClientCert, "the token request must present the client certificate")
		})
	}
}

func TestInitializeAWSConfigCloudConnectors_OIDCWithoutWorkloadIdentity(t *testing.T) {
	isolateAWSEnv(t)
	stsAPI := newFakeSTS(t)
	t.Setenv(identityfederation.AWSIDTokenFileEnvVar, testhelper.WriteTempFile(t, "legacy.jwt", []byte(testLegacyToken)))

	awsConfig, err := InitializeAWSConfigCloudConnectors(t.Context(), config.AwsConfig{
		Cred: libbeataws.ConfigAWS{
			RoleArn:    testRemoteRoleARN,
			ExternalID: "external-id",
		},
		CloudConnectors: true,
		CloudConnectorsConfig: config.CloudConnectorsConfig{
			GlobalRoleARN: testGlobalRoleARN,
			ResourceID:    "resource-id",
		},
	})
	require.NoError(t, err)

	creds, err := awsConfig.Credentials.Retrieve(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "AssumeRole-key", creds.AccessKeyID)

	calls := stsAPI.Calls()
	require.Len(t, calls, 2)
	assert.Equal(t, "AssumeRoleWithWebIdentity", calls[0].Get("Action"))
	assert.Equal(t, testGlobalRoleARN, calls[0].Get("RoleArn"))
	assert.Equal(t, testLegacyToken, calls[0].Get("WebIdentityToken"))
	assert.Equal(t, "AssumeRole", calls[1].Get("Action"))
	assert.Equal(t, testRemoteRoleARN, calls[1].Get("RoleArn"))
	assert.Equal(t, "resource-id-external-id", calls[1].Get("ExternalId"))
}

func TestInitializeAWSConfigCloudConnectors_Errors(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		roleARN string
		wantErr string
	}{
		{
			name:    "no authentication method",
			roleARN: testRemoteRoleARN,
			wantErr: "no authentication method available",
		},
		{
			name: "workload identity without the client certificate",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:  "https://issuer.example",
				identityfederation.WIISSLKeyFileEnvVar: "/wii/client.key",
			},
			roleARN: testRemoteRoleARN,
			wantErr: "WORKLOAD_IDENTITY_SSL_CERT_FILE and WORKLOAD_IDENTITY_SSL_KEY_FILE must be set",
		},
		{
			name: "workload identity without the client key",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:   "https://issuer.example",
				identityfederation.WIISSLCertFileEnvVar: "/wii/client.crt",
			},
			roleARN: testRemoteRoleARN,
			wantErr: "WORKLOAD_IDENTITY_SSL_CERT_FILE and WORKLOAD_IDENTITY_SSL_KEY_FILE must be set",
		},
		{
			name: "workload identity without a role",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:   "https://issuer.example",
				identityfederation.WIISSLCertFileEnvVar: "/wii/client.crt",
				identityfederation.WIISSLKeyFileEnvVar:  "/wii/client.key",
			},
			wantErr: "role_arn is required",
		},
		{
			name: "workload identity with an issuer URL that is not https",
			env: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:   "http://issuer.example",
				identityfederation.WIISSLCertFileEnvVar: "/wii/client.crt",
				identityfederation.WIISSLKeyFileEnvVar:  "/wii/client.key",
			},
			roleARN: testRemoteRoleARN,
			wantErr: "must use the https scheme",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateAWSEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			_, err := InitializeAWSConfigCloudConnectors(t.Context(), config.AwsConfig{
				Cred:            libbeataws.ConfigAWS{RoleArn: tt.roleARN},
				CloudConnectors: true,
			})
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// isolateAWSEnv keeps the test away from the AWS and identity federation settings of the machine it runs on.
func isolateAWSEnv(t *testing.T) {
	t.Helper()

	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("AWS_CONFIG_FILE", missing)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", missing)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_REGION", "us-east-1")
	for _, name := range []string{
		"AWS_PROFILE",
		"AWS_ROLE_ARN",
		"AWS_ENDPOINT_URL",
		"AWS_ENDPOINT_URL_STS",
		identityfederation.AWSIRSATokenFileEnvVar,
		identityfederation.AWSIDTokenFileEnvVar,
	} {
		t.Setenv(name, "")
	}
	testhelper.ClearWIIEnv(t)
}

// fakeSTS answers AssumeRole and AssumeRoleWithWebIdentity and records the parameters of each call.
// The access key it returns names the action, so a test can tell which call produced the credentials.
type fakeSTS struct {
	mu    sync.Mutex
	calls []url.Values
}

func newFakeSTS(t *testing.T) *fakeSTS {
	t.Helper()

	f := &fakeSTS{}
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ENDPOINT_URL_STS", srv.URL)
	return f
}

func (f *fakeSTS) Calls() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values(nil), f.calls...)
}

func (f *fakeSTS) handle(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, r.PostForm)
	f.mu.Unlock()

	action := r.PostForm.Get("Action")
	if action != "AssumeRole" && action != "AssumeRoleWithWebIdentity" {
		http.Error(w, "unexpected action "+action, http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "text/xml")
	_, _ = fmt.Fprintf(w, `<%[1]sResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <%[1]sResult>
    <Credentials>
      <AccessKeyId>%[1]s-key</AccessKeyId>
      <SecretAccessKey>secret</SecretAccessKey>
      <SessionToken>session</SessionToken>
      <Expiration>%[2]s</Expiration>
    </Credentials>
  </%[1]sResult>
  <ResponseMetadata><RequestId>test</RequestId></ResponseMetadata>
</%[1]sResponse>`, action, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
}
