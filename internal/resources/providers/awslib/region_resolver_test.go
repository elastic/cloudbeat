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

package awslib

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
)

// fakeRegionLookup records the client region of every lookup call. A region
// listed in fail makes the call for that client region fail.
type fakeRegionLookup struct {
	mu      sync.Mutex
	calls   []string
	enabled []string
	fail    map[string]bool
}

func (f *fakeRegionLookup) lookup(_ context.Context, cfg awssdk.Config) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, cfg.Region)
	if f.fail[cfg.Region] {
		return nil, errors.New("lookup failed for " + cfg.Region)
	}
	return f.enabled, nil
}

func (f *fakeRegionLookup) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func newTestRegionResolver(t *testing.T, fake *fakeRegionLookup) *RegionResolver {
	t.Helper()
	ClearAllRegionCache()
	t.Cleanup(ClearAllRegionCache)
	r := NewRegionResolver()
	r.lookup = fake.lookup
	return r
}

// cachedAllRegions reads the all-region cache through a cached selector whose
// underlying selector fails the test if it is ever called.
func cachedAllRegions(t *testing.T) []string {
	t.Helper()
	mocked := &MockRegionsSelector{}
	selector := newCachedRegionSelector(mocked, allRegionCacheKey, allRegionCacheTTL)
	got, err := selector.Regions(t.Context(), *awssdk.NewConfig())
	require.NoError(t, err)
	mocked.AssertNotCalled(t, "Regions")

	// The exported selector reads the same cache entry.
	fromExported, err := AllRegionSelector().Regions(t.Context(), *awssdk.NewConfig())
	require.NoError(t, err)
	assert.Equal(t, got, fromExported)
	return got
}

func TestRegionResolver_EmptyConfigured(t *testing.T) {
	for _, configured := range [][]string{nil, {}, {"*"}, {" "}} {
		fake := &fakeRegionLookup{enabled: []string{"eu-west-1"}}
		r := newTestRegionResolver(t, fake)

		got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
		require.NoError(t, err)
		assert.Nil(t, got.Included)
		assert.False(t, got.Unverified)
		assert.Empty(t, fake.recorded())

		_, ok := ristrettoCache.Get(allRegionCacheKey)
		assert.False(t, ok, "the all-region cache must not be seeded")
	}
}

func TestRegionResolver_FirstLookupSucceeds(t *testing.T) {
	fake := &fakeRegionLookup{enabled: []string{"eu-west-1", "us-east-1", "us-west-2"}}
	r := newTestRegionResolver(t, fake)

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu-west-1", "us-east-1", "xx-fake-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"eu-west-1", "us-east-1"}, got.Included)
	assert.False(t, got.Unverified)
	assert.Equal(t, []string{"eu-west-1"}, fake.recorded())
}

func TestRegionResolver_FallsBackToNextRegion(t *testing.T) {
	fake := &fakeRegionLookup{
		enabled: []string{"eu-west-1", "us-east-1", "us-west-2"},
		fail:    map[string]bool{"eu-west-1": true},
	}
	r := newTestRegionResolver(t, fake)

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"xx-fake-1", "us-east-1", "eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"eu-west-1", "us-east-1"}, got.Included)
	assert.False(t, got.Unverified)
	assert.Equal(t, []string{"eu-west-1", "us-east-1"}, fake.recorded())
}

func TestRegionResolver_AllLookupsFail(t *testing.T) {
	fake := &fakeRegionLookup{fail: map[string]bool{"eu-west-1": true, "us-east-1": true, "xx-fake-1": true}}
	r := newTestRegionResolver(t, fake)

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{" US-EAST-1", "eu-west-1", "xx-fake-1", "eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"eu-west-1", "us-east-1", "xx-fake-1"}, got.Included)
	assert.True(t, got.Unverified)
	assert.Equal(t, []string{"eu-west-1", "us-east-1", "xx-fake-1"}, fake.recorded())
}

func TestRegionResolver_NoUsableRegions(t *testing.T) {
	fake := &fakeRegionLookup{enabled: []string{"eu-west-1"}}
	r := newTestRegionResolver(t, fake)

	_, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"xx-fake-1"}, testhelper.NewLogger(t))
	require.ErrorIs(t, err, ErrNoUsableRegions)
	assert.Contains(t, err.Error(), "xx-fake-1")

	// The error outcome is memoised too.
	_, err = r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"xx-fake-1"}, testhelper.NewLogger(t))
	require.ErrorIs(t, err, ErrNoUsableRegions)
	assert.Len(t, fake.recorded(), 1)
}

func TestRegionResolver_SecondResolveIsMemoised(t *testing.T) {
	fake := &fakeRegionLookup{enabled: []string{"eu-west-1", "us-east-1", "us-west-2"}}
	r := newTestRegionResolver(t, fake)
	configured := []string{"eu-west-1", "us-east-1", "xx-fake-1"}

	first, err := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.NoError(t, err)
	second, err := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.NoError(t, err)

	assert.Equal(t, first, second)
	assert.Len(t, fake.recorded(), 1)
}

func TestRegionResolver_ConcurrentResolveLooksUpOnce(t *testing.T) {
	fake := &fakeRegionLookup{enabled: []string{"eu-west-1", "us-east-1"}}
	r := newTestRegionResolver(t, fake)

	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"us-east-1"}, testhelper.NewLogger(t))
			assert.NoError(t, err)
			assert.Equal(t, []string{"us-east-1"}, got.Included)
		}()
	}
	wg.Wait()
	assert.Len(t, fake.recorded(), 1)
}

func TestRegionResolver_SeedsAllRegionCacheOnSuccess(t *testing.T) {
	fake := &fakeRegionLookup{enabled: []string{"eu-west-1", "us-east-1", "us-west-2"}}
	r := newTestRegionResolver(t, fake)

	_, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)

	assert.Equal(t, []string{"eu-west-1", "us-east-1", "us-west-2"}, cachedAllRegions(t))
}

func TestRegionResolver_SeedsAllRegionCacheOnTotalFailure(t *testing.T) {
	fake := &fakeRegionLookup{fail: map[string]bool{"eu-west-1": true, "us-east-1": true}}
	r := newTestRegionResolver(t, fake)

	_, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"us-east-1", "eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)

	assert.Equal(t, []string{"eu-west-1", "us-east-1"}, cachedAllRegions(t))
}

func TestRegionResolver_SeededCacheUsesAllRegionTTL(t *testing.T) {
	fake := &fakeRegionLookup{enabled: []string{"eu-west-1"}}
	r := newTestRegionResolver(t, fake)

	_, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)

	ttl, ok := ristrettoCache.GetTTL(allRegionCacheKey)
	require.True(t, ok)
	assert.Greater(t, ttl, allRegionCacheTTL-time.Minute)
}

func TestNewRegionResolverWithLookup(t *testing.T) {
	ClearAllRegionCache()
	t.Cleanup(ClearAllRegionCache)
	fake := &fakeRegionLookup{enabled: []string{"eu-west-1", "us-east-1"}}
	r := NewRegionResolverWithLookup(fake.lookup)

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"us-east-1", "xx-fake-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"us-east-1"}, got.Included)
	assert.False(t, got.Unverified)
	assert.Equal(t, []string{"us-east-1"}, fake.recorded())
}

func TestRegionResolver_UnverifiedSeedIsClearedByLaterResolverWithoutList(t *testing.T) {
	failing := &fakeRegionLookup{fail: map[string]bool{"eu-west-1": true}}
	first := newTestRegionResolver(t, failing)
	got, err := first.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	require.True(t, got.Unverified)
	_, ok := ristrettoCache.Get(allRegionCacheKey)
	require.True(t, ok, "the unverified list is seeded")

	// A config change re-creates the benchmark in the same process with a new
	// resolver; the list is removed.
	unused := &fakeRegionLookup{}
	second := NewRegionResolverWithLookup(unused.lookup)
	got, err = second.Resolve(t.Context(), *awssdk.NewConfig(), nil, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Nil(t, got.Included)
	assert.Empty(t, unused.recorded())

	_, ok = ristrettoCache.Get(allRegionCacheKey)
	assert.False(t, ok, "the unverified list must not outlive the configuration that typed it")
}

func TestRegionResolver_VerifiedSeedIsKeptByLaterResolverWithoutList(t *testing.T) {
	working := &fakeRegionLookup{enabled: []string{"eu-west-1", "us-east-1"}}
	first := newTestRegionResolver(t, working)
	_, err := first.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)

	second := NewRegionResolverWithLookup((&fakeRegionLookup{}).lookup)
	_, err = second.Resolve(t.Context(), *awssdk.NewConfig(), nil, testhelper.NewLogger(t))
	require.NoError(t, err)

	// The enabled regions are the account's real list, so they stay cached.
	assert.Equal(t, []string{"eu-west-1", "us-east-1"}, cachedAllRegions(t))
}

func TestRegionResolver_IncludedDoesNotShareTheCachedSlice(t *testing.T) {
	fake := &fakeRegionLookup{fail: map[string]bool{"eu-west-1": true, "us-east-1": true}}
	r := newTestRegionResolver(t, fake)

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu-west-1", "us-east-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	require.True(t, got.Unverified)

	got.Included[0] = "xx-changed-1"

	assert.Equal(t, []string{"eu-west-1", "us-east-1"}, cachedAllRegions(t))
	again, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu-west-1", "us-east-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"eu-west-1", "us-east-1"}, again.Included, "the memoised result is not changed by a caller")
}

func TestRegionResolver_CancelledContextIsNotMemoised(t *testing.T) {
	var (
		mu     sync.Mutex
		rounds []string
	)
	lookup := func(ctx context.Context, cfg awssdk.Config) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		rounds = append(rounds, cfg.Region)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return []string{"eu-west-1", "us-east-1"}, nil
	}
	ClearAllRegionCache()
	t.Cleanup(ClearAllRegionCache)
	r := NewRegionResolverWithLookup(lookup)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := r.Resolve(cancelled, *awssdk.NewConfig(), []string{"eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.True(t, got.Unverified)
	assert.Equal(t, []string{"eu-west-1"}, got.Included)
	_, ok := ristrettoCache.Get(allRegionCacheKey)
	assert.False(t, ok, "a cancelled lookup must not seed the all-region cache")

	got, err = r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.False(t, got.Unverified)
	assert.Equal(t, []string{"eu-west-1"}, got.Included)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"eu-west-1", "eu-west-1"}, rounds, "the second call looks the regions up again")
}
