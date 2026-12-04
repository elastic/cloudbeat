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

package awsfetcher

import (
	"context"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/elastic/cloudbeat/internal/dataprovider/providers/cloud"
	"github.com/elastic/cloudbeat/internal/infra/clog"
	"github.com/elastic/cloudbeat/internal/inventory"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

// AccountSlots limits the number of accounts that are fetched at the same time.
// All the account fetchers of an organization share one AccountSlots.
type AccountSlots chan struct{}

// NewAccountSlots returns slots for n accounts. It returns one slot if n is below 1.
func NewAccountSlots(n int) AccountSlots {
	return make(AccountSlots, max(n, 1))
}

// FetchersFactory is the same function type as New. Tests replace it.
type FetchersFactory func(ctx context.Context, logger *clog.Logger, identity *cloud.Identity, cfg aws.Config, statusHandler statushandler.StatusHandlerAPI, regions awslib.ResolvedRegions) []inventory.AssetFetcher

type accountFetcher struct {
	logger        *clog.Logger
	identity      cloud.Identity
	cfg           aws.Config
	statusHandler statushandler.StatusHandlerAPI
	slots         AccountSlots
	regions       awslib.ResolvedRegions
	newFetchers   FetchersFactory
}

// NewAccountFetcher returns a fetcher for all the assets of one member account of an organization.
//
// The fetcher waits for a slot before it starts, so the accounts of an organization are not all fetched at the
// same time. It makes the fetchers of the account when it has a slot and drops them when they finish. This way
// the providers of an account, with one client for each region, are in memory only while the account is fetched.
//
// regions are the resolved regions of the account. newFetchers makes the fetchers of the account; nil means New.
func NewAccountFetcher(logger *clog.Logger, identity cloud.Identity, cfg aws.Config, statusHandler statushandler.StatusHandlerAPI, slots AccountSlots, regions awslib.ResolvedRegions, newFetchers FetchersFactory) inventory.AssetFetcher {
	if newFetchers == nil {
		newFetchers = New
	}
	return &accountFetcher{
		logger:        logger,
		identity:      identity,
		cfg:           cfg,
		statusHandler: statusHandler,
		slots:         slots,
		regions:       regions,
		newFetchers:   newFetchers,
	}
}

func (f *accountFetcher) Fetch(ctx context.Context, assetChannel chan<- inventory.AssetEvent) {
	select {
	case <-ctx.Done():
		return
	case f.slots <- struct{}{}:
	}
	defer func() { <-f.slots }()

	start := time.Now()
	f.logger.Infof("Fetching account %s", f.identity.Account)
	defer func() {
		f.logger.Infof("Fetching account %s - Finished after %s", f.identity.Account, time.Since(start))
	}()

	fetchers := f.newFetchers(ctx, f.logger, &f.identity, f.cfg, f.statusHandler, f.regions)

	var wg sync.WaitGroup
	for _, fetcher := range fetchers {
		wg.Go(func() {
			fetcher.Fetch(ctx, assetChannel)
		})
	}
	wg.Wait()
}
