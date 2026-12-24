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
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
	"github.com/aws/smithy-go/middleware"
	libbeataws "github.com/elastic/beats/v7/x-pack/libbeat/common/aws"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/dataprovider/providers/cloud"
	"github.com/elastic/cloudbeat/internal/infra/clog"
	"github.com/elastic/cloudbeat/internal/resources/fetching"
	"github.com/elastic/cloudbeat/internal/resources/fetching/preset"
	"github.com/elastic/cloudbeat/internal/resources/fetching/registry"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib/iam"
	"github.com/elastic/cloudbeat/internal/resources/utils/pointers"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

var expectedAWSSubtypes = []string{
	"123-" + fetching.IAMType,
	"123-" + fetching.KmsType,
	"123-" + fetching.TrailType,
	"123-" + fetching.AwsMonitoringType,
	"123-" + fetching.EC2NetworkingType,
	"123-" + fetching.RdsType,
	"123-" + fetching.S3Type,
	"456-" + fetching.IAMType,
	"456-" + fetching.KmsType,
	"456-" + fetching.TrailType,
	"456-" + fetching.AwsMonitoringType,
	"456-" + fetching.EC2NetworkingType,
	"456-" + fetching.RdsType,
	"456-" + fetching.S3Type,
}

func TestAWSOrg_Initialize(t *testing.T) {
	testhelper.SkipLong(t)

	tests := []struct {
		name             string
		iamProvider      iam.RoleGetter
		identityProvider awslib.IdentityProviderGetter
		accountProvider  awslib.AccountProviderAPI
		cfg              config.Config
		want             []string
		wantErr          string
	}{
		{
			name:    "nothing initialized",
			wantErr: "aws iam provider is uninitialized",
		},
		{
			name:             "account provider uninitialized",
			iamProvider:      getMockIAMRoleGetter(nil),
			identityProvider: mockAwsIdentityProviderWithCallerIdentityCall(nil),
			accountProvider:  nil,
			wantErr:          "account provider is uninitialized",
		},
		{
			name:             "identity provider error",
			iamProvider:      getMockIAMRoleGetter(nil),
			identityProvider: mockAwsIdentityProviderWithCallerIdentityCall(errors.New("some error")),
			accountProvider:  mockAccountProvider(errors.New("not this error")),
			wantErr:          "some error",
		},
		{
			name:             "account provider error",
			iamProvider:      getMockIAMRoleGetter(nil),
			identityProvider: mockAwsIdentityProviderWithCallerIdentityCall(nil),
			accountProvider:  mockAccountProvider(errors.New("some error")),
			want:             []string{},
		},
		{
			name:             "no error",
			iamProvider:      getMockIAMRoleGetter(nil),
			identityProvider: mockAwsIdentityProviderWithCallerIdentityCall(nil),
			accountProvider:  mockAccountProvider(nil),
			want:             expectedAWSSubtypes,
		},
		{
			name:             "no error, already cloudbeat-root",
			iamProvider:      getMockIAMRoleGetter(nil),
			identityProvider: mockIdentityProviderAlreadyCloudbeatRoot(),
			accountProvider:  mockAccountProvider(nil),
			want:             expectedAWSSubtypes,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			testInitialize(t, &AWSOrg{
				IAMProvider:       tt.iamProvider,
				IdentityProvider:  tt.identityProvider,
				AccountProvider:   tt.accountProvider,
				StatusHandler:     statushandler.NewMockStatusHandlerAPI(t),
				AWSCredsValidator: awslib.CredentialsValidatorNOOP,
				RoleNamesProvider: awslib.BenchmarkOrgIAMRoleNamesProvider{},
				newRegionResolver: nil,
				newOrgFetchers:    nil,
			}, &tt.cfg, tt.wantErr, tt.want)
		})
	}
}

func Test_awsOrgFetcherAccount(t *testing.T) {
	const accountID = "123456789012"
	fetchers := []string{
		fetching.IAMType,
		fetching.KmsType,
		fetching.TrailType,
		fetching.AwsMonitoringType,
		fetching.EC2NetworkingType,
		fetching.RdsType,
		fetching.S3Type,
	}
	for _, fetcher := range fetchers {
		t.Run(fetcher, func(t *testing.T) {
			key := awsOrgFetcherKey(accountID, fetcher)
			assert.Equal(t, accountID+"-"+fetcher, key)
			assert.Equal(t, accountID, awsOrgFetcherAccount(key))
		})
	}
}

func Test_getAwsAccounts(t *testing.T) {
	tests := []struct {
		name            string
		accountProvider awslib.AccountProviderAPI
		rootIdentity    cloud.Identity
		want            []cloud.Identity
		wantErr         string
	}{
		{
			name:            "error",
			accountProvider: mockAccountProvider(errors.New("some error")),
			rootIdentity:    cloud.Identity{Account: "123"},
			wantErr:         "some error",
		},
		{
			name: "success",
			accountProvider: mockAccountProviderWithIdentities([]cloud.Identity{
				{
					Account:      "123",
					AccountAlias: "alias",
				},
				{
					Account:      "456",
					AccountAlias: "alias2",
				},
			}),
			rootIdentity: cloud.Identity{
				Account: "123",
			},
			want: []cloud.Identity{
				{
					Account:      "123",
					AccountAlias: "alias",
				},
				{
					Account:      "456",
					AccountAlias: "alias2",
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := AWSOrg{
				IAMProvider:       getMockIAMRoleGetter([]iam.Role{*makeRole("cloudbeat-root")}),
				IdentityProvider:  nil,
				AccountProvider:   tt.accountProvider,
				StatusHandler:     statushandler.NewMockStatusHandlerAPI(t),
				AWSCredsValidator: awslib.CredentialsValidatorNOOP,
				RoleNamesProvider: awslib.BenchmarkOrgIAMRoleNamesProvider{},
				newRegionResolver: nil,
				newOrgFetchers:    nil,
			}
			log := testhelper.NewLogger(t)
			got, err := a.getAwsAccounts(t.Context(), log, aws.Config{}, &tt.rootIdentity)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Len(t, got, len(tt.want))

			for i, account := range got {
				assert.Equal(t, tt.want[i], account.Identity)
				// if the account is other than the management, a credential cache has been created (assuming the member role)
				if account.Account != tt.rootIdentity.Account {
					assert.IsType(t, &aws.CredentialsCache{}, account.Credentials)
				}
			}
		})
	}
}

func Test_getAwsAccounts_Partition(t *testing.T) {
	tests := []struct {
		name         string
		partition    string
		wantRoleARNs []string
	}{
		{
			name:      "commercial",
			partition: awslib.DefaultPartition,
			wantRoleARNs: []string{
				"arn:aws:iam::123:role/cloudbeat-securityaudit",
				"arn:aws:iam::456:role/cloudbeat-securityaudit",
			},
		},
		{
			name:      "unknown partition uses commercial",
			partition: "",
			wantRoleARNs: []string{
				"arn:aws:iam::123:role/cloudbeat-securityaudit",
				"arn:aws:iam::456:role/cloudbeat-securityaudit",
			},
		},
		{
			name:      "govcloud",
			partition: awslib.GovCloudPartition,
			wantRoleARNs: []string{
				"arn:aws-us-gov:iam::123:role/cloudbeat-securityaudit",
				"arn:aws-us-gov:iam::456:role/cloudbeat-securityaudit",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := AWSOrg{
				// Cloudbeat scans the management account with the member role. Thus, both accounts make an AssumeRole call.
				IAMProvider: getMockIAMRoleGetter([]iam.Role{
					*makeRole("cloudbeat-root", scanSettingTagKey, scanSettingTagValue),
					*makeRole("cloudbeat-securityaudit"),
				}),
				AccountProvider: mockAccountProviderWithIdentities([]cloud.Identity{
					{Account: "123", AccountAlias: "management", Partition: tt.partition},
					{Account: "456", AccountAlias: "member", Partition: tt.partition},
				}),
				IdentityProvider:  nil,
				StatusHandler:     statushandler.NewMockStatusHandlerAPI(t),
				AWSCredsValidator: awslib.CredentialsValidatorNOOP,
				RoleNamesProvider: awslib.BenchmarkOrgIAMRoleNamesProvider{},
				newRegionResolver: nil,
				newOrgFetchers:    nil,
			}
			rootIdentity := cloud.Identity{Account: "123"}
			recorder := &assumeRoleRecorder{mu: sync.Mutex{}, arns: nil}

			got, err := a.getAwsAccounts(t.Context(), testhelper.NewLogger(t), recorder.config(), &rootIdentity)
			require.NoError(t, err)
			require.Len(t, got, 2)

			for _, account := range got {
				assert.Equal(t, tt.partition, account.Identity.Partition)
				// The credentials provider makes the AssumeRole call only when you get the credentials.
				_, err := account.Credentials.Retrieve(t.Context())
				require.NoError(t, err)
			}
			assert.ElementsMatch(t, tt.wantRoleARNs, recorder.roleARNs())
		})
	}
}

func Test_cloudbeatRootRoleARN(t *testing.T) {
	tests := []struct {
		name      string
		callerArn *string
		want      string
	}{
		{
			name:      "commercial",
			callerArn: pointers.Ref("arn:aws:sts::111122223333:assumed-role/some-role/session"),
			want:      "arn:aws:iam::111122223333:role/cloudbeat-root",
		},
		{
			name:      "govcloud",
			callerArn: pointers.Ref("arn:aws-us-gov:sts::111122223333:assumed-role/some-role/session"),
			want:      "arn:aws-us-gov:iam::111122223333:role/cloudbeat-root",
		},
		{
			name:      "govcloud iam user",
			callerArn: pointers.Ref("arn:aws-us-gov:iam::111122223333:user/cloudbeat"),
			want:      "arn:aws-us-gov:iam::111122223333:role/cloudbeat-root",
		},
		{
			name:      "no caller arn uses commercial",
			callerArn: nil,
			want:      "arn:aws:iam::111122223333:role/cloudbeat-root",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := AWSOrg{
				IAMProvider:       nil,
				IdentityProvider:  nil,
				AccountProvider:   nil,
				StatusHandler:     nil,
				AWSCredsValidator: nil,
				RoleNamesProvider: awslib.BenchmarkOrgIAMRoleNamesProvider{},
				newRegionResolver: nil,
				newOrgFetchers:    nil,
			}
			got := a.cloudbeatRootRoleARN(sts.GetCallerIdentityOutput{
				Account: pointers.Ref("111122223333"),
				Arn:     tt.callerArn,
			})
			assert.Equal(t, tt.want, got)
		})
	}
}

// assumeRoleRecorder records the RoleArn of each STS AssumeRole call and returns test credentials.
// It does not send requests to AWS.
type assumeRoleRecorder struct {
	mu   sync.Mutex
	arns []string
}

func (r *assumeRoleRecorder) roleARNs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.arns...)
}

func (r *assumeRoleRecorder) config() aws.Config {
	record := middleware.InitializeMiddlewareFunc("assumeRoleRecorder",
		func(_ context.Context, in middleware.InitializeInput, _ middleware.InitializeHandler) (middleware.InitializeOutput, middleware.Metadata, error) {
			input, ok := in.Parameters.(*sts.AssumeRoleInput)
			if !ok {
				return middleware.InitializeOutput{}, middleware.Metadata{}, fmt.Errorf("unexpected AWS call %T", in.Parameters)
			}

			r.mu.Lock()
			r.arns = append(r.arns, pointers.Deref(input.RoleArn))
			r.mu.Unlock()

			return middleware.InitializeOutput{Result: &sts.AssumeRoleOutput{
				AssumedRoleUser: &ststypes.AssumedRoleUser{
					Arn:           pointers.Ref("arn:aws:sts::123:assumed-role/test/session"),
					AssumedRoleId: pointers.Ref("AROATEST:session"),
				},
				Credentials: &ststypes.Credentials{
					AccessKeyId:     pointers.Ref("ASIATEST"),
					SecretAccessKey: pointers.Ref("secret"),
					SessionToken:    pointers.Ref("token"),
					Expiration:      pointers.Ref(time.Now().Add(time.Hour)),
				},
			}}, middleware.Metadata{}, nil
		})

	return aws.Config{
		Region:      awslib.DefaultRegion,
		Credentials: aws.AnonymousCredentials{},
		APIOptions: []func(*middleware.Stack) error{
			func(stack *middleware.Stack) error {
				return stack.Initialize.Add(record, middleware.Before)
			},
		},
	}
}

type mockStsClient struct{}

func (c *mockStsClient) AssumeRole(_ context.Context, _ *sts.AssumeRoleInput, _ ...func(*sts.Options)) (*sts.AssumeRoleOutput, error) {
	return &sts.AssumeRoleOutput{}, nil
}

func Test_pickManagementAccountRole(t *testing.T) {
	tests := []struct {
		name                 string
		roles                []iam.Role
		expectedLog          string
		expectedErrorMessage string
	}{
		{
			name:        "success: cloudbeat-root is not tagged (backward compatibility)",
			roles:       []iam.Role{*makeRole("cloudbeat-root")},
			expectedLog: "using 'cloudbeat-root' role for backward compatibility",
		},
		{
			name: "success: cloudbeat_scan_management_account: Yes",
			roles: []iam.Role{
				*makeRole("cloudbeat-root", scanSettingTagKey, "Yes"),
				*makeRole("cloudbeat-securityaudit"),
			},
			expectedLog: "assuming 'cloudbeat-securityaudit' role",
		},
		{
			name: "success: cloudbeat_scan_management_account: No",
			roles: []iam.Role{
				*makeRole("cloudbeat-root", scanSettingTagKey, "No"),
			},
			expectedLog: "assuming 'cloudbeat-securityaudit' role",
		},
		{
			name:                 "fail: cloudbeat-root does not exist",
			roles:                []iam.Role{},
			expectedErrorMessage: "role \"cloudbeat-root\" does not exist",
		},
		{
			name: "warn: cloudbeat_scan_management_account: Yes, but cloudbeat-securityaudit does not exist",
			roles: []iam.Role{
				*makeRole("cloudbeat-root", scanSettingTagKey, "Yes"),
			},
			expectedLog: fmt.Sprintf(
				"should be scanned (%s: %s), but %q role is missing",
				scanSettingTagKey, scanSettingTagValue, awslib.BenchmarkOrgIAMRoleNamesProvider{}.MemberRoleName(),
			),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := AWSOrg{
				IAMProvider:       getMockIAMRoleGetter(tt.roles),
				IdentityProvider:  mockAwsIdentityProvider(nil),
				AccountProvider:   mockAccountProvider(nil),
				StatusHandler:     statushandler.NewMockStatusHandlerAPI(t),
				AWSCredsValidator: awslib.CredentialsValidatorNOOP,
				RoleNamesProvider: awslib.BenchmarkOrgIAMRoleNamesProvider{},
				newRegionResolver: nil,
				newOrgFetchers:    nil,
			}

			// set up log capture
			logCaptureBuf := &bytes.Buffer{}
			replacement := zap.WrapCore(func(zapcore.Core) zapcore.Core {
				return zapcore.NewCore(
					zapcore.NewConsoleEncoder(zap.NewDevelopmentEncoderConfig()),
					zapcore.AddSync(logCaptureBuf),
					zapcore.DebugLevel,
				)
			})
			log := testhelper.NewLogger(t).WithOptions(replacement)

			stsClient := &mockStsClient{}
			rootCfg := assumeRole(stsClient, aws.Config{}, "cloudbeat-root")
			identity := cloud.Identity{
				Account:      "123",
				AccountAlias: "some-name",
			}

			_, err := a.pickManagementAccountRole(t.Context(), log, stsClient, rootCfg, identity)
			if tt.expectedLog != "" {
				require.NotEmpty(t, logCaptureBuf, "expected logs, but captured none")
				require.Contains(t, logCaptureBuf.String(), tt.expectedLog, "expected message not found")
			}
			if tt.expectedErrorMessage != "" {
				require.Error(t, err)
				require.ErrorContains(t, err, tt.expectedErrorMessage)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func mockAccountProvider(err error) *awslib.MockAccountProviderAPI {
	provider := awslib.MockAccountProviderAPI{}
	on := provider.EXPECT().ListAccounts(mock.Anything, mock.Anything, mock.Anything)
	if err == nil {
		on.Return([]cloud.Identity{
			{
				Account:      "123",
				AccountAlias: "some-name",
			},
			{
				Account:      "456",
				AccountAlias: "some-other-name",
			},
		}, nil)
	} else {
		on.Return(nil, err)
	}
	return &provider
}

func mockAccountProviderWithIdentities(identities []cloud.Identity) *awslib.MockAccountProviderAPI {
	provider := awslib.MockAccountProviderAPI{}
	provider.EXPECT().ListAccounts(mock.Anything, mock.Anything, mock.Anything).Return(identities, nil)
	return &provider
}

type mockIAMProvider struct {
	iam.MockRoleGetter
	roles []iam.Role
}

func getMockIAMRoleGetter(roles []iam.Role) iam.RoleGetter {
	result := &mockIAMProvider{
		MockRoleGetter: iam.MockRoleGetter{},
		roles:          roles,
	}
	on := result.MockRoleGetter.EXPECT().GetRole(mock.Anything, mock.AnythingOfType("string"))
	on.RunAndReturn(
		func(_ context.Context, roleName string) (*iam.Role, error) {
			for _, role := range result.roles {
				if *role.RoleName == roleName {
					return &role, nil
				}
			}
			return nil, fmt.Errorf("role %q does not exist", roleName)
		},
	)
	return result
}

func makeRole(name string, tagKeyValues ...string) *iam.Role {
	arn := "arn:aws:iam::123456789012" + name
	tags := []types.Tag{}
	for i := 0; i < len(tagKeyValues); i += 2 {
		t := types.Tag{
			Key:   &tagKeyValues[i],
			Value: &tagKeyValues[i+1],
		}
		tags = append(tags, t)
	}
	return &iam.Role{
		Role: types.Role{
			Arn:      &arn,
			RoleName: &name,
			Tags:     tags,
		},
	}
}

func mockAwsIdentityProviderWithCallerIdentityCall(err error) *awslib.MockIdentityProviderGetter {
	const account = "test-account"

	identityProvider := &awslib.MockIdentityProviderGetter{}

	callerIdentity := sts.GetCallerIdentityOutput{
		Account: pointers.Ref(account),
		Arn:     pointers.Ref(""),
	}

	onCallerIdentity := identityProvider.EXPECT().
		GetCallerIdentity(mock.Anything, mock.Anything).
		Return(callerIdentity, nil)

	onCallerIdentity.Once()
	if err != nil {
		onCallerIdentity.Times(2)
	}

	on := identityProvider.EXPECT().GetIdentity(mock.Anything, mock.Anything)
	if err == nil {
		on.Return(
			&cloud.Identity{
				Account: account,
			},
			nil,
		)
	} else {
		on.Return(nil, err)
	}

	return identityProvider
}

func mockIdentityProviderAlreadyCloudbeatRoot() awslib.IdentityProviderGetter {
	const account = "test-account"

	identityProvider := &awslib.MockIdentityProviderGetter{}

	callerIdentity := sts.GetCallerIdentityOutput{
		Account: pointers.Ref(account),
		Arn:     pointers.Ref("arn:aws:sts::test-account:assumed-role/cloudbeat-root/session-name"),
	}

	identityProvider.EXPECT().
		GetCallerIdentity(mock.Anything, mock.Anything).
		Return(callerIdentity, nil).
		Once()

	identityProvider.EXPECT().
		GetIdentity(mock.Anything, mock.MatchedBy(func(cnf aws.Config) bool {
			_ = cnf.Credentials
			cache, is := cnf.Credentials.(*aws.CredentialsCache)
			if !is {
				return false
			}

			sl := cache.ProviderSources()
			if len(sl) == 0 {
				return false
			}

			return sl[0] != aws.CredentialSourceSTSAssumeRole // no assume was run.
		})).
		Return(&cloud.Identity{Account: account}, nil)

	return identityProvider
}

// orgFetchersCall records one call of the organization fetcher factory.
type orgFetchersCall struct {
	accounts map[string]preset.AwsAccount
}

type orgRegionsTest struct {
	org   *AWSOrg
	calls []orgFetchersCall

	mu sync.Mutex
	// resolvers counts the resolvers made per account.
	resolvers map[string]int
	// lookups records, per account, the credentials of each lookup.
	lookups map[string][]aws.CredentialsProvider
}

// newOrgRegionsTest returns an AWSOrg with the member accounts "123" and "456"
// whose configs start in us-east-1, a resolver per account whose lookup is
// lookups[account], and a fetcher factory that records the accounts it gets.
func newOrgRegionsTest(t *testing.T, statusHandler statushandler.StatusHandlerAPI, lookups map[string]func(context.Context, aws.Config) ([]string, error)) *orgRegionsTest {
	t.Helper()
	ot := &orgRegionsTest{
		org:       nil,
		calls:     nil,
		mu:        sync.Mutex{},
		resolvers: map[string]int{},
		lookups:   map[string][]aws.CredentialsProvider{},
	}
	ot.org = &AWSOrg{
		IAMProvider:       getMockIAMRoleGetter(nil),
		IdentityProvider:  mockAwsIdentityProviderWithCallerIdentityCall(nil),
		AccountProvider:   mockAccountProvider(nil),
		StatusHandler:     statusHandler,
		AWSCredsValidator: awslib.CredentialsValidatorNOOP,
		RoleNamesProvider: awslib.BenchmarkOrgIAMRoleNamesProvider{},
		newRegionResolver: func(account string) *awslib.RegionResolver {
			ot.mu.Lock()
			defer ot.mu.Unlock()
			ot.resolvers[account]++
			lookup, ok := lookups[account]
			if !ok {
				t.Errorf("no lookup for account %s", account)
				lookup = fakeRegionLookup()
			}
			return awslib.NewRegionResolverWithLookup(func(ctx context.Context, cfg aws.Config) ([]string, error) {
				ot.mu.Lock()
				ot.lookups[account] = append(ot.lookups[account], cfg.Credentials)
				ot.mu.Unlock()
				return lookup(ctx, cfg)
			})
		},
		newOrgFetchers: func(_ context.Context, _ *clog.Logger, _ chan fetching.ResourceInfo, accounts []preset.AwsAccount, _ map[string]registry.FetchersMap, _ statushandler.StatusHandlerAPI) map[string]registry.FetchersMap {
			call := orgFetchersCall{accounts: map[string]preset.AwsAccount{}}
			for _, account := range accounts {
				call.accounts[account.Identity.Account] = account
			}
			ot.calls = append(ot.calls, call)
			return map[string]registry.FetchersMap{}
		},
	}
	return ot
}

// sameLookups returns a lookup per test account, each lookup.
func sameLookups(lookup func(context.Context, aws.Config) ([]string, error)) map[string]func(context.Context, aws.Config) ([]string, error) {
	return map[string]func(context.Context, aws.Config) ([]string, error){"123": lookup, "456": lookup}
}

// run initializes the benchmark and runs the account loop for the given
// number of cycles.
func (ot *orgRegionsTest) run(t *testing.T, regions []string, cycles int) {
	t.Helper()
	cfg := regionsTestConfig(regions)
	cfg.CloudConfig.Aws.AccountType = config.OrganizationAccount

	reg, _, _, err := ot.org.initialize(t.Context(), testhelper.NewLogger(t), cfg, make(chan fetching.ResourceInfo))
	require.NoError(t, err)
	defer reg.Stop()
	for range cycles {
		reg.Update(t.Context())
	}
}

// requireLookedUpWithOwnConfig checks that each account's regions were looked
// up wantLookups times, only with the account's own config.
func (ot *orgRegionsTest) requireLookedUpWithOwnConfig(t *testing.T, account preset.AwsAccount, wantLookups int) {
	t.Helper()
	ot.mu.Lock()
	defer ot.mu.Unlock()
	id := account.Identity.Account
	assert.Equal(t, 1, ot.resolvers[id], "one resolver for account %s", id)
	require.Len(t, ot.lookups[id], wantLookups, "lookups of account %s", id)
	for _, credentials := range ot.lookups[id] {
		assert.Same(t, account.Config.Credentials, credentials, "account %s is looked up with its own config", id)
	}
}

func TestAWSOrg_Initialize_ResolvesRegionsPerAccount(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")

	// No degraded status is expected: the mock fails the test on any call.
	ot := newOrgRegionsTest(t, statushandler.NewMockStatusHandlerAPI(t), map[string]func(context.Context, aws.Config) ([]string, error){
		"123": fakeRegionLookup("eu-west-1", "us-east-1"),
		"456": fakeRegionLookup("ap-east-1", "eu-west-1", "us-east-1"),
	})
	ot.run(t, []string{"eu-west-1", "ap-east-1"}, 3)

	require.Len(t, ot.calls, 3)
	for _, call := range ot.calls {
		require.Len(t, call.accounts, 2)
		a, b := call.accounts["123"], call.accounts["456"]
		assert.Equal(t, awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: false}, a.Regions)
		assert.Equal(t, awslib.ResolvedRegions{Included: []string{"ap-east-1", "eu-west-1"}, Unverified: false}, b.Regions)
		assert.Contains(t, a.Regions.Included, a.Config.Region, "the base region of account 123 is one of its regions")
		assert.Contains(t, b.Regions.Included, b.Config.Region, "the base region of account 456 is one of its regions")
	}
	ot.requireLookedUpWithOwnConfig(t, ot.calls[0].accounts["123"], 1)
	ot.requireLookedUpWithOwnConfig(t, ot.calls[0].accounts["456"], 1)
}

func TestAWSOrg_Initialize_OneAccountWithoutUsableRegions(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")

	// No degraded status is expected: an opt-in region enabled in part of the
	// organization only is a legitimate setup. The mock fails the test on any call.
	ot := newOrgRegionsTest(t, statushandler.NewMockStatusHandlerAPI(t), map[string]func(context.Context, aws.Config) ([]string, error){
		"123": regionNotEnabledLookup,
		"456": fakeRegionLookup("ap-east-1", "me-south-1", "us-east-1"),
	})
	ot.run(t, []string{"me-south-1", "ap-east-1"}, 2)

	require.Len(t, ot.calls, 2)
	for _, call := range ot.calls {
		require.Len(t, call.accounts, 1, "no fetchers for the account without usable regions")
		b := call.accounts["456"]
		assert.Equal(t, awslib.ResolvedRegions{Included: []string{"ap-east-1", "me-south-1"}, Unverified: false}, b.Regions)
	}
	ot.mu.Lock()
	assert.Len(t, ot.lookups["123"], 2, "one lookup per listed region, remembered")
	ot.mu.Unlock()
	ot.requireLookedUpWithOwnConfig(t, ot.calls[0].accounts["456"], 1)
}

func TestAWSOrg_Initialize_NoAccountWithUsableRegionsIsDegraded(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")

	statusHandler := statushandler.NewMockStatusHandlerAPI(t)
	statusHandler.EXPECT().
		Degraded(mock.MatchedBy(func(message string) bool {
			return strings.Contains(message, "me-south-1") && strings.Contains(message, "ap-east-1")
		})).
		Return().
		Times(2)

	ot := newOrgRegionsTest(t, statusHandler, sameLookups(regionNotEnabledLookup))
	ot.run(t, []string{"me-south-1", "ap-east-1"}, 2)

	assert.Empty(t, ot.calls, "fetchers must not be built when no account can use a configured region")
	ot.mu.Lock()
	defer ot.mu.Unlock()
	assert.Len(t, ot.lookups["123"], 2, "one lookup per listed region, remembered")
	assert.Len(t, ot.lookups["456"], 2, "one lookup per listed region, remembered")
}

func TestAWSOrg_Initialize_DeniedLookupInOneAccountIsUnverified(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")

	// No degraded status is expected: the mock fails the test on any call.
	ot := newOrgRegionsTest(t, statushandler.NewMockStatusHandlerAPI(t), map[string]func(context.Context, aws.Config) ([]string, error){
		"123": regionLookupDenied,
		"456": fakeRegionLookup("eu-west-1", "us-east-1"),
	})
	ot.run(t, []string{"eu-west-1", "ap-east-1"}, 2)

	require.Len(t, ot.calls, 2)
	for _, call := range ot.calls {
		require.Len(t, call.accounts, 2)
		assert.Equal(t, awslib.ResolvedRegions{Included: []string{"ap-east-1", "eu-west-1"}, Unverified: true}, call.accounts["123"].Regions, "the list as typed")
		assert.Equal(t, awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: false}, call.accounts["456"].Regions)
	}
	ot.requireLookedUpWithOwnConfig(t, ot.calls[0].accounts["123"], 2)
	ot.requireLookedUpWithOwnConfig(t, ot.calls[0].accounts["456"], 1)
}

func TestAWSOrg_Initialize_NoUsableRegionsIsDegraded(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")

	statusHandler := statushandler.NewMockStatusHandlerAPI(t)
	statusHandler.EXPECT().
		Degraded(mock.MatchedBy(func(message string) bool { return strings.Contains(message, "xx-fake-1") })).
		Return().
		Times(2)

	ot := newOrgRegionsTest(t, statusHandler, sameLookups(fakeRegionLookup("eu-west-1")))
	ot.run(t, []string{"xx-fake-1"}, 2)

	assert.Empty(t, ot.calls, "fetchers must not be built when no configured region is usable")
}

func TestAWSOrg_Initialize_NoConfiguredRegions(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")

	ot := newOrgRegionsTest(t, statushandler.NewMockStatusHandlerAPI(t), sameLookups(fakeRegionLookup("eu-west-1", "us-east-1")))
	ot.run(t, nil, 1)

	require.Len(t, ot.calls, 1)
	require.Len(t, ot.calls[0].accounts, 2)
	for _, account := range ot.calls[0].accounts {
		assert.Equal(t, awslib.ResolvedRegions{}, account.Regions)
		assert.Equal(t, "us-east-1", account.Config.Region, "account %s", account.Identity.Account)
	}
	ot.mu.Lock()
	defer ot.mu.Unlock()
	assert.Empty(t, ot.lookups)
}

func TestAWSOrg_Initialize_NoUsableRegionsWithoutStatusHandler(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")

	ot := newOrgRegionsTest(t, nil, sameLookups(fakeRegionLookup("eu-west-1")))
	ot.run(t, []string{"xx-fake-1"}, 1)

	assert.Empty(t, ot.calls, "fetchers must not be built when no configured region is usable")
}

// fakeIAMGetRole serves IAM GetRole for any role name, with no tags, so the
// management account is scanned with the cloudbeat-root role.
func fakeIAMGetRole(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("Action") != "GetRole" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		_, _ = fmt.Fprintf(w, `<GetRoleResponse xmlns="https://iam.amazonaws.com/doc/2010-05-08/">
  <GetRoleResult>
    <Role>
      <Path>/</Path>
      <RoleName>%[1]s</RoleName>
      <RoleId>AROATEST</RoleId>
      <Arn>arn:aws:iam::000000000000:role/%[1]s</Arn>
      <CreateDate>2024-01-01T00:00:00Z</CreateDate>
    </Role>
  </GetRoleResult>
  <ResponseMetadata><RequestId>test</RequestId></ResponseMetadata>
</GetRoleResponse>`, r.Form.Get("RoleName"))
	}))
	t.Cleanup(server.Close)
	return server
}

// The management account is scanned with the cloudbeat-root config and a member
// account with its own assumed role: each is looked up with its own config.
func TestAWSOrg_Initialize_LooksUpRegionsWithEachAccountsConfig(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")
	// The management account's config is the cloudbeat-root config, built from
	// these credentials; its role is read from the fake IAM endpoint.
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIATEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", t.TempDir()+"/config")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", t.TempDir()+"/credentials")
	t.Setenv("AWS_ENDPOINT_URL_IAM", fakeIAMGetRole(t).URL)

	ot := newOrgRegionsTest(t, statushandler.NewMockStatusHandlerAPI(t), map[string]func(context.Context, aws.Config) ([]string, error){
		"test-account": fakeRegionLookup("eu-west-1", "us-east-1"),
		"456":          fakeRegionLookup("eu-west-1", "us-east-1"),
	})
	ot.org.IdentityProvider = mockIdentityProviderAlreadyCloudbeatRoot()
	ot.org.AccountProvider = mockAccountProviderWithIdentities([]cloud.Identity{
		{Account: "test-account", AccountAlias: "management"},
		{Account: "456", AccountAlias: "member"},
	})

	cfg := regionsTestConfig([]string{"eu-west-1"})
	cfg.CloudConfig.Aws.Cred = libbeataws.ConfigAWS{DefaultRegion: "us-east-1"}
	cfg.CloudConfig.Aws.AccountType = config.OrganizationAccount
	reg, _, _, err := ot.org.initialize(t.Context(), testhelper.NewLogger(t), cfg, make(chan fetching.ResourceInfo))
	require.NoError(t, err)
	defer reg.Stop()
	reg.Update(t.Context())

	require.Len(t, ot.calls, 1)
	require.Len(t, ot.calls[0].accounts, 2, "both accounts are scanned")
	management, member := ot.calls[0].accounts["test-account"], ot.calls[0].accounts["456"]
	require.NotSame(t, management.Config.Credentials, member.Config.Credentials, "the accounts have distinguishable configs")
	ot.requireLookedUpWithOwnConfig(t, management, 1)
	ot.requireLookedUpWithOwnConfig(t, member, 1)
}

func TestAWSOrg_Initialize_DegradedMessageIsBoundedForLargeOrganizations(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")

	const nAccounts = 50
	identities := make([]cloud.Identity, 0, nAccounts)
	lookups := map[string]func(context.Context, aws.Config) ([]string, error){}
	for i := range nAccounts {
		id := fmt.Sprintf("%03d", i)
		identities = append(identities, cloud.Identity{Account: id, AccountAlias: "member-" + id})
		lookups[id] = regionNotEnabledLookup
	}

	var degraded []string
	statusHandler := statushandler.NewMockStatusHandlerAPI(t)
	statusHandler.EXPECT().Degraded(mock.Anything).Run(func(msg string) { degraded = append(degraded, msg) }).Return()

	ot := newOrgRegionsTest(t, statusHandler, lookups)
	ot.org.AccountProvider = mockAccountProviderWithIdentities(identities)
	ot.run(t, []string{"me-south-1", "ap-east-1"}, 1)

	assert.Empty(t, ot.calls)
	require.Len(t, degraded, 1)
	requireBoundedAccountsMessage(t, degraded[0], nAccounts)
}

// requireBoundedAccountsMessage checks that msg names the listed regions, at
// most 3 accounts and how many more there are, and is short.
func requireBoundedAccountsMessage(t *testing.T, msg string, nAccounts int) {
	t.Helper()
	assert.Contains(t, msg, "ap-east-1")
	assert.Contains(t, msg, "me-south-1")
	assert.Equal(t, 3, strings.Count(msg, "account "), "names at most 3 accounts: %s", msg)
	assert.Contains(t, msg, fmt.Sprintf("and %d more accounts", nAccounts-3))
	assert.Less(t, len(msg), 1024)
}
