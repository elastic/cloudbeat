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

package assetinventory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/organizations"
	orgtypes "github.com/aws/aws-sdk-go-v2/service/organizations/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/dataprovider/providers/cloud"
	"github.com/elastic/cloudbeat/internal/infra/clog"
	"github.com/elastic/cloudbeat/internal/inventory"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib"
	"github.com/elastic/cloudbeat/internal/resources/utils/pointers"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

func TestInitOrgFetchers_AssumeRoleARNs(t *testing.T) {
	tests := []struct {
		name         string
		partition    string
		wantRoleARNs []string
	}{
		{
			name:      "commercial",
			partition: "aws",
			wantRoleARNs: []string{
				"arn:aws:iam::111:role/cloudbeat-asset-inventory-root",
				"arn:aws:iam::111:role/cloudbeat-asset-inventory-securityaudit",
				"arn:aws:iam::222:role/cloudbeat-asset-inventory-securityaudit",
			},
		},
		{
			name:      "govcloud",
			partition: "aws-us-gov",
			wantRoleARNs: []string{
				"arn:aws-us-gov:iam::111:role/cloudbeat-asset-inventory-root",
				"arn:aws-us-gov:iam::111:role/cloudbeat-asset-inventory-securityaudit",
				"arn:aws-us-gov:iam::222:role/cloudbeat-asset-inventory-securityaudit",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotRoleARNs []string
			session := &awsSession{
				config:   fakeOrgAWSConfig(tt.partition, []string{"111", "222"}, &gotRoleARNs),
				identity: &cloud.Identity{Account: "111", Partition: tt.partition},
			}
			s := &strategy{
				logger: testhelper.NewLogger(t),
				cfg: &config.Config{CloudConfig: config.CloudConfig{Aws: config.AwsConfig{
					AccountType: config.OrganizationAccount,
				}}},
			}

			fetchers, err := s.initOrgFetchers(t.Context(), session, statushandler.NewMockStatusHandlerAPI(t))
			require.NoError(t, err)
			assert.NotEmpty(t, fetchers)
			assert.Equal(t, tt.wantRoleARNs, gotRoleARNs)
		})
	}
}

type fakeInputKey struct{}

// fakeOrgAWSConfig returns an aws.Config that answers STS AssumeRole and Organizations ListAccounts
// without calls to AWS. It records the RoleArn of each AssumeRole call. Other calls fail.
// It answers after the signing step, so the SDK gets the credentials (and assumes roles) as it does with AWS.
func fakeOrgAWSConfig(partition string, accounts []string, roleARNs *[]string) awssdk.Config {
	keepInput := middleware.InitializeMiddlewareFunc("fakeOrgAWSInput",
		func(ctx context.Context, in middleware.InitializeInput, next middleware.InitializeHandler) (middleware.InitializeOutput, middleware.Metadata, error) {
			return next.HandleInitialize(middleware.WithStackValue(ctx, fakeInputKey{}, in.Parameters), in)
		})
	answer := middleware.FinalizeMiddlewareFunc("fakeOrgAWSAnswer",
		func(ctx context.Context, _ middleware.FinalizeInput, _ middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
			switch input := middleware.GetStackValue(ctx, fakeInputKey{}).(type) {
			case *sts.AssumeRoleInput:
				*roleARNs = append(*roleARNs, pointers.Deref(input.RoleArn))
				return middleware.FinalizeOutput{Result: &sts.AssumeRoleOutput{
					Credentials: &ststypes.Credentials{
						AccessKeyId:     pointers.Ref("ASIATEST"),
						SecretAccessKey: pointers.Ref("secret"),
						SessionToken:    pointers.Ref("token"),
						Expiration:      pointers.Ref(time.Now().Add(time.Hour)),
					},
				}}, middleware.Metadata{}, nil
			case *organizations.ListAccountsInput:
				out := &organizations.ListAccountsOutput{}
				for _, id := range accounts {
					out.Accounts = append(out.Accounts, orgtypes.Account{
						Arn:    pointers.Ref(fmt.Sprintf("arn:%s:organizations::111:account/o-test/%s", partition, id)),
						Id:     pointers.Ref(id),
						Status: orgtypes.AccountStatusActive,
					})
				}
				return middleware.FinalizeOutput{Result: out}, middleware.Metadata{}, nil
			default:
				return middleware.FinalizeOutput{}, middleware.Metadata{}, errors.New("no fake response")
			}
		})

	return awssdk.Config{
		Region:      awslib.DefaultRegion,
		Credentials: awssdk.NewCredentialsCache(credentials.NewStaticCredentialsProvider("AKIATEST", "secret", "")),
		APIOptions: []func(*middleware.Stack) error{
			func(stack *middleware.Stack) error {
				if err := stack.Initialize.Add(keepInput, middleware.Before); err != nil {
					return err
				}
				return stack.Finalize.Add(answer, middleware.After)
			},
		},
	}
}

// awsFetchersCall records one call of the AWS fetcher factory.
type awsFetchersCall struct {
	identity *cloud.Identity
	cfg      awssdk.Config
	regions  awslib.ResolvedRegions
}

type regionsTest struct {
	strategy *strategy
	calls    []awsFetchersCall
	lookups  atomic.Int32
}

// newRegionsTest returns a strategy configured with the given regions, a
// resolver whose lookup returns enabled, and a fetcher factory that records
// its arguments.
func newRegionsTest(t *testing.T, accountType string, regions []string, enabled ...string) *regionsTest {
	t.Helper()
	rt := &regionsTest{}
	rt.strategy = &strategy{
		logger: testhelper.NewLogger(t),
		cfg: &config.Config{CloudConfig: config.CloudConfig{Aws: config.AwsConfig{
			AccountType: accountType,
			Regions:     regions,
		}}},
		regionResolver: awslib.NewRegionResolverWithLookup(func(context.Context, awssdk.Config) ([]string, error) {
			rt.lookups.Add(1)
			return enabled, nil
		}),
		newAWSFetchers: func(_ context.Context, _ *clog.Logger, identity *cloud.Identity, cfg awssdk.Config, _ statushandler.StatusHandlerAPI, regions awslib.ResolvedRegions) []inventory.AssetFetcher {
			rt.calls = append(rt.calls, awsFetchersCall{identity: identity, cfg: cfg, regions: regions})
			return []inventory.AssetFetcher{}
		},
	}
	return rt
}

// runCycles runs every fetcher the given number of times, as the inventory
// does once per period.
func runCycles(ctx context.Context, fetchers []inventory.AssetFetcher, cycles int) {
	ch := make(chan inventory.AssetEvent)
	defer close(ch)
	go func() {
		for range ch { // drain
		}
	}()
	for range cycles {
		for _, f := range fetchers {
			f.Fetch(ctx, ch)
		}
	}
}

func singleAccountSession() *awsSession {
	return &awsSession{
		config:   awssdk.Config{Region: "us-east-1"},
		identity: &cloud.Identity{Account: "111", Partition: "aws"},
	}
}

// expectDegradedNaming makes the status handler expect times degraded reports
// that name region.
func expectDegradedNaming(t *testing.T, region string, times int) *statushandler.MockStatusHandlerAPI {
	t.Helper()
	sh := statushandler.NewMockStatusHandlerAPI(t)
	sh.EXPECT().
		Degraded(mock.MatchedBy(func(message string) bool { return strings.Contains(message, region) })).
		Return().
		Times(times)
	return sh
}

func TestInitSingleAccountFetchers_AppliesConfiguredRegions(t *testing.T) {
	rt := newRegionsTest(t, config.SingleAccount, []string{"eu-west-1"}, "eu-west-1", "us-east-1")
	sh := statushandler.NewMockStatusHandlerAPI(t)

	fetchers := rt.strategy.initSingleAccountFetchers(t.Context(), singleAccountSession(), sh)
	runCycles(t.Context(), fetchers, 2)

	require.Len(t, rt.calls, 1)
	assert.Equal(t, awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: false}, rt.calls[0].regions)
	assert.Equal(t, "eu-west-1", rt.calls[0].cfg.Region)
	assert.Equal(t, "111", rt.calls[0].identity.Account)
	assert.Equal(t, int32(1), rt.lookups.Load())
	sh.AssertNotCalled(t, "Degraded", mock.Anything)
}

func TestInitSingleAccountFetchers_NoConfiguredRegions(t *testing.T) {
	rt := newRegionsTest(t, config.SingleAccount, nil, "eu-west-1", "us-east-1")

	rt.strategy.initSingleAccountFetchers(t.Context(), singleAccountSession(), statushandler.NewMockStatusHandlerAPI(t))

	require.Len(t, rt.calls, 1)
	assert.Equal(t, awslib.ResolvedRegions{}, rt.calls[0].regions)
	assert.Equal(t, "us-east-1", rt.calls[0].cfg.Region)
	assert.Equal(t, int32(0), rt.lookups.Load())
}

func TestInitSingleAccountFetchers_NoUsableRegionsIsDegraded(t *testing.T) {
	rt := newRegionsTest(t, config.SingleAccount, []string{"xx-fake-1"}, "eu-west-1")
	sh := expectDegradedNaming(t, "xx-fake-1", 2)

	fetchers := rt.strategy.initSingleAccountFetchers(t.Context(), singleAccountSession(), sh)
	runCycles(t.Context(), fetchers, 2)

	assert.Empty(t, rt.calls, "AWS fetchers must not be built when no configured region is usable")
}

func runOrgRegionsTest(t *testing.T, rt *regionsTest, statusHandler statushandler.StatusHandlerAPI, cycles int) {
	t.Helper()
	var roleARNs []string
	session := &awsSession{
		config:   fakeOrgAWSConfig("aws", []string{"111", "222"}, &roleARNs),
		identity: &cloud.Identity{Account: "111", Partition: "aws"},
	}
	fetchers, err := rt.strategy.initOrgFetchers(t.Context(), session, statusHandler)
	require.NoError(t, err)
	runCycles(t.Context(), fetchers, cycles)
}

func TestInitOrgFetchers_AppliesConfiguredRegions(t *testing.T) {
	rt := newRegionsTest(t, config.OrganizationAccount, []string{"eu-west-1"}, "eu-west-1", "us-east-1")
	sh := statushandler.NewMockStatusHandlerAPI(t)

	runOrgRegionsTest(t, rt, sh, 2)

	require.Len(t, rt.calls, 2)
	for _, call := range rt.calls {
		assert.Equal(t, awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: false}, call.regions)
		assert.Equal(t, "eu-west-1", call.cfg.Region, "account %s", call.identity.Account)
	}
	assert.Equal(t, int32(1), rt.lookups.Load(), "the enabled regions are looked up once in total")
	sh.AssertNotCalled(t, "Degraded", mock.Anything)
}

func TestInitOrgFetchers_NoUsableRegionsIsDegraded(t *testing.T) {
	rt := newRegionsTest(t, config.OrganizationAccount, []string{"xx-fake-1"}, "eu-west-1")
	sh := expectDegradedNaming(t, "xx-fake-1", 2)

	runOrgRegionsTest(t, rt, sh, 2)

	assert.Empty(t, rt.calls, "AWS fetchers must not be built when no configured region is usable")
	assert.Equal(t, int32(1), rt.lookups.Load())
}

func TestInitOrgFetchers_NoConfiguredRegions(t *testing.T) {
	rt := newRegionsTest(t, config.OrganizationAccount, nil, "eu-west-1", "us-east-1")

	runOrgRegionsTest(t, rt, statushandler.NewMockStatusHandlerAPI(t), 1)

	require.Len(t, rt.calls, 2)
	for _, call := range rt.calls {
		assert.Equal(t, awslib.ResolvedRegions{}, call.regions)
		assert.Equal(t, awslib.DefaultRegion, call.cfg.Region, "account %s", call.identity.Account)
	}
	assert.Equal(t, int32(0), rt.lookups.Load())
}

// regionNotEnabledResolver returns a resolver whose every lookup fails the way
// EC2 answers from a region that is not enabled for the account, with
// SingleAccount set as given, and counts the lookups.
func regionNotEnabledResolver(rt *regionsTest, singleAccount bool) *awslib.RegionResolver {
	resolver := awslib.NewRegionResolverWithLookup(func(context.Context, awssdk.Config) ([]string, error) {
		rt.lookups.Add(1)
		return nil, &smithy.GenericAPIError{Code: "AuthFailure", Message: "AWS was not able to validate the provided access credentials"}
	})
	resolver.SingleAccount = singleAccount
	return resolver
}

func TestInitSingleAccountFetchers_RegionNotEnabledIsDegraded(t *testing.T) {
	rt := newRegionsTest(t, config.SingleAccount, []string{"af-south-1"})
	rt.strategy.regionResolver = regionNotEnabledResolver(rt, false)
	sh := expectDegradedNaming(t, "af-south-1: region not enabled", 2)

	fetchers := rt.strategy.initSingleAccountFetchers(t.Context(), singleAccountSession(), sh)
	runCycles(t.Context(), fetchers, 2)

	assert.Empty(t, rt.calls, "AWS fetchers must not be built when no configured region is usable")
	assert.True(t, rt.strategy.regionResolver.SingleAccount)
}

func TestInitOrgFetchers_RegionNotEnabledInLookupAccountIsUnverified(t *testing.T) {
	rt := newRegionsTest(t, config.OrganizationAccount, []string{"me-south-1", "af-south-1"})
	// Even a resolver injected with SingleAccount set is used with the
	// organization behaviour.
	rt.strategy.regionResolver = regionNotEnabledResolver(rt, true)
	sh := statushandler.NewMockStatusHandlerAPI(t)

	runOrgRegionsTest(t, rt, sh, 2)

	require.Len(t, rt.calls, 2)
	for _, call := range rt.calls {
		assert.Equal(t, awslib.ResolvedRegions{Included: []string{"af-south-1", "me-south-1"}, Unverified: true}, call.regions, "the list as typed")
	}
	assert.False(t, rt.strategy.regionResolver.SingleAccount)
	assert.Equal(t, int32(2), rt.lookups.Load(), "one lookup per listed region, remembered")
	sh.AssertNotCalled(t, "Degraded", mock.Anything)
}

// deniedResolver returns a resolver whose every lookup fails the way EC2
// answers when IAM or an SCP denies DescribeRegions, and counts the lookups.
func deniedResolver(rt *regionsTest) *awslib.RegionResolver {
	return awslib.NewRegionResolverWithLookup(func(context.Context, awssdk.Config) ([]string, error) {
		rt.lookups.Add(1)
		return nil, &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "You are not authorized to perform this operation."}
	})
}

func TestInitSingleAccountFetchers_DeniedLookupIsUnverified(t *testing.T) {
	rt := newRegionsTest(t, config.SingleAccount, []string{"eu-west-1"})
	rt.strategy.regionResolver = deniedResolver(rt)
	sh := statushandler.NewMockStatusHandlerAPI(t)

	fetchers := rt.strategy.initSingleAccountFetchers(t.Context(), singleAccountSession(), sh)
	runCycles(t.Context(), fetchers, 2)

	require.Len(t, rt.calls, 1)
	assert.Equal(t, awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: true}, rt.calls[0].regions)
	assert.Equal(t, "eu-west-1", rt.calls[0].cfg.Region)
	assert.Equal(t, int32(1), rt.lookups.Load())
	sh.AssertNotCalled(t, "Degraded", mock.Anything)
}

func TestInitOrgFetchers_DeniedLookupIsUnverified(t *testing.T) {
	rt := newRegionsTest(t, config.OrganizationAccount, []string{"eu-west-1"})
	rt.strategy.regionResolver = deniedResolver(rt)
	sh := statushandler.NewMockStatusHandlerAPI(t)

	runOrgRegionsTest(t, rt, sh, 2)

	require.Len(t, rt.calls, 2)
	for _, call := range rt.calls {
		assert.Equal(t, awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: true}, call.regions, "account %s", call.identity.Account)
	}
	assert.Equal(t, int32(1), rt.lookups.Load(), "the denied lookup is remembered")
	sh.AssertNotCalled(t, "Degraded", mock.Anything)
}
