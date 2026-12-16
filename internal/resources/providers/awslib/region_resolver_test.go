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
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"testing"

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
	r := NewRegionResolver()
	r.lookup = fake.lookup
	return r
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

func TestNewRegionResolverWithLookup(t *testing.T) {
	fake := &fakeRegionLookup{enabled: []string{"eu-west-1", "us-east-1"}}
	r := NewRegionResolverWithLookup(fake.lookup)

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"us-east-1", "xx-fake-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"us-east-1"}, got.Included)
	assert.False(t, got.Unverified)
	assert.Equal(t, []string{"us-east-1"}, fake.recorded())
}

func TestRegionResolver_IncludedDoesNotShareTheMemoisedSlice(t *testing.T) {
	fake := &fakeRegionLookup{fail: map[string]bool{"eu-west-1": true, "us-east-1": true}}
	r := newTestRegionResolver(t, fake)

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu-west-1", "us-east-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	require.True(t, got.Unverified)

	got.Included[0] = "xx-changed-1"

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
	r := NewRegionResolverWithLookup(lookup)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := r.Resolve(cancelled, *awssdk.NewConfig(), []string{"eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.True(t, got.Unverified)
	assert.Equal(t, []string{"eu-west-1"}, got.Included)

	got, err = r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu-west-1"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.False(t, got.Unverified)
	assert.Equal(t, []string{"eu-west-1"}, got.Included)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"eu-west-1", "eu-west-1"}, rounds, "the second call looks the regions up again")
}

// requireNoUsableRegions resolves configured twice and checks that both calls
// return the memoised ErrNoUsableRegions after one lookup per listed region.
func requireNoUsableRegions(t *testing.T, fake *fakeRegionLookup, configured []string, listed []string) {
	t.Helper()
	r := newTestRegionResolver(t, fake)

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.ErrorIs(t, err, ErrNoUsableRegions)
	for _, region := range listed {
		assert.Contains(t, err.Error(), region)
	}
	assert.Empty(t, got.Included)
	assert.False(t, got.Unverified)
	assert.Equal(t, listed, fake.recorded(), "one lookup per listed region")

	again, againErr := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.ErrorIs(t, againErr, ErrNoUsableRegions)
	assert.Equal(t, err.Error(), againErr.Error())
	assert.Empty(t, again.Included)
	assert.Equal(t, listed, fake.recorded(), "the error outcome is memoised")
}

// requireUnverified resolves configured and checks that the list as typed is
// returned unverified and memoised.
func requireUnverified(t *testing.T, fake *fakeRegionLookup, configured []string, listed []string) {
	t.Helper()
	r := newTestRegionResolver(t, fake)

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, listed, got.Included)
	assert.True(t, got.Unverified)
	assert.Equal(t, listed, fake.recorded())

	again, err := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, got, again)
	assert.Equal(t, listed, fake.recorded(), "the outcome is memoised")
}

func TestRegionResolver_EveryRegionEndpointNotFound(t *testing.T) {
	fake := &fakeRegionLookup{errs: map[string]error{
		"xx-fake-1": endpointNotFoundError("xx-fake-1"),
		"xx-fake-2": endpointNotFoundError("xx-fake-2"),
	}}
	requireNoUsableRegions(t, fake, []string{"xx-fake-2", "xx-fake-1"}, []string{"xx-fake-1", "xx-fake-2"})
}

// The regions are resolved for one account, so a region that is not enabled
// for it (an opt-in region) is unusable.
func TestRegionResolver_EveryRegionNotEnabled(t *testing.T) {
	fake := &fakeRegionLookup{errs: map[string]error{
		"af-south-1": apiError("AuthFailure"),
		"me-south-1": apiError("AuthFailure"),
	}}
	requireNoUsableRegions(t, fake, []string{"af-south-1", "me-south-1"}, []string{"af-south-1", "me-south-1"})
}

func TestRegionResolver_EndpointNotFoundAndNotEnabled(t *testing.T) {
	fake := &fakeRegionLookup{errs: map[string]error{
		"af-south-1": apiError("AuthFailure"),
		"xx-fake-1":  endpointNotFoundError("xx-fake-1"),
	}}
	requireNoUsableRegions(t, fake, []string{"xx-fake-1", "af-south-1"}, []string{"af-south-1", "xx-fake-1"})
}

func TestRegionResolver_DeniedAndEndpointNotFoundIsUnverified(t *testing.T) {
	fake := &fakeRegionLookup{errs: map[string]error{
		"eu-west-1": apiError("UnauthorizedOperation"),
		"xx-fake-1": endpointNotFoundError("xx-fake-1"),
	}}
	requireUnverified(t, fake, []string{"xx-fake-1", "eu-west-1"}, []string{"eu-west-1", "xx-fake-1"})
}

func TestRegionResolver_EveryRegionDeniedIsUnverified(t *testing.T) {
	fake := &fakeRegionLookup{errs: map[string]error{
		"eu-west-1": apiError("UnauthorizedOperation"),
		"us-east-1": apiError("UnauthorizedOperation"),
	}}
	requireUnverified(t, fake, []string{"us-east-1", "eu-west-1"}, []string{"eu-west-1", "us-east-1"})
}

func TestRegionResolver_NotEnabledAndUnknownErrorIsUnverified(t *testing.T) {
	fake := &fakeRegionLookup{errs: map[string]error{
		"af-south-1": apiError("AuthFailure"),
		"eu-west-1":  describeRegionsError(errors.New("i/o timeout")),
	}}
	requireUnverified(t, fake, []string{"af-south-1", "eu-west-1"}, []string{"af-south-1", "eu-west-1"})
}

func TestRegionResolver_EveryNameInvalid(t *testing.T) {
	fake := &fakeRegionLookup{enabled: []string{"eu-west-1"}}
	r := newTestRegionResolver(t, fake)
	configured := []string{"eu_west_1", "EU-WEST", "eu-west-1a"}

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.ErrorIs(t, err, ErrNoUsableRegions)
	for _, name := range []string{"eu_west_1", "eu-west", "eu-west-1a"} {
		assert.Contains(t, err.Error(), name)
	}
	assert.Contains(t, err.Error(), "invalid name")
	assert.Empty(t, got.Included)
	assert.False(t, got.Unverified)
	assert.Empty(t, fake.recorded(), "no lookup for invalid names")

	again, againErr := r.Resolve(t.Context(), *awssdk.NewConfig(), configured, testhelper.NewLogger(t))
	require.ErrorIs(t, againErr, ErrNoUsableRegions)
	assert.Equal(t, err.Error(), againErr.Error())
	assert.Empty(t, again.Included)
	assert.Empty(t, fake.recorded(), "the error outcome is memoised")
}

func TestRegionResolver_InvalidNamesAreDropped(t *testing.T) {
	fake := &fakeRegionLookup{enabled: []string{"eu-west-1", "us-east-1"}}
	r := newTestRegionResolver(t, fake)

	got, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu_west_1", "us-east-1", "eu-west"}, testhelper.NewLogger(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"us-east-1"}, got.Included)
	assert.False(t, got.Unverified)
	assert.Equal(t, []string{"us-east-1"}, fake.recorded(), "only valid names are used as the client region")
}

func TestRegionResolver_InvalidNamesAreDroppedFromAnUnverifiedList(t *testing.T) {
	fake := &fakeRegionLookup{errs: map[string]error{"eu-west-1": apiError("UnauthorizedOperation")}}
	requireUnverified(t, fake, []string{"eu-west-1", "eu_west_1"}, []string{"eu-west-1"})
}

func TestRegionResolver_InvalidNameAndEndpointNotFound(t *testing.T) {
	fake := &fakeRegionLookup{errs: map[string]error{"xx-fake-1": endpointNotFoundError("xx-fake-1")}}
	r := newTestRegionResolver(t, fake)

	_, err := r.Resolve(t.Context(), *awssdk.NewConfig(), []string{"eu_west_1", "xx-fake-1"}, testhelper.NewLogger(t))
	require.ErrorIs(t, err, ErrNoUsableRegions)
	assert.Contains(t, err.Error(), "eu_west_1: invalid name")
	assert.Contains(t, err.Error(), "xx-fake-1: endpoint not found")
	assert.Equal(t, []string{"xx-fake-1"}, fake.recorded())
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

func TestNoUsableAccountsError(t *testing.T) {
	failures := make([]string, 0, 50)
	for i := range 50 {
		failures = append(failures, fmt.Sprintf("account %03d: %v: configured [ap-east-1 me-south-1] (ap-east-1: region not enabled, me-south-1: region not enabled)", i, ErrNoUsableRegions))
	}

	err := NoUsableAccountsError([]string{"me-south-1", " AP-EAST-1"}, failures)
	require.Error(t, err)
	msg := err.Error()
	assert.Contains(t, msg, "[ap-east-1 me-south-1]")
	assert.Contains(t, msg, "account 000")
	assert.Contains(t, msg, "account 002")
	assert.NotContains(t, msg, "account 003")
	assert.Contains(t, msg, "and 47 more accounts")
	assert.Less(t, len(msg), 1024)
}

func TestNoUsableAccountsError_FewAccounts(t *testing.T) {
	err := NoUsableAccountsError([]string{"xx-fake-1"}, []string{"account 1: reason one", "account 2: reason two"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "[xx-fake-1]")
	assert.Contains(t, err.Error(), "account 1: reason one; account 2: reason two")
	assert.NotContains(t, err.Error(), "more accounts")
}
