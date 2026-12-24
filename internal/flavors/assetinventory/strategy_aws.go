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

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"go.uber.org/zap"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/dataprovider/providers/cloud"
	"github.com/elastic/cloudbeat/internal/infra/clog"
	"github.com/elastic/cloudbeat/internal/inventory"
	"github.com/elastic/cloudbeat/internal/inventory/awsfetcher"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

func (s *strategy) getInitialAWSConfig(ctx context.Context, cfg *config.Config) (*awssdk.Config, error) {
	if cfg.CloudConfig.Aws.CloudConnectors {
		return awslib.InitializeAWSConfigCloudConnectors(ctx, cfg.CloudConfig.Aws)
	}

	return awslib.InitializeAWSConfig(cfg.CloudConfig.Aws.Cred, s.logger.Logger)
}

// awsSession is the aws.Config made from the configuration and the identity of its credentials.
type awsSession struct {
	config   awssdk.Config
	identity *cloud.Identity
}

// getAWSSession makes the aws.Config from the configuration and gets the identity of the credentials.
func (s *strategy) getAWSSession(ctx context.Context) (*awsSession, error) {
	awsConfig, err := s.getInitialAWSConfig(ctx, s.cfg)
	if err != nil {
		return nil, err
	}

	idProvider := awslib.IdentityProvider{Logger: s.logger}
	awsIdentity, err := idProvider.GetIdentity(ctx, *awsConfig)
	if err != nil {
		return nil, err
	}

	return &awsSession{config: *awsConfig, identity: awsIdentity}, nil
}

func (s *strategy) initAwsFetchers(ctx context.Context, statusHandler statushandler.StatusHandlerAPI) ([]inventory.AssetFetcher, error) {
	s.logger.Infof("initializing asset inventory aws (cloud connectors %t)", s.cfg.CloudConfig.Aws.CloudConnectors)

	var session *awsSession
	err := awslib.WithGovCloudFallback(s.logger, &s.cfg.CloudConfig.Aws.Cred.DefaultRegion, func() error {
		var err error
		session, err = s.getAWSSession(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}

	// Early exit if we're scanning the entire account.
	if s.cfg.CloudConfig.Aws.AccountType == config.SingleAccount {
		return s.initSingleAccountFetchers(ctx, session, statusHandler), nil
	}

	return s.initOrgFetchers(ctx, session, statusHandler)
}

func (s *strategy) initSingleAccountFetchers(ctx context.Context, session *awsSession, statusHandler statushandler.StatusHandlerAPI) []inventory.AssetFetcher {
	if s.regionResolver == nil {
		s.regionResolver = awslib.NewRegionResolver()
	}
	resolved, err := s.resolveRegions(ctx, s.regionResolver, session.config, s.logger)
	if err != nil {
		return s.noUsableRegionsFetchers(err, statusHandler)
	}
	session.config.Region = awslib.BaseRegion(session.config.Region, resolved.Included)
	return s.awsFetchersFactory()(ctx, s.logger, session.identity, session.config, statusHandler, resolved)
}

func (s *strategy) initOrgFetchers(ctx context.Context, session *awsSession, statusHandler statushandler.StatusHandlerAPI) ([]inventory.AssetFetcher, error) {
	orgIAMRoleNamesProvider := getOrgIAMRoleNamesProvider(s.cfg.CloudConfig.Aws)

	// Assume audit roles per selected account and generate fetchers for them
	// The roles are in the partition of the caller identity (for example "aws-us-gov").
	rootRoleConfig := assumeRole(
		sts.NewFromConfig(session.config),
		session.config,
		awslib.IAMRoleARN(session.identity.Partition, session.identity.Account, orgIAMRoleNamesProvider.RootRoleName()),
	)
	accountProvider := &awslib.AccountProvider{}
	accountIdentities, err := accountProvider.ListAccounts(ctx, s.logger, rootRoleConfig)
	if err != nil {
		return nil, err
	}
	newRegionResolver := s.newRegionResolver
	if newRegionResolver == nil {
		newRegionResolver = func(string) *awslib.RegionResolver { return awslib.NewRegionResolver() }
	}
	// The fetcher of each account takes one of these slots while it runs, so that the memory in use does not grow
	// with the number of accounts in the organization.
	accountSlots := inventory.NewAccountSlots(s.cfg.CloudConfig.AccountConcurrency())
	var (
		fetchers []inventory.AssetFetcher
		resolved int
		failures []string
	)
	stsClient := sts.NewFromConfig(rootRoleConfig)
	for _, identity := range accountIdentities {
		assumedRoleConfig := assumeRole(
			stsClient,
			rootRoleConfig,
			awslib.IAMRoleARN(identity.Partition, identity.Account, orgIAMRoleNamesProvider.MemberRoleName()),
		)
		if ok := awslib.CredentialsValid(ctx, assumedRoleConfig, s.logger); !ok {
			// role does not exist, skip identity/account
			s.logger.Infof("Skipping identity on purpose %+v", identity)
			continue
		}
		// Opt-in regions are enabled per account, so each account's regions
		// are resolved with its own config.
		resolved++
		accountLog := s.logger.WithOptions(zap.Fields(zap.String("cloud.account.id", identity.Account)))
		regions, err := s.resolveRegions(ctx, newRegionResolver(identity.Account), assumedRoleConfig, accountLog)
		if err != nil {
			accountLog.Warnf("AWS account %s is not scanned: %v", identity.Account, err)
			failures = append(failures, fmt.Sprintf("account %s: %v", identity.Account, err))
			continue
		}
		assumedRoleConfig.Region = awslib.BaseRegion(assumedRoleConfig.Region, regions.Included)
		// The regions of the account are resolved here, once. Its fetchers are made each time the account is
		// fetched, while the account holds a slot, so making them must stay cheap. Today the providers only make
		// their clients, with one exception: when no regions are configured, they ask the region selector for
		// the enabled regions. That is one DescribeRegions call for the account in a cycle, because the selector
		// caches the answer for the credentials of the account.
		fetchers = append(fetchers, inventory.NewAccountFetcher(s.logger, identity.Account, accountSlots,
			func(ctx context.Context) []inventory.AssetFetcher {
				return s.awsFetchersFactory()(ctx, s.logger, &identity, assumedRoleConfig, statusHandler, regions)
			}))
	}

	if resolved > 0 && len(failures) == resolved {
		return s.noUsableRegionsFetchers(awslib.NoUsableAccountsError(s.cfg.CloudConfig.Aws.Regions, failures), statusHandler), nil
	}
	s.logger.Infof("Fetching %d accounts, %d at the same time", len(fetchers), cap(accountSlots))

	return fetchers, nil
}

// resolveRegions resolves the configured regions of one account with resolver
// and cfg. resolver remembers the outcome.
func (s *strategy) resolveRegions(ctx context.Context, resolver *awslib.RegionResolver, cfg awssdk.Config, log *clog.Logger) (awslib.ResolvedRegions, error) {
	resolved, err := resolver.Resolve(ctx, cfg, s.cfg.CloudConfig.Aws.Regions, log)
	if err != nil && !errors.Is(err, awslib.ErrNoUsableRegions) {
		err = fmt.Errorf("failed to resolve AWS regions %v: %w", s.cfg.CloudConfig.Aws.Regions, err)
	}
	return resolved, err
}

func (s *strategy) awsFetchersFactory() func(context.Context, *clog.Logger, *cloud.Identity, awssdk.Config, statushandler.StatusHandlerAPI, awslib.ResolvedRegions) []inventory.AssetFetcher {
	if s.newAWSFetchers != nil {
		return s.newAWSFetchers
	}
	return awsfetcher.New
}

// noUsableRegionsFetchers logs err and returns, instead of the AWS fetchers, a
// single fetcher that scans nothing and reports err as degraded. The inventory
// runs every fetcher once per period, so the placeholder re-asserts the
// degraded status every cycle until the configuration changes; the status
// handler drops a message it already holds, so the status is not re-sent.
func (s *strategy) noUsableRegionsFetchers(err error, statusHandler statushandler.StatusHandlerAPI) []inventory.AssetFetcher {
	s.logger.Error(err.Error())
	return []inventory.AssetFetcher{&degradedFetcher{statusHandler: statusHandler, message: err.Error()}}
}

// degradedFetcher fetches no assets and reports message as degraded each time
// it runs.
type degradedFetcher struct {
	statusHandler statushandler.StatusHandlerAPI
	message       string
}

func (f *degradedFetcher) Fetch(_ context.Context, _ chan<- inventory.AssetEvent) {
	if f.statusHandler != nil {
		f.statusHandler.Degraded(f.message)
	}
}

func assumeRole(client stscreds.AssumeRoleAPIClient, cfg awssdk.Config, arn string) awssdk.Config {
	cfg.Credentials = awssdk.NewCredentialsCache(stscreds.NewAssumeRoleProvider(client, arn))
	return cfg
}

func getOrgIAMRoleNamesProvider(cfg config.AwsConfig) awslib.OrgIAMRoleNamesProvider {
	if cfg.CloudConnectors {
		return awslib.BenchmarkOrgIAMRoleNamesProvider{} // for reusability with CSPM when cloud connectors are enabled.
	}
	return awslib.AssetDiscoveryOrgIAMRoleNamesProvider{}
}
