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

package inventory

import (
	"context"
	"sync"
	"time"

	"github.com/elastic/cloudbeat/internal/infra/clog"
)

// AccountSlots limits the number of accounts that are fetched at the same time.
// All the account fetchers of an organization share one AccountSlots.
type AccountSlots chan struct{}

// NewAccountSlots returns slots for n accounts. It returns one slot if n is below 1.
func NewAccountSlots(n int) AccountSlots {
	return make(AccountSlots, max(n, 1))
}

// AccountFetchersFactory makes the fetchers of one account.
//
// The account fetcher calls it in every cycle, after the account gets a slot, and drops the fetchers when they
// finish. The time it takes is time that the account holds its slot, so it must be cheap: work that is needed
// once for an account (for example resolving its regions) belongs before the factory, not in it.
type AccountFetchersFactory func(ctx context.Context) []AssetFetcher

type accountFetcher struct {
	logger      *clog.Logger
	account     string
	slots       AccountSlots
	newFetchers AccountFetchersFactory
}

// NewAccountFetcher returns a fetcher for all the assets of one account of an organization.
// An account is an AWS account, an Azure subscription or a GCP project.
//
// A provider that makes fetchers for each account of an organization gives the asset inventory one account
// fetcher for each account, instead of the fetchers of all the accounts. The account fetcher waits for a slot
// before it starts, so the accounts are not all fetched at the same time. It makes the fetchers of the account
// when it has a slot and drops them when they finish. This way the fetchers of an account, with their clients,
// are in memory only while the account is fetched.
func NewAccountFetcher(logger *clog.Logger, account string, slots AccountSlots, newFetchers AccountFetchersFactory) AssetFetcher {
	return &accountFetcher{
		logger:      logger,
		account:     account,
		slots:       slots,
		newFetchers: newFetchers,
	}
}

func (f *accountFetcher) Fetch(ctx context.Context, assetChannel chan<- AssetEvent) {
	select {
	case <-ctx.Done():
		return
	case f.slots <- struct{}{}:
	}
	defer func() { <-f.slots }()

	start := time.Now()
	f.logger.Infof("Fetching account %s", f.account)
	defer func() {
		f.logger.Infof("Fetching account %s - Finished after %s", f.account, time.Since(start))
	}()

	var wg sync.WaitGroup
	for _, fetcher := range f.newFetchers(ctx) {
		wg.Go(func() {
			fetcher.Fetch(ctx, assetChannel)
		})
	}
	wg.Wait()
}
