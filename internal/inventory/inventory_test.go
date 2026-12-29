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
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/elastic/beats/v7/libbeat/beat"
	libevents "github.com/elastic/beats/v7/libbeat/beat/events"
	"github.com/elastic/beats/v7/pkg/mapstr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"github.com/elastic/cloudbeat/internal/resources/utils/pointers"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
)

func TestAssetInventory_Run(t *testing.T) {
	var emptyRef *any
	now := func() time.Time { return time.Date(2024, 1, 1, 1, 1, 1, 0, time.Local) }
	entity := Entity{
		Id:     "arn:aws:ec2:us-east::ec2/234567890",
		Name:   "test-server",
		Source: pointers.Ref(AwsCloudProvider),
		AssetClassification: AssetClassification{
			Category: CategoryInfrastructure,
			Type:     "Virtual Machine",
		},
		Raw: emptyRef,
	}
	expected := []beat.Event{
		{
			Meta:      mapstr.M{libevents.FieldMetaIndex: "logs-cloud_asset_inventory.asset_inventory-infrastructure_virtual_machine-default"},
			Timestamp: now(),
			Fields: mapstr.M{
				"entity": entity,
				"event": Event{
					Kind:     "asset",
					Module:   "asset_discovery",
					Dataset:  "asset_discovery.aws",
					Category: []string{"database"},
				},
				"labels": map[string]string{"Name": "test-server", "key": "value"},
				"cloud": &Cloud{
					Provider: AwsCloudProvider,
					Region:   "us-east",
				},
				"host": &Host{
					Architecture: string(types.ArchitectureValuesX8664),
					Type:         "instance-type",
					ID:           "i-a2",
					Entity:       &entity,
				},
				"network": &Network{
					Name: "vpc-id",
				},
				"user": &User{
					ID:     "a123123",
					Name:   "name",
					Entity: &entity,
				},
				"related.entity": []string{"arn:aws:ec2:us-east::ec2/234567890"},
				"tags":           []string{"foo", "bar"},
				"orchestrator": &Orchestrator{
					Type: "kubernetes",
				},
				"container": &Container{},
				"organization": &Organization{
					ID: "org-id",
				},
				"fass": &Fass{
					Name: "fass",
				},
				"url": &URL{
					Full: "https://example.com",
				},
			},
		},
	}

	publishedCh := make(chan []beat.Event)
	publisher := NewMockAssetPublisher(t)
	publisher.EXPECT().PublishAll(mock.Anything).Run(func(e []beat.Event) {
		publishedCh <- e
	})

	fetcher := NewMockAssetFetcher(t)
	fetcher.EXPECT().Fetch(mock.Anything, mock.Anything).Run(func(_ context.Context, assetChannel chan<- AssetEvent) {
		assetChannel <- NewAssetEvent(
			AssetClassification{
				Category: CategoryInfrastructure,
				Type:     "Virtual Machine",
			},
			"arn:aws:ec2:us-east::ec2/234567890",
			"test-server",
			WithLabels(map[string]string{"Name": "test-server", "key": "value"}),
			WithCloud(Cloud{
				Provider: AwsCloudProvider,
				Region:   "us-east",
			}),
			WithHost(Host{
				Architecture: string(types.ArchitectureValuesX8664),
				Type:         "instance-type",
				ID:           "i-a2",
			}),
			WithUser(User{
				ID:   "a123123",
				Name: "name",
			}),
			WithNetwork(Network{
				Name: "vpc-id",
			}),
			WithContainer(Container{}),
			WithOrchestrator(Orchestrator{
				Type: "kubernetes",
			}),
			WithOrganization(Organization{
				ID: "org-id",
			}),
			WithFass(Fass{
				Name: "fass",
			}),
			WithURL(URL{
				Full: "https://example.com",
			}),
			WithTags([]string{"foo", "bar"}),
		)
	})

	logger := testhelper.NewLogger(t)
	inventory := AssetInventory{
		logger:              logger,
		fetchers:            []AssetFetcher{fetcher},
		publisher:           publisher,
		bufferFlushInterval: 1 * time.Millisecond,
		bufferMaxSize:       1,
		period:              24 * time.Hour,
		assetCh:             make(chan AssetEvent),
		now:                 now,
		namespace:           "default",
	}

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	go func() {
		inventory.Run(ctx)
	}()

	select {
	case <-ctx.Done():
		t.Error("Context done without receiving any events")
	case received := <-publishedCh:
		inventory.Stop()
		assert.ElementsMatch(t, received, expected)
	}
}

func TestAssetInventory_Period(t *testing.T) {
	testhelper.SkipLong(t)
	now := func() time.Time { return time.Date(2024, 1, 1, 1, 1, 1, 0, time.Local) }

	var cycleCounter int64

	publisher := NewMockAssetPublisher(t)
	publisher.EXPECT().PublishAll(mock.Anything).Maybe()

	fetcher := NewMockAssetFetcher(t)
	fetcher.EXPECT().Fetch(mock.Anything, mock.Anything).Run(func(_ context.Context, _ chan<- AssetEvent) {
		atomic.AddInt64(&cycleCounter, 1)
	})

	logger := testhelper.NewLogger(t)
	inventory := AssetInventory{
		logger:              logger,
		fetchers:            []AssetFetcher{fetcher},
		publisher:           publisher,
		bufferFlushInterval: 10 * time.Millisecond,
		bufferMaxSize:       1,
		period:              500 * time.Millisecond,
		assetCh:             make(chan AssetEvent),
		now:                 now,
		namespace:           "default",
	}

	// Run it enough for 2 cycles to finish; one starts immediately, the other after 500 milliseconds
	ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
	defer cancel()

	go func() {
		inventory.Run(ctx)
	}()

	<-ctx.Done()
	val := atomic.LoadInt64(&cycleCounter)
	assert.Equal(t, int64(2), val, "Expected to run 2 cycles, got %d", val)
}

func TestAssetInventory_DoesNotStartACycleWhileOneIsRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := func() time.Time { return time.Date(2024, 1, 1, 1, 1, 1, 0, time.Local) }

		publisher := NewMockAssetPublisher(t)
		publisher.EXPECT().PublishAll(mock.Anything).Maybe()

		var cycles atomic.Int64
		finishCycle := make(chan struct{})
		fetcher := NewMockAssetFetcher(t)
		fetcher.EXPECT().Fetch(mock.Anything, mock.Anything).Run(func(_ context.Context, _ chan<- AssetEvent) {
			cycles.Add(1)
			<-finishCycle
		})

		inventory := AssetInventory{
			logger:              testhelper.NewLogger(t),
			fetchers:            []AssetFetcher{fetcher},
			publisher:           publisher,
			bufferFlushInterval: 10 * time.Second,
			bufferMaxSize:       1,
			period:              time.Minute,
			assetCh:             make(chan AssetEvent),
			now:                 now,
			namespace:           "default",
		}

		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			inventory.Run(ctx)
		}()

		// The period ends 3 times while the first cycle is running.
		time.Sleep(3*time.Minute + 30*time.Second)
		synctest.Wait()
		assert.EqualValues(t, 1, cycles.Load(), "a cycle must not start while the first cycle is running")

		// The first cycle finishes, so the next period starts a cycle.
		finishCycle <- struct{}{}
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.EqualValues(t, 2, cycles.Load(), "a cycle must start in the period after the first cycle finished")

		finishCycle <- struct{}{}
		cancel()
		<-stopped
	})
}

// TestAssetInventory_DoesNotStartACycleWhenAFetcherNeverReturns shows what the asset inventory does when a fetcher
// never returns. A fetcher has no duration limit, so its cycle never finishes: no other cycle starts, and each
// period logs a warning. The assets of the other fetchers are still published, and Run still returns when its
// context is done.
func TestAssetInventory_DoesNotStartACycleWhenAFetcherNeverReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := func() time.Time { return time.Date(2024, 1, 1, 1, 1, 1, 0, time.Local) }

		var published atomic.Int64
		publisher := NewMockAssetPublisher(t)
		publisher.EXPECT().PublishAll(mock.Anything).Run(func(events []beat.Event) {
			published.Add(int64(len(events)))
		}).Maybe()

		// This fetcher does not return when its context is done, as a call without a timeout does not.
		// The test lets it return at the end, so that no goroutine is left when the test finishes.
		var stuckCycles atomic.Int64
		letReturn := make(chan struct{})
		stuck := NewMockAssetFetcher(t)
		stuck.EXPECT().Fetch(mock.Anything, mock.Anything).Run(func(_ context.Context, _ chan<- AssetEvent) {
			stuckCycles.Add(1)
			<-letReturn
		})

		var healthyCycles atomic.Int64
		healthy := NewMockAssetFetcher(t)
		healthy.EXPECT().Fetch(mock.Anything, mock.Anything).Run(func(_ context.Context, assetChannel chan<- AssetEvent) {
			healthyCycles.Add(1)
			assetChannel <- NewAssetEvent(AssetClassificationAwsEc2Instance, "id", "name")
		})

		logger, logs := testhelper.NewObserverLogger(t)
		inventory := AssetInventory{
			logger:              logger,
			fetchers:            []AssetFetcher{stuck, healthy},
			publisher:           publisher,
			bufferFlushInterval: 10 * time.Second,
			bufferMaxSize:       1,
			period:              time.Minute,
			assetCh:             make(chan AssetEvent),
			now:                 now,
			namespace:           "default",
		}

		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			inventory.Run(ctx)
		}()

		// The period ends 3 times and the fetcher has not returned.
		time.Sleep(3*time.Minute + 30*time.Second)
		synctest.Wait()
		assert.EqualValues(t, 1, stuckCycles.Load(), "a cycle must not start while a fetcher of the first cycle is running")
		assert.EqualValues(t, 1, healthyCycles.Load(), "a cycle must not start while a fetcher of the first cycle is running")
		assert.EqualValues(t, 1, published.Load(), "the asset of the fetcher that returned must be published")
		assert.Equal(t, 3, logs.FilterMessageSnippet("not starting a new cycle").Len(), "each period must log a warning")

		// Run returns when its context is done. It does not wait for the fetcher.
		cancel()
		<-stopped

		close(letReturn)
		synctest.Wait()
	})
}

func TestAssetInventory_RunAllFetchersOnce(t *testing.T) {
	now := func() time.Time { return time.Date(2024, 1, 1, 1, 1, 1, 0, time.Local) }
	publisher := NewMockAssetPublisher(t)
	publisher.EXPECT().PublishAll(mock.Anything).Maybe()

	fetchers := []AssetFetcher{}
	fetcherCounters := [](*int64){}
	for range 5 {
		fetcher := NewMockAssetFetcher(t)
		counter := int64(0)
		fetcher.EXPECT().Fetch(mock.Anything, mock.Anything).Run(func(_ context.Context, _ chan<- AssetEvent) {
			atomic.AddInt64(&counter, 1)
		})
		fetchers = append(fetchers, fetcher)
		fetcherCounters = append(fetcherCounters, &counter)
	}

	logger := testhelper.NewLogger(t)
	inventory := AssetInventory{
		logger:              logger,
		fetchers:            fetchers,
		publisher:           publisher,
		bufferFlushInterval: 10 * time.Millisecond,
		bufferMaxSize:       1,
		period:              24 * time.Hour,
		assetCh:             make(chan AssetEvent),
		now:                 now,
		namespace:           "default",
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	inventory.runAllFetchersOnce(ctx)
	<-ctx.Done()

	// Check that EVERY fetcher has been called EXACTLY ONCE
	for _, counter := range fetcherCounters {
		val := atomic.LoadInt64(counter)
		assert.Equal(t, int64(1), val, "Expected to run once, got %d", val)
	}
}
