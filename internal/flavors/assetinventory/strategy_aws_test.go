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
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
			assert.Len(t, fetchers, 2, "one fetcher for each account")
			assert.Equal(t, tt.wantRoleARNs, gotRoleARNs)
		})
	}
}

// fetcherFunc is an asset fetcher made from a function.
type fetcherFunc func(ctx context.Context, assetChannel chan<- inventory.AssetEvent)

func (f fetcherFunc) Fetch(ctx context.Context, assetChannel chan<- inventory.AssetEvent) {
	f(ctx, assetChannel)
}

// TestInitOrgFetchers_FetchesAFewAccountsAtTheSameTime starts the account fetchers of an organization together, as
// the asset inventory does. The fetchers of each account are fakes that run until the test lets them finish, so
// the test does not depend on the AWS providers. It checks how many accounts are fetched at the same time, and
// that the fetchers of an account are made once, when the account is fetched.
func TestInitOrgFetchers_FetchesAFewAccountsAtTheSameTime(t *testing.T) {
	const (
		accounts           = 50
		accountConcurrency = 4
	)

	accountIDs := make([]string, 0, accounts)
	for i := range accounts {
		accountIDs = append(accountIDs, fmt.Sprintf("%012d", i+1))
	}

	synctest.Test(t, func(t *testing.T) {
		var (
			mu         sync.Mutex
			made       = make(map[string]int) // the times that the fetchers of each account were made
			running    int                    // the accounts that are being fetched
			maxRunning int
		)
		finish := make(chan struct{})

		var roleARNs []string
		session := &awsSession{
			config:   fakeOrgAWSConfig("aws", accountIDs, &roleARNs),
			identity: &cloud.Identity{Account: accountIDs[0], Partition: "aws"},
		}
		s := &strategy{
			logger: testhelper.NewLogger(t),
			cfg: &config.Config{CloudConfig: config.CloudConfig{
				Aws:                   config.AwsConfig{AccountType: config.OrganizationAccount},
				MaxConcurrentAccounts: accountConcurrency,
			}},
			newAWSFetchers: func(_ context.Context, _ *clog.Logger, identity *cloud.Identity, _ awssdk.Config, _ statushandler.StatusHandlerAPI, _ awslib.ResolvedRegions) []inventory.AssetFetcher {
				mu.Lock()
				made[identity.Account]++
				mu.Unlock()
				return []inventory.AssetFetcher{fetcherFunc(func(context.Context, chan<- inventory.AssetEvent) {
					mu.Lock()
					running++
					maxRunning = max(maxRunning, running)
					mu.Unlock()

					<-finish

					mu.Lock()
					running--
					mu.Unlock()
				})}
			},
		}

		fetchers, err := s.initOrgFetchers(t.Context(), session, statushandler.NOOP{})
		require.NoError(t, err)
		require.Len(t, fetchers, accounts, "one fetcher for each account")
		assert.Empty(t, made, "the fetchers of an account must not be made before the account is fetched")

		// Start all the fetchers together, as the asset inventory does.
		var wg sync.WaitGroup
		for _, fetcher := range fetchers {
			wg.Go(func() {
				fetcher.Fetch(t.Context(), make(chan inventory.AssetEvent))
			})
		}

		for finished := 0; finished < accounts; {
			// All the goroutines are blocked: the accounts with a slot on finish, the others on the slots.
			synctest.Wait()
			withSlot := min(accountConcurrency, accounts-finished)
			mu.Lock()
			assert.Equal(t, withSlot, running, "accounts being fetched after %d finished", finished)
			assert.Len(t, made, finished+withSlot, "accounts with fetchers made after %d finished", finished)
			mu.Unlock()

			for range withSlot {
				finish <- struct{}{}
			}
			finished += withSlot
		}
		wg.Wait()

		wantOnce := make(map[string]int, accounts)
		for _, id := range accountIDs {
			wantOnce[id] = 1
		}
		assert.Equal(t, wantOnce, made, "the fetchers of every account are made once")
		assert.Equal(t, accountConcurrency, maxRunning, "accounts fetched at the same time")
	})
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

// regionNotEnabledLookup fails every lookup the way EC2 answers from a region
// that is not enabled for the account.
func regionNotEnabledLookup(context.Context, awssdk.Config) ([]string, error) {
	return nil, &smithy.GenericAPIError{Code: "AuthFailure", Message: "AWS was not able to validate the provided access credentials"}
}

// regionLookupDenied fails every lookup the way EC2 answers when IAM or an SCP
// denies DescribeRegions.
func regionLookupDenied(context.Context, awssdk.Config) ([]string, error) {
	return nil, &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "You are not authorized to perform this operation."}
}

// enabledLookup answers every lookup with enabled.
func enabledLookup(enabled ...string) func(context.Context, awssdk.Config) ([]string, error) {
	return func(context.Context, awssdk.Config) ([]string, error) {
		return enabled, nil
	}
}

func TestInitSingleAccountFetchers_RegionNotEnabledIsDegraded(t *testing.T) {
	rt := newRegionsTest(t, config.SingleAccount, []string{"af-south-1"})
	rt.strategy.regionResolver = awslib.NewRegionResolverWithLookup(func(ctx context.Context, cfg awssdk.Config) ([]string, error) {
		rt.lookups.Add(1)
		return regionNotEnabledLookup(ctx, cfg)
	})
	sh := expectDegradedNaming(t, "af-south-1: region not enabled", 2)

	fetchers := rt.strategy.initSingleAccountFetchers(t.Context(), singleAccountSession(), sh)
	runCycles(t.Context(), fetchers, 2)

	assert.Empty(t, rt.calls, "AWS fetchers must not be built when no configured region is usable")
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

// orgRegionsTest runs the organization path with the member accounts "111" and
// "222", a resolver per account whose lookup is lookups[account], and records
// the resolvers made and the credentials of each lookup per account.
type orgRegionsTest struct {
	*regionsTest

	mu        sync.Mutex
	resolvers map[string]int
	lookedUp  map[string][]awssdk.CredentialsProvider
}

func newOrgRegionsTest(t *testing.T, regions []string, lookups map[string]func(context.Context, awssdk.Config) ([]string, error)) *orgRegionsTest {
	t.Helper()
	ot := &orgRegionsTest{
		regionsTest: newRegionsTest(t, config.OrganizationAccount, regions),
		resolvers:   map[string]int{},
		lookedUp:    map[string][]awssdk.CredentialsProvider{},
	}
	ot.strategy.regionResolver = nil
	ot.strategy.newRegionResolver = func(account string) *awslib.RegionResolver {
		ot.mu.Lock()
		defer ot.mu.Unlock()
		ot.resolvers[account]++
		lookup, ok := lookups[account]
		if !ok {
			t.Errorf("no lookup for account %s", account)
			lookup = enabledLookup()
		}
		return awslib.NewRegionResolverWithLookup(func(ctx context.Context, cfg awssdk.Config) ([]string, error) {
			ot.lookups.Add(1)
			ot.mu.Lock()
			ot.lookedUp[account] = append(ot.lookedUp[account], cfg.Credentials)
			ot.mu.Unlock()
			return lookup(ctx, cfg)
		})
	}
	return ot
}

func sameLookups(lookup func(context.Context, awssdk.Config) ([]string, error)) map[string]func(context.Context, awssdk.Config) ([]string, error) {
	return map[string]func(context.Context, awssdk.Config) ([]string, error){"111": lookup, "222": lookup}
}

func (ot *orgRegionsTest) run(t *testing.T, statusHandler statushandler.StatusHandlerAPI, cycles int) {
	t.Helper()
	var roleARNs []string
	session := &awsSession{
		config:   fakeOrgAWSConfig("aws", []string{"111", "222"}, &roleARNs),
		identity: &cloud.Identity{Account: "111", Partition: "aws"},
	}
	fetchers, err := ot.strategy.initOrgFetchers(t.Context(), session, statusHandler)
	require.NoError(t, err)
	runCycles(t.Context(), fetchers, cycles)
}

// callsByAccount returns one fetcher factory call per account. The fetchers
// of an account are built each time the account is fetched, so it checks that
// each account has one call per cycle, all with the same config and regions.
func (ot *orgRegionsTest) callsByAccount(t *testing.T, cycles int) map[string]awsFetchersCall {
	t.Helper()
	calls := map[string]awsFetchersCall{}
	built := map[string]int{}
	for _, call := range ot.calls {
		id := call.identity.Account
		built[id]++
		first, seen := calls[id]
		if !seen {
			calls[id] = call
			continue
		}
		assert.Equal(t, first.regions, call.regions, "account %s gets the same regions in every cycle", id)
		assert.Equal(t, first.cfg.Region, call.cfg.Region, "account %s gets the same base region in every cycle", id)
		assert.Same(t, first.cfg.Credentials, call.cfg.Credentials, "account %s gets the same config in every cycle", id)
	}
	for id, n := range built {
		assert.Equal(t, cycles, n, "fetchers of account %s are built once per cycle", id)
	}
	return calls
}

// requireLookedUpWithOwnConfig checks that the regions of the account of call
// were looked up wantLookups times with one resolver, only with the config its
// fetchers get.
func (ot *orgRegionsTest) requireLookedUpWithOwnConfig(t *testing.T, call awsFetchersCall, wantLookups int) {
	t.Helper()
	ot.mu.Lock()
	defer ot.mu.Unlock()
	id := call.identity.Account
	assert.Equal(t, 1, ot.resolvers[id], "one resolver for account %s", id)
	require.Len(t, ot.lookedUp[id], wantLookups, "lookups of account %s", id)
	for _, credentials := range ot.lookedUp[id] {
		assert.Same(t, call.cfg.Credentials, credentials, "account %s is looked up with its own config", id)
	}
}

func TestInitOrgFetchers_ResolvesRegionsPerAccount(t *testing.T) {
	ot := newOrgRegionsTest(t, []string{"eu-west-1", "ap-east-1"}, map[string]func(context.Context, awssdk.Config) ([]string, error){
		"111": enabledLookup("eu-west-1", "us-east-1"),
		"222": enabledLookup("ap-east-1", "eu-west-1", "us-east-1"),
	})
	sh := statushandler.NewMockStatusHandlerAPI(t)

	ot.run(t, sh, 2)

	calls := ot.callsByAccount(t, 2)
	require.Len(t, calls, 2)
	assert.Equal(t, awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: false}, calls["111"].regions)
	assert.Equal(t, awslib.ResolvedRegions{Included: []string{"ap-east-1", "eu-west-1"}, Unverified: false}, calls["222"].regions)
	for id, call := range calls {
		assert.Contains(t, call.regions.Included, call.cfg.Region, "the base region of account %s is one of its regions", id)
		ot.requireLookedUpWithOwnConfig(t, call, 1)
	}
	sh.AssertNotCalled(t, "Degraded", mock.Anything)
}

func TestInitOrgFetchers_OneAccountWithoutUsableRegions(t *testing.T) {
	ot := newOrgRegionsTest(t, []string{"me-south-1", "ap-east-1"}, map[string]func(context.Context, awssdk.Config) ([]string, error){
		"111": regionNotEnabledLookup,
		"222": enabledLookup("ap-east-1", "me-south-1", "us-east-1"),
	})
	// An opt-in region enabled in part of the organization only is a
	// legitimate setup: no degraded status.
	sh := statushandler.NewMockStatusHandlerAPI(t)

	ot.run(t, sh, 2)

	calls := ot.callsByAccount(t, 2)
	require.Len(t, calls, 1, "no fetchers for the account without usable regions")
	assert.Equal(t, awslib.ResolvedRegions{Included: []string{"ap-east-1", "me-south-1"}, Unverified: false}, calls["222"].regions)
	ot.requireLookedUpWithOwnConfig(t, calls["222"], 1)
	ot.mu.Lock()
	assert.Len(t, ot.lookedUp["111"], 2, "one lookup per listed region")
	ot.mu.Unlock()
	sh.AssertNotCalled(t, "Degraded", mock.Anything)
}

func TestInitOrgFetchers_NoAccountWithUsableRegionsIsDegraded(t *testing.T) {
	ot := newOrgRegionsTest(t, []string{"me-south-1", "ap-east-1"}, sameLookups(regionNotEnabledLookup))
	sh := statushandler.NewMockStatusHandlerAPI(t)
	sh.EXPECT().
		Degraded(mock.MatchedBy(func(message string) bool {
			return strings.Contains(message, "me-south-1") && strings.Contains(message, "ap-east-1")
		})).
		Return().
		Times(2)

	ot.run(t, sh, 2)

	assert.Empty(t, ot.calls, "AWS fetchers must not be built when no account can use a configured region")
	assert.Equal(t, int32(4), ot.lookups.Load(), "one lookup per listed region and account")
}

func TestInitOrgFetchers_NoUsableRegionsIsDegraded(t *testing.T) {
	ot := newOrgRegionsTest(t, []string{"xx-fake-1"}, sameLookups(enabledLookup("eu-west-1")))
	sh := expectDegradedNaming(t, "xx-fake-1", 2)

	ot.run(t, sh, 2)

	assert.Empty(t, ot.calls, "AWS fetchers must not be built when no configured region is usable")
	assert.Equal(t, int32(2), ot.lookups.Load(), "one lookup per account")
}

func TestInitOrgFetchers_DeniedLookupInOneAccountIsUnverified(t *testing.T) {
	ot := newOrgRegionsTest(t, []string{"eu-west-1", "ap-east-1"}, map[string]func(context.Context, awssdk.Config) ([]string, error){
		"111": regionLookupDenied,
		"222": enabledLookup("eu-west-1", "us-east-1"),
	})
	sh := statushandler.NewMockStatusHandlerAPI(t)

	ot.run(t, sh, 2)

	calls := ot.callsByAccount(t, 2)
	require.Len(t, calls, 2)
	assert.Equal(t, awslib.ResolvedRegions{Included: []string{"ap-east-1", "eu-west-1"}, Unverified: true}, calls["111"].regions, "the list as typed")
	assert.Equal(t, awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: false}, calls["222"].regions)
	ot.requireLookedUpWithOwnConfig(t, calls["111"], 2)
	ot.requireLookedUpWithOwnConfig(t, calls["222"], 1)
	sh.AssertNotCalled(t, "Degraded", mock.Anything)
}

func TestInitOrgFetchers_NoConfiguredRegions(t *testing.T) {
	ot := newOrgRegionsTest(t, nil, sameLookups(enabledLookup("eu-west-1", "us-east-1")))

	ot.run(t, statushandler.NewMockStatusHandlerAPI(t), 1)

	require.Len(t, ot.calls, 2)
	for _, call := range ot.calls {
		assert.Equal(t, awslib.ResolvedRegions{}, call.regions)
		assert.Equal(t, awslib.DefaultRegion, call.cfg.Region, "account %s", call.identity.Account)
	}
	assert.Equal(t, int32(0), ot.lookups.Load())
}

func TestInitOrgFetchers_DegradedMessageIsBoundedForLargeOrganizations(t *testing.T) {
	const nAccounts = 50
	accounts := make([]string, 0, nAccounts)
	lookups := map[string]func(context.Context, awssdk.Config) ([]string, error){}
	for i := range nAccounts {
		id := fmt.Sprintf("%03d", i)
		accounts = append(accounts, id)
		lookups[id] = regionNotEnabledLookup
	}
	ot := newOrgRegionsTest(t, []string{"me-south-1", "ap-east-1"}, lookups)

	var degraded []string
	sh := statushandler.NewMockStatusHandlerAPI(t)
	sh.EXPECT().Degraded(mock.Anything).Run(func(msg string) { degraded = append(degraded, msg) }).Return()

	var roleARNs []string
	session := &awsSession{
		config:   fakeOrgAWSConfig("aws", accounts, &roleARNs),
		identity: &cloud.Identity{Account: "000", Partition: "aws"},
	}
	fetchers, err := ot.strategy.initOrgFetchers(t.Context(), session, sh)
	require.NoError(t, err)
	runCycles(t.Context(), fetchers, 1)

	assert.Empty(t, ot.calls)
	require.Len(t, degraded, 1)
	msg := degraded[0]
	assert.Contains(t, msg, "ap-east-1")
	assert.Contains(t, msg, "me-south-1")
	assert.Equal(t, 3, strings.Count(msg, "account "), "names at most 3 accounts: %s", msg)
	assert.Contains(t, msg, fmt.Sprintf("and %d more accounts", nAccounts-3))
	assert.Less(t, len(msg), 1024)
}
