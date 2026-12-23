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

package benchmark

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/smithy-go"
	libbeataws "github.com/elastic/beats/v7/x-pack/libbeat/common/aws"
	"github.com/elastic/beats/v7/x-pack/libbeat/common/identityfederation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/dataprovider/providers/cloud"
	"github.com/elastic/cloudbeat/internal/infra/clog"
	"github.com/elastic/cloudbeat/internal/resources/fetching"
	"github.com/elastic/cloudbeat/internal/resources/fetching/registry"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

func TestAWS_Initialize(t *testing.T) {
	testhelper.SkipLong(t)

	tests := []struct {
		name             string
		envsVars         map[string]string
		identityProvider awslib.IdentityProviderGetter
		cfg              config.Config
		want             []string
		wantErr          string
	}{
		{
			name:    "nothing initialized",
			wantErr: "aws identity provider is uninitialized",
		},
		{
			name:             "identity provider error",
			identityProvider: mockAwsIdentityProvider(errors.New("some error")),
			wantErr:          "some error",
		},
		{
			// TODO: this doesn't finish instantly because there is code in MultiRegionClientFactory that is not initialized lazily
			name:             "no error",
			identityProvider: mockAwsIdentityProvider(nil),
			want: []string{
				fetching.IAMType,
				fetching.KmsType,
				fetching.TrailType,
				fetching.AwsMonitoringType,
				fetching.EC2NetworkingType,
				fetching.RdsType,
				fetching.S3Type,
			},
		},
		{
			name: "cloud connectors irsa",
			envsVars: map[string]string{
				identityfederation.AWSIRSATokenFileEnvVar: "/abc",
				"AWS_REGION":   "eu-west-1",
				"AWS_ROLE_ARN": "arn:aws:iam::111111111111:role/localrole",
			},
			cfg: config.Config{
				Benchmark: "cis_aws",
				CloudConfig: config.CloudConfig{
					Aws: config.AwsConfig{
						AccountType:     config.SingleAccount,
						Cred:            libbeataws.ConfigAWS{},
						CloudConnectors: true,
						CloudConnectorsConfig: config.CloudConnectorsConfig{
							LocalRoleARN:  "abc123",
							GlobalRoleARN: "abc456",
							ResourceID:    "abc789",
						},
					},
				},
			},
			identityProvider: func() awslib.IdentityProviderGetter {
				cfgMatcher := mock.MatchedBy(func(cfg aws.Config) bool {
					c, is := cfg.Credentials.(*aws.CredentialsCache)
					if !is {
						return false
					}
					return c.IsCredentialsProvider(&stscreds.AssumeRoleProvider{})
				})
				identityProvider := &awslib.MockIdentityProviderGetter{}
				identityProvider.EXPECT().GetIdentity(mock.Anything, cfgMatcher).Return(
					&cloud.Identity{
						Account: "test-account",
					},
					nil,
				)

				return identityProvider
			}(),
			want: []string{
				fetching.IAMType,
				fetching.KmsType,
				fetching.TrailType,
				fetching.AwsMonitoringType,
				fetching.EC2NetworkingType,
				fetching.RdsType,
				fetching.S3Type,
			},
		},
		{
			name:     "cloud connectors id token",
			envsVars: map[string]string{identityfederation.AWSIDTokenFileEnvVar: "/abc"},
			cfg: config.Config{
				Benchmark: "cis_aws",
				CloudConfig: config.CloudConfig{
					Aws: config.AwsConfig{
						AccountType:     config.SingleAccount,
						Cred:            libbeataws.ConfigAWS{},
						CloudConnectors: true,
						CloudConnectorsConfig: config.CloudConnectorsConfig{
							GlobalRoleARN: "abc456",
							ResourceID:    "abc789",
						},
					},
				},
			},
			identityProvider: func() awslib.IdentityProviderGetter {
				cfgMatcher := mock.MatchedBy(func(cfg aws.Config) bool {
					c, is := cfg.Credentials.(*aws.CredentialsCache)
					if !is {
						return false
					}
					return c.IsCredentialsProvider(&stscreds.AssumeRoleProvider{})
				})
				identityProvider := &awslib.MockIdentityProviderGetter{}
				identityProvider.EXPECT().GetIdentity(mock.Anything, cfgMatcher).Return(
					&cloud.Identity{
						Account: "test-account",
					},
					nil,
				)

				return identityProvider
			}(),
			want: []string{
				fetching.IAMType,
				fetching.KmsType,
				fetching.TrailType,
				fetching.AwsMonitoringType,
				fetching.EC2NetworkingType,
				fetching.RdsType,
				fetching.S3Type,
			},
		},
		{
			name: "cloud connectors workload identity",
			envsVars: map[string]string{
				identityfederation.WIIIssuerURLEnvVar:   "https://workload-identity-issuer.example",
				identityfederation.WIISSLCertFileEnvVar: "/abc.crt",
				identityfederation.WIISSLKeyFileEnvVar:  "/abc.key",
			},
			cfg: config.Config{
				Benchmark: "cis_aws",
				CloudConfig: config.CloudConfig{
					Aws: config.AwsConfig{
						AccountType: config.SingleAccount,
						Cred: libbeataws.ConfigAWS{
							RoleArn: "arn:aws:iam::111111111111:role/remoterole",
						},
						CloudConnectors: true,
					},
				},
			},
			identityProvider: func() awslib.IdentityProviderGetter {
				cfgMatcher := mock.MatchedBy(func(cfg aws.Config) bool {
					c, is := cfg.Credentials.(*aws.CredentialsCache)
					if !is {
						return false
					}
					return c.IsCredentialsProvider(&stscreds.WebIdentityRoleProvider{})
				})
				identityProvider := &awslib.MockIdentityProviderGetter{}
				identityProvider.EXPECT().GetIdentity(mock.Anything, cfgMatcher).Return(
					&cloud.Identity{
						Account: "test-account",
					},
					nil,
				)

				return identityProvider
			}(),
			want: []string{
				fetching.IAMType,
				fetching.KmsType,
				fetching.TrailType,
				fetching.AwsMonitoringType,
				fetching.EC2NetworkingType,
				fetching.RdsType,
				fetching.S3Type,
			},
		},
		{
			name: "no credential cache in non cloud connectors setup",
			cfg: config.Config{
				Benchmark: "cis_aws",
				CloudConfig: config.CloudConfig{
					Aws: config.AwsConfig{
						AccountType: config.SingleAccount,
						Cred: libbeataws.ConfigAWS{
							AccessKeyID:     "keyid",
							SecretAccessKey: "key",
						},
						CloudConnectors: false,
					},
				},
			},
			identityProvider: func() awslib.IdentityProviderGetter {
				cfgMatcher := mock.MatchedBy(func(cfg aws.Config) bool {
					_, is := cfg.Credentials.(credentials.StaticCredentialsProvider)
					return is
				})
				identityProvider := &awslib.MockIdentityProviderGetter{}
				identityProvider.EXPECT().GetIdentity(mock.Anything, cfgMatcher).Return(
					&cloud.Identity{
						Account: "test-account",
					},
					nil,
				)

				return identityProvider
			}(),
			want: []string{
				fetching.IAMType,
				fetching.KmsType,
				fetching.TrailType,
				fetching.AwsMonitoringType,
				fetching.EC2NetworkingType,
				fetching.RdsType,
				fetching.S3Type,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// t.Parallel() // cannot be used with t.Setenv
			for k, v := range tt.envsVars {
				t.Setenv(k, v)
			}

			testInitialize(t, &AWS{
				IdentityProvider: tt.identityProvider,
				StatusHandler:    statushandler.NewMockStatusHandlerAPI(t),
				RegionResolver:   nil,
				newFetchers:      nil,
			}, &tt.cfg, tt.wantErr, tt.want)
		})
	}
}

func regionsTestConfig(regions []string) *config.Config {
	return &config.Config{
		Benchmark: "cis_aws",
		CloudConfig: config.CloudConfig{
			Aws: config.AwsConfig{
				AccountType: config.SingleAccount,
				Cred: libbeataws.ConfigAWS{
					AccessKeyID:     "keyid",
					SecretAccessKey: "key",
					DefaultRegion:   "us-east-1",
				},
				Regions: regions,
			},
		},
	}
}

func fakeRegionLookup(enabled ...string) func(context.Context, aws.Config) ([]string, error) {
	return func(context.Context, aws.Config) ([]string, error) {
		return enabled, nil
	}
}

// regionNotEnabledLookup fails every lookup the way EC2 answers from a region
// that is not enabled for the account.
func regionNotEnabledLookup(context.Context, aws.Config) ([]string, error) {
	return nil, &smithy.GenericAPIError{Code: "AuthFailure", Message: "AWS was not able to validate the provided access credentials"}
}

func TestAWS_Initialize_RegionNotEnabledIsDegraded(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")

	sh := statushandler.NewMockStatusHandlerAPI(t)
	var degraded []string
	sh.EXPECT().Degraded(mock.Anything).Run(func(msg string) {
		degraded = append(degraded, msg)
	}).Return()

	// A region not enabled for the account is unusable.
	a := &AWS{
		IdentityProvider: mockAwsIdentityProvider(nil),
		StatusHandler:    sh,
		RegionResolver:   awslib.NewRegionResolverWithLookup(regionNotEnabledLookup),
		newFetchers: func(context.Context, *clog.Logger, aws.Config, chan fetching.ResourceInfo, *cloud.Identity, statushandler.StatusHandlerAPI, awslib.ResolvedRegions) registry.FetchersMap {
			t.Fatal("fetchers must not be built when no configured region is usable")
			return nil
		},
	}

	reg, _, _, err := a.initialize(t.Context(), testhelper.NewLogger(t), regionsTestConfig([]string{"af-south-1"}), make(chan fetching.ResourceInfo))
	require.NoError(t, err)
	defer reg.Stop()

	reg.Update(t.Context())
	assert.Empty(t, reg.Keys())
	require.Len(t, degraded, 1)
	assert.Contains(t, degraded[0], "af-south-1: region not enabled")
}

func TestAWS_Initialize_NoUsableRegionsIsDegraded(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")

	sh := statushandler.NewMockStatusHandlerAPI(t)
	var degraded []string
	sh.EXPECT().Degraded(mock.Anything).Run(func(msg string) {
		degraded = append(degraded, msg)
	}).Return()

	a := &AWS{
		IdentityProvider: mockAwsIdentityProvider(nil),
		StatusHandler:    sh,
		RegionResolver:   awslib.NewRegionResolverWithLookup(fakeRegionLookup("eu-west-1")),
		newFetchers: func(context.Context, *clog.Logger, aws.Config, chan fetching.ResourceInfo, *cloud.Identity, statushandler.StatusHandlerAPI, awslib.ResolvedRegions) registry.FetchersMap {
			t.Fatal("fetchers must not be built when no configured region is usable")
			return nil
		},
	}

	reg, _, _, err := a.initialize(t.Context(), testhelper.NewLogger(t), regionsTestConfig([]string{"xx-fake-1"}), make(chan fetching.ResourceInfo))
	require.NoError(t, err)
	defer reg.Stop()

	// The fetching manager resets the status at the start of every cycle and
	// then calls Update, so the degraded status must be sent on every Update.
	reg.Update(t.Context())
	assert.Empty(t, reg.Keys())
	require.Len(t, degraded, 1)
	assert.Contains(t, degraded[0], "xx-fake-1")

	reg.Update(t.Context())
	assert.Empty(t, reg.Keys())
	require.Len(t, degraded, 2)
	assert.Contains(t, degraded[1], "xx-fake-1")
}

func TestAWS_Initialize_AppliesConfiguredRegions(t *testing.T) {
	tests := []struct {
		name   string
		lookup func(context.Context, aws.Config) ([]string, error)
		want   awslib.ResolvedRegions
	}{
		{
			name:   "verified",
			lookup: fakeRegionLookup("eu-west-1", "us-east-1"),
			want:   awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: false},
		},
		{
			name:   "lookup denied",
			lookup: regionLookupDenied,
			want:   awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AWS_REGION", "us-east-1")

			var (
				gotCfg     aws.Config
				gotRegions awslib.ResolvedRegions
				called     bool
			)
			sh := statushandler.NewMockStatusHandlerAPI(t)
			a := &AWS{
				IdentityProvider: mockAwsIdentityProvider(nil),
				StatusHandler:    sh,
				RegionResolver:   awslib.NewRegionResolverWithLookup(tt.lookup),
				newFetchers: func(_ context.Context, _ *clog.Logger, cfg aws.Config, _ chan fetching.ResourceInfo, _ *cloud.Identity, _ statushandler.StatusHandlerAPI, regions awslib.ResolvedRegions) registry.FetchersMap {
					called = true
					gotCfg = cfg
					gotRegions = regions
					return registry.FetchersMap{}
				},
			}

			reg, _, _, err := a.initialize(t.Context(), testhelper.NewLogger(t), regionsTestConfig([]string{"eu-west-1"}), make(chan fetching.ResourceInfo))
			require.NoError(t, err)
			defer reg.Stop()

			require.True(t, called)
			assert.Equal(t, "eu-west-1", gotCfg.Region)
			assert.Equal(t, tt.want, gotRegions)

			reg.Update(t.Context())
			sh.AssertNotCalled(t, "Degraded", mock.Anything)
		})
	}
}

// regionLookupDenied fails every lookup the way EC2 answers when IAM or an SCP
// denies DescribeRegions.
func regionLookupDenied(context.Context, aws.Config) ([]string, error) {
	return nil, &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "You are not authorized to perform this operation."}
}
