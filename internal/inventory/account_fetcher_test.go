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
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"

	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
)

type fetcherFunc func(ctx context.Context, assetChannel chan<- AssetEvent)

func (f fetcherFunc) Fetch(ctx context.Context, assetChannel chan<- AssetEvent) {
	f(ctx, assetChannel)
}

// storeMax stores n in v if n is above the value of v.
func storeMax(v *atomic.Int64, n int64) {
	for {
		current := v.Load()
		if n <= current || v.CompareAndSwap(current, n) {
			return
		}
	}
}

func TestNewAccountSlots(t *testing.T) {
	assert.Equal(t, 5, cap(NewAccountSlots(5)))
	assert.Equal(t, 1, cap(NewAccountSlots(1)))
	assert.Equal(t, 1, cap(NewAccountSlots(0)), "a number of slots below 1 gives one slot")
	assert.Equal(t, 1, cap(NewAccountSlots(-3)), "a number of slots below 1 gives one slot")
}

func TestAccountFetcher_FetchesAtMostTheSlotsAtTheSameTime(t *testing.T) {
	const (
		accounts = 10
		limit    = 3
	)

	synctest.Test(t, func(t *testing.T) {
		var built, running, maxRunning atomic.Int64
		release := make(chan struct{})
		slots := NewAccountSlots(limit)

		var wg sync.WaitGroup
		for i := range accounts {
			fetcher := NewAccountFetcher(testhelper.NewLogger(t), fmt.Sprint(i), slots,
				func(context.Context) []AssetFetcher {
					built.Add(1)
					return []AssetFetcher{fetcherFunc(func(context.Context, chan<- AssetEvent) {
						storeMax(&maxRunning, running.Add(1))
						<-release
						running.Add(-1)
					})}
				})
			wg.Go(func() {
				fetcher.Fetch(t.Context(), make(chan AssetEvent))
			})
		}

		for finished := 0; finished < accounts; {
			// All the goroutines are blocked: the accounts with a slot on release, the others on the slots.
			synctest.Wait()
			withSlot := min(limit, accounts-finished)
			assert.EqualValues(t, withSlot, running.Load(), "accounts being fetched after %d finished", finished)
			assert.EqualValues(t, finished+withSlot, built.Load(), "accounts with fetchers made after %d finished", finished)

			for range withSlot {
				release <- struct{}{}
			}
			finished += withSlot
		}

		wg.Wait()
		assert.EqualValues(t, accounts, built.Load())
		assert.EqualValues(t, limit, maxRunning.Load())
		assert.Empty(t, slots, "every slot is free after the accounts are fetched")
	})
}

func TestAccountFetcher_FetchesAllTheFetchersOfTheAccount(t *testing.T) {
	slots := NewAccountSlots(1)
	fetcher := NewAccountFetcher(testhelper.NewLogger(t), "account-1", slots,
		func(context.Context) []AssetFetcher {
			assetFetcher := func(id string) AssetFetcher {
				return fetcherFunc(func(_ context.Context, assetChannel chan<- AssetEvent) {
					assetChannel <- NewAssetEvent(AssetClassification{Category: CategoryInfrastructure, Type: "Virtual Machine"}, id, id)
				})
			}
			return []AssetFetcher{assetFetcher("first"), assetFetcher("second"), assetFetcher("third")}
		})

	assetCh := make(chan AssetEvent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		fetcher.Fetch(t.Context(), assetCh)
	}()

	var gotIDs []string
	for range 3 {
		gotIDs = append(gotIDs, (<-assetCh).Entity.Id)
	}
	<-done

	assert.ElementsMatch(t, []string{"first", "second", "third"}, gotIDs)
	assert.Empty(t, slots, "the slot is free after the account is fetched")
}

func TestAccountFetcher_DoesNotFetchWhenContextIsDoneBeforeItHasASlot(t *testing.T) {
	slots := NewAccountSlots(1)
	slots <- struct{}{} // another account has the only slot

	fetcher := NewAccountFetcher(testhelper.NewLogger(t), "account-1", slots,
		func(context.Context) []AssetFetcher {
			t.Error("the fetchers of the account must not be made")
			return nil
		})

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fetcher.Fetch(ctx, make(chan AssetEvent))

	assert.Len(t, slots, 1, "the slot of the other account is still taken")
}
