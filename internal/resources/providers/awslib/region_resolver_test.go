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
	"net"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
)

// fakeRegionLookup records the client region of every lookup call. A region
// in errs makes the call for that client region return that error; a region
// listed in fail makes it return a generic error.
type fakeRegionLookup struct {
	mu      sync.Mutex
	calls   []string
	enabled []string
	fail    map[string]bool
	errs    map[string]error
}

func (f *fakeRegionLookup) lookup(_ context.Context, cfg awssdk.Config) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, cfg.Region)
	if err, ok := f.errs[cfg.Region]; ok {
		return nil, err
	}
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

// describeRegionsError wraps err the way the SDK wraps the errors of an EC2
// DescribeRegions call.
func describeRegionsError(err error) error {
	return &smithy.OperationError{
		ServiceID:     "EC2",
		OperationName: "DescribeRegions",
		Err: &awshttp.ResponseError{
			ResponseError: &smithyhttp.ResponseError{
				Response: &smithyhttp.Response{Response: &http.Response{}},
				Err:      err,
			},
		},
	}
}

// endpointNotFoundError is the error chain the SDK returns for a region that
// does not exist: the endpoint host name has no DNS record, so the request is
// never sent.
func endpointNotFoundError(region string) error {
	host := "ec2." + region + ".amazonaws.com"
	return describeRegionsError(&smithyhttp.RequestSendError{
		Err: &url.Error{
			Op:  "Post",
			URL: "https://" + host + "/",
			Err: &net.OpError{
				Op:  "dial",
				Net: "tcp",
				Err: &net.DNSError{Err: "no such host", Name: host, IsNotFound: true},
			},
		},
	})
}

// apiError is the error chain the SDK returns when EC2 answers with code.
func apiError(code string) error {
	return describeRegionsError(&smithy.GenericAPIError{Code: code, Message: code + " message"})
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

// requireNoUsableRegions resolves configured twice and checks that both calls
// return the memoised ErrNoUsableRegions after one lookup per listed region,
// without seeding the all-region cache.
func requireNoUsableRegions(t *testing.T, singleAccount bool, fake *fakeRegionLookup, configured []string, listed []string) {
	t.Helper()
	r := newTestRegionResolver(t, fake)
	r.SingleAccount = singleAccount

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.ErrorIs(t, err, ErrNoUsableRegions)
	for _, region := range listed {
		assert.Contains(t, err.Error(), region)
	}
	assert.Empty(t, got.Included)
	assert.False(t, got.Unverified)
	assert.Equal(t, listed, fake.recorded(), "one lookup per listed region")
	_, ok := ristrettoCache.Get(allRegionCacheKey)
	assert.False(t, ok, "the all-region cache must not be seeded")

	again, againErr := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.ErrorIs(t, againErr, ErrNoUsableRegions)
	assert.Equal(t, err.Error(), againErr.Error())
	assert.Empty(t, again.Included)
	assert.Equal(t, listed, fake.recorded(), "the error outcome is memoised")
}

// requireUnverified resolves configured and checks that the list as typed is
// returned unverified, memoised and seeded as unverified.
func requireUnverified(t *testing.T, singleAccount bool, fake *fakeRegionLookup, configured []string, listed []string) {
	t.Helper()
	r := newTestRegionResolver(t, fake)
	r.SingleAccount = singleAccount

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, listed, got.Included)
	assert.True(t, got.Unverified)
	assert.Equal(t, listed, fake.recorded())
	assert.Equal(t, listed, cachedAllRegions(t))
	assert.True(t, allRegionCacheUnverified.Load(), "the cache is seeded as unverified")

	again, err := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, got, again)
	assert.Equal(t, listed, fake.recorded(), "the outcome is memoised")
}

func everyRegionEndpointNotFound() *fakeRegionLookup {
	return &fakeRegionLookup{errs: map[string]error{
		"xx-fake-1": endpointNotFoundError("xx-fake-1"),
		"xx-fake-2": endpointNotFoundError("xx-fake-2"),
	}}
}

func everyRegionNotEnabled() *fakeRegionLookup {
	return &fakeRegionLookup{errs: map[string]error{
		"af-south-1": apiError("AuthFailure"),
		"me-south-1": apiError("AuthFailure"),
	}}
}

func endpointNotFoundAndNotEnabled() *fakeRegionLookup {
	return &fakeRegionLookup{errs: map[string]error{
		"af-south-1": apiError("AuthFailure"),
		"xx-fake-1":  endpointNotFoundError("xx-fake-1"),
	}}
}

func TestRegionResolver_SingleAccount_EveryRegionEndpointNotFound(t *testing.T) {
	requireNoUsableRegions(t, true, everyRegionEndpointNotFound(), []string{"xx-fake-2", "xx-fake-1"}, []string{"xx-fake-1", "xx-fake-2"})
}

func TestRegionResolver_SingleAccount_EveryRegionNotEnabled(t *testing.T) {
	requireNoUsableRegions(t, true, everyRegionNotEnabled(), []string{"af-south-1", "me-south-1"}, []string{"af-south-1", "me-south-1"})
}

func TestRegionResolver_SingleAccount_EndpointNotFoundAndNotEnabled(t *testing.T) {
	requireNoUsableRegions(t, true, endpointNotFoundAndNotEnabled(), []string{"xx-fake-1", "af-south-1"}, []string{"af-south-1", "xx-fake-1"})
}

// An organization treats a region that is not enabled in the lookup account as
// unverified: opt-in regions are enabled per account, so other member accounts
// may have it.
func TestRegionResolver_Organization_EveryRegionEndpointNotFound(t *testing.T) {
	requireNoUsableRegions(t, false, everyRegionEndpointNotFound(), []string{"xx-fake-2", "xx-fake-1"}, []string{"xx-fake-1", "xx-fake-2"})
}

func TestRegionResolver_Organization_EveryRegionNotEnabledIsUnverified(t *testing.T) {
	requireUnverified(t, false, everyRegionNotEnabled(), []string{"af-south-1", "me-south-1"}, []string{"af-south-1", "me-south-1"})
}

func TestRegionResolver_Organization_EndpointNotFoundAndNotEnabledIsUnverified(t *testing.T) {
	requireUnverified(t, false, endpointNotFoundAndNotEnabled(), []string{"xx-fake-1", "af-south-1"}, []string{"af-south-1", "xx-fake-1"})
}

func TestRegionResolver_DeniedAndEndpointNotFoundIsUnverified(t *testing.T) {
	for _, singleAccount := range []bool{true, false} {
		fake := &fakeRegionLookup{errs: map[string]error{
			"eu-west-1": apiError("UnauthorizedOperation"),
			"xx-fake-1": endpointNotFoundError("xx-fake-1"),
		}}
		requireUnverified(t, singleAccount, fake, []string{"xx-fake-1", "eu-west-1"}, []string{"eu-west-1", "xx-fake-1"})
	}
}

func TestRegionResolver_EveryRegionDeniedIsUnverified(t *testing.T) {
	for _, singleAccount := range []bool{true, false} {
		fake := &fakeRegionLookup{errs: map[string]error{
			"eu-west-1": apiError("UnauthorizedOperation"),
			"us-east-1": apiError("UnauthorizedOperation"),
		}}
		requireUnverified(t, singleAccount, fake, []string{"us-east-1", "eu-west-1"}, []string{"eu-west-1", "us-east-1"})
	}
}

func TestRegionResolver_NotEnabledAndUnknownErrorIsUnverified(t *testing.T) {
	fake := &fakeRegionLookup{errs: map[string]error{
		"af-south-1": apiError("AuthFailure"),
		"eu-west-1":  describeRegionsError(errors.New("i/o timeout")),
	}}
	requireUnverified(t, true, fake, []string{"af-south-1", "eu-west-1"}, []string{"af-south-1", "eu-west-1"})
}

func TestClassifyRegionLookupError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want regionLookupFailure
	}{
		{name: "nil", err: nil, want: regionLookupOtherFailure},
		{name: "generic error", err: errors.New("boom"), want: regionLookupOtherFailure},
		{name: "context canceled", err: describeRegionsError(context.Canceled), want: regionLookupOtherFailure},
		{name: "throttling", err: apiError("RequestLimitExceeded"), want: regionLookupOtherFailure},
		{name: "server error", err: apiError("InternalError"), want: regionLookupOtherFailure},
		{name: "UnauthorizedOperation", err: apiError("UnauthorizedOperation"), want: regionLookupDenied},
		{name: "AccessDenied", err: apiError("AccessDenied"), want: regionLookupDenied},
		{name: "AccessDeniedException", err: apiError("AccessDeniedException"), want: regionLookupDenied},
		{name: "AuthFailure", err: apiError("AuthFailure"), want: regionNotEnabled},
		{name: "unwrapped AuthFailure", err: &smithy.GenericAPIError{Code: "AuthFailure"}, want: regionNotEnabled},
		{name: "endpoint not found", err: endpointNotFoundError("xx-fake-1"), want: regionEndpointNotFound},
		{name: "unwrapped DNS not found", err: &net.DNSError{Err: "no such host", Name: "ec2.xx-fake-1.amazonaws.com", IsNotFound: true}, want: regionEndpointNotFound},
		{
			name: "DNS failure other than not found",
			err:  describeRegionsError(&smithyhttp.RequestSendError{Err: &net.DNSError{Err: "server misbehaving", Name: "ec2.eu-west-1.amazonaws.com", IsTemporary: true}}),
			want: regionLookupOtherFailure,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, classifyRegionLookupError(tt.err))
		})
	}
}
