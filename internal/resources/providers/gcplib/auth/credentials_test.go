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
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
)

const (
	saCredentialsJSON       = `{ "client_id": "test" }`
	saFilePath              = "sa-credentials.json"
	testProjectId           = "test-project"
	testParentProjectId     = "projects/test-project"
	testOrgId               = "test-organization"
	testParentOrgId         = "organizations/test-organization"
	testServiceAccountEmail = "test-sa@test-project.iam.gserviceaccount.com"
	testAudience            = "//iam.googleapis.com/projects/123456/locations/global/workloadIdentityPools/test-pool/providers/test-provider"
)

func TestGetGcpClientConfig(t *testing.T) {
	f := createServiceAccountFile(t)
	defer func() {
		require.NoError(t, os.Remove(f.Name()))
	}()

	tests := []struct {
		name         string
		cfg          []config.GcpConfig
		authProvider GoogleAuthProviderAPI
		want         []*GcpFactoryConfig
		wantErr      bool
	}{
		{
			name: "Should return a GcpClientConfig using SA credentials file path",
			cfg: []config.GcpConfig{
				{
					AccountType: config.SingleAccount,
					ProjectId:   testProjectId,
					GcpClientOpt: config.GcpClientOpt{
						CredentialsFilePath: saFilePath,
					},
				},
				{
					AccountType:    config.OrganizationAccount,
					OrganizationId: testOrgId,
					GcpClientOpt: config.GcpClientOpt{
						CredentialsFilePath: saFilePath,
					},
				},
			},
			authProvider: mockGoogleAuthProvider(nil),
			want: []*GcpFactoryConfig{
				{
					Parent:     testParentProjectId,
					ClientOpts: []option.ClientOption{option.WithAuthCredentialsFile(option.ServiceAccount, saFilePath)},
				},
				{
					Parent:     testParentOrgId,
					ClientOpts: []option.ClientOption{option.WithAuthCredentialsFile(option.ServiceAccount, saFilePath)},
				},
			},
			wantErr: false,
		},
		{
			name: "Should return an error due to invalid SA credentials file path",
			cfg: []config.GcpConfig{
				{
					AccountType: config.SingleAccount,
					ProjectId:   testProjectId,
					GcpClientOpt: config.GcpClientOpt{
						CredentialsFilePath: "invalid path",
					},
				},
				{
					AccountType:    config.OrganizationAccount,
					OrganizationId: testOrgId,
					GcpClientOpt: config.GcpClientOpt{
						CredentialsFilePath: "invalid path",
					},
				},
			},
			authProvider: mockGoogleAuthProvider(nil),
			want:         nil,
			wantErr:      true,
		},
		{
			name: "Should return a GcpClientConfig using SA credentials json",
			cfg: []config.GcpConfig{
				{
					AccountType: config.SingleAccount,
					ProjectId:   testProjectId,
					GcpClientOpt: config.GcpClientOpt{
						CredentialsJSON: saCredentialsJSON,
					},
				},
				{
					AccountType:    config.OrganizationAccount,
					OrganizationId: testOrgId,
					GcpClientOpt: config.GcpClientOpt{
						CredentialsJSON: saCredentialsJSON,
					},
				},
			},
			authProvider: mockGoogleAuthProvider(nil),
			want: []*GcpFactoryConfig{
				{
					Parent:     testParentProjectId,
					ClientOpts: []option.ClientOption{option.WithAuthCredentialsJSON(option.ServiceAccount, []byte(saCredentialsJSON))},
				},
				{
					Parent:     testParentOrgId,
					ClientOpts: []option.ClientOption{option.WithAuthCredentialsJSON(option.ServiceAccount, []byte(saCredentialsJSON))},
				},
			},
			wantErr: false,
		},
		{
			name: "Should return an error due to invalid SA json",
			cfg: []config.GcpConfig{
				{
					AccountType: config.SingleAccount,
					ProjectId:   testProjectId,
					GcpClientOpt: config.GcpClientOpt{
						CredentialsJSON: "invalid json",
					},
				},
				{
					AccountType:    config.OrganizationAccount,
					OrganizationId: testOrgId,
					GcpClientOpt: config.GcpClientOpt{
						CredentialsJSON: "invalid json",
					},
				},
			},
			authProvider: mockGoogleAuthProvider(nil),
			want:         nil,
			wantErr:      true,
		},
		{
			name: "Should return client options with both credentials_file_path and credentials_json",
			cfg: []config.GcpConfig{
				{
					AccountType: config.SingleAccount,
					ProjectId:   testProjectId,
					GcpClientOpt: config.GcpClientOpt{
						CredentialsFilePath: saFilePath,
						CredentialsJSON:     saCredentialsJSON,
					},
				},
				{
					AccountType:    config.OrganizationAccount,
					OrganizationId: testOrgId,
					GcpClientOpt: config.GcpClientOpt{
						CredentialsFilePath: saFilePath,
						CredentialsJSON:     saCredentialsJSON,
					},
				},
			},
			authProvider: mockGoogleAuthProvider(nil),
			want: []*GcpFactoryConfig{
				{
					Parent: testParentProjectId,
					ClientOpts: []option.ClientOption{
						option.WithAuthCredentialsFile(option.ServiceAccount, saFilePath),
						option.WithAuthCredentialsJSON(option.ServiceAccount, []byte(saCredentialsJSON)),
					},
				},
				{
					Parent: testParentOrgId,
					ClientOpts: []option.ClientOption{
						option.WithAuthCredentialsFile(option.ServiceAccount, saFilePath),
						option.WithAuthCredentialsJSON(option.ServiceAccount, []byte(saCredentialsJSON)),
					},
				},
			},
			wantErr: false,
		},
		{
			name: "Should return nil and use application default credentials",
			cfg: []config.GcpConfig{
				{
					AccountType:  config.SingleAccount,
					ProjectId:    testProjectId,
					GcpClientOpt: config.GcpClientOpt{},
				},
				{
					AccountType:    config.OrganizationAccount,
					OrganizationId: testOrgId,
					GcpClientOpt:   config.GcpClientOpt{},
				},
			},
			authProvider: mockGoogleAuthProvider(nil),
			want: []*GcpFactoryConfig{
				{
					Parent:     testParentProjectId,
					ClientOpts: nil,
				},
				{
					Parent:     testParentOrgId,
					ClientOpts: nil,
				},
			},
			wantErr: false,
		},
		{
			name: "Should return the project id retrieved from configuration",
			cfg: []config.GcpConfig{
				{
					AccountType:  config.SingleAccount,
					ProjectId:    testProjectId,
					GcpClientOpt: config.GcpClientOpt{},
				},
				{
					AccountType:    config.OrganizationAccount,
					OrganizationId: testOrgId,
					GcpClientOpt:   config.GcpClientOpt{},
				},
			},
			authProvider: mockGoogleAuthProvider(nil),
			want: []*GcpFactoryConfig{
				{
					Parent:     testParentProjectId,
					ClientOpts: nil,
				},
				{
					Parent:     testParentOrgId,
					ClientOpts: nil,
				},
			},
			wantErr: false,
		},
		{
			name: "Should return nil due to error getting application default credentials",
			cfg: []config.GcpConfig{
				{
					AccountType:  config.SingleAccount,
					GcpClientOpt: config.GcpClientOpt{},
				},
			},
			authProvider: mockGoogleAuthProvider(errors.New("fail to retrieve ADC")),
			want:         nil,
			wantErr:      true,
		},
		{
			name: "returns an error due to missing org ID in org account type",
			cfg: []config.GcpConfig{
				{
					AccountType:  config.OrganizationAccount,
					GcpClientOpt: config.GcpClientOpt{},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name:    "returns an error due to missing/unknown account type",
			cfg:     []config.GcpConfig{{GcpClientOpt: config.GcpClientOpt{}}},
			want:    nil,
			wantErr: true,
		},
		{
			name: "Should return credentials for cloud connectors flow with single account",
			cfg: []config.GcpConfig{
				{
					AccountType: config.SingleAccount,
					ProjectId:   testProjectId,
					GcpClientOpt: config.GcpClientOpt{
						ServiceAccountEmail:  testServiceAccountEmail,
						Audience:             testAudience,
						IdentityFederationID: "test-connector-uuid",
					},
				},
			},
			authProvider: mockGoogleAuthProviderWithCloudConnectors(nil),
			want: []*GcpFactoryConfig{
				{
					Parent:     testParentProjectId,
					ClientOpts: []option.ClientOption{option.WithTokenSource(nil)},
				},
			},
			wantErr: false,
		},
		{
			name: "Should return credentials for cloud connectors flow with organization account",
			cfg: []config.GcpConfig{
				{
					AccountType:    config.OrganizationAccount,
					OrganizationId: testOrgId,
					GcpClientOpt: config.GcpClientOpt{
						ServiceAccountEmail:  testServiceAccountEmail,
						Audience:             testAudience,
						IdentityFederationID: "test-connector-uuid",
					},
				},
			},
			authProvider: mockGoogleAuthProviderWithCloudConnectors(nil),
			want: []*GcpFactoryConfig{
				{
					Parent:     testParentOrgId,
					ClientOpts: []option.ClientOption{option.WithTokenSource(nil)},
				},
			},
			wantErr: false,
		},
		{
			name: "Should return error when cloud connectors credentials fail",
			cfg: []config.GcpConfig{
				{
					AccountType: config.SingleAccount,
					ProjectId:   testProjectId,
					GcpClientOpt: config.GcpClientOpt{
						ServiceAccountEmail:  testServiceAccountEmail,
						Audience:             testAudience,
						IdentityFederationID: "test-connector-uuid",
					},
				},
			},
			authProvider: mockGoogleAuthProviderWithCloudConnectors(errors.New("failed to get cloud connectors credentials")),
			want:         nil,
			wantErr:      true,
		},
	}
	for _, tt := range tests {
		p := ConfigProvider{
			AuthProvider:   tt.authProvider,
			ParentResolver: NewDefaultParentResolver(tt.authProvider),
		}
		t.Run(tt.name, func(t *testing.T) {
			for idx, cfg := range tt.cfg {
				got, err := p.GetGcpClientConfig(t.Context(), cfg, testhelper.NewLogger(t))
				if tt.wantErr {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}

				if tt.want != nil {
					assert.Equal(t, tt.want[idx], got)
				}
				if tt.want == nil {
					assert.Nil(t, got)
				}
			}
		})
	}
}

// Creates a test sa account file to be used in the tests
func createServiceAccountFile(t *testing.T) *os.File {
	f, err := os.Create(saFilePath)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, f.Close())
	}()

	_, err = f.WriteString(saCredentialsJSON)
	require.NoError(t, err)
	return f
}

func mockGoogleAuthProvider(err error) *MockGoogleAuthProviderAPI {
	googleProviderAPI := &MockGoogleAuthProviderAPI{}
	on := googleProviderAPI.EXPECT().FindDefaultCredentials(mock.Anything)
	if err == nil {
		on.Return(
			&google.Credentials{ProjectID: testProjectId},
			nil,
		)
	} else {
		on.Return(nil, err)
	}
	return googleProviderAPI
}

func mockGoogleAuthProviderWithCloudConnectors(err error) *MockGoogleAuthProviderAPI {
	googleProviderAPI := &MockGoogleAuthProviderAPI{}
	on := googleProviderAPI.EXPECT().FindIdentityFederationCredentials(mock.Anything, mock.Anything, mock.Anything)
	if err == nil {
		on.Return(
			[]option.ClientOption{option.WithTokenSource(nil)},
			nil,
		)
	} else {
		on.Return(nil, err)
	}
	return googleProviderAPI
}

func TestCredentialsType(t *testing.T) {
	tests := []struct {
		name string
		json string
		want option.CredentialsType
	}{
		{"service account", `{"type":"service_account"}`, option.ServiceAccount},
		{"external account", `{"type":"external_account"}`, option.ExternalAccount},
		{"authorized user", `{"type":"authorized_user"}`, option.AuthorizedUser},
		{"impersonated service account", `{"type":"impersonated_service_account"}`, option.ImpersonatedServiceAccount},
		{"missing type falls back to service account", `{}`, option.ServiceAccount},
		{"unknown type falls back to service account", `{"type":"something_else"}`, option.ServiceAccount},
		{"invalid json falls back to service account", `not json`, option.ServiceAccount},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, credentialsType([]byte(tt.json)))
		})
	}
}
