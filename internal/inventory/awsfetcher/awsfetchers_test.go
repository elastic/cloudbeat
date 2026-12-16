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
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elastic/cloudbeat/internal/dataprovider/providers/cloud"
	"github.com/elastic/cloudbeat/internal/inventory"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib"
	"github.com/elastic/cloudbeat/internal/resources/utils/pointers"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

// TestNew_OnlyCallsConfiguredRegions builds the fetchers against a fake AWS that
// reports three enabled regions, runs every fetcher once and checks that the
// fetchers do not look the regions up again (they were resolved for the
// account) and send no request to a region outside the configured list.
func TestNew_OnlyCallsConfiguredRegions(t *testing.T) {
	requests := runAgainstFakeAWS(t, awslib.ResolvedRegions{Included: []string{"eu-west-1"}, Unverified: false})

	require.NotEmpty(t, requests, "the fetchers must send requests")
	for _, r := range requests {
		assert.NotEqual(t, "DescribeRegions", r.operation, "DescribeRegions sent from %s", r.region)
		assert.Equal(t, "eu-west-1", r.region, "%s request sent to a region outside the configured list", r.operation)
	}
}

// TestNew_UnverifiedRegionsAreNotLookedUp is the unverified twin of
// TestNew_OnlyCallsConfiguredRegions: the enabled regions could not be looked
// up, so the fetchers must not send DescribeRegions and must send requests to
// the listed regions only, even one the fake AWS does not report as enabled.
func TestNew_UnverifiedRegionsAreNotLookedUp(t *testing.T) {
	listed := []string{"eu-west-1", "me-south-1"}
	requests := runAgainstFakeAWS(t, awslib.ResolvedRegions{Included: listed, Unverified: true})

	require.NotEmpty(t, requests, "the fetchers must send requests")
	seen := map[string]bool{}
	for _, r := range requests {
		assert.NotEqual(t, "DescribeRegions", r.operation, "DescribeRegions sent from %s", r.region)
		assert.Contains(t, listed, r.region, "%s request sent to a region outside the configured list", r.operation)
		seen[r.region] = true
	}
	assert.True(t, seen["me-south-1"], "the listed region not reported as enabled is scanned")
}

// fakeRequest is one request the fetchers sent to the fake AWS.
type fakeRequest struct {
	region    string
	operation string
}

// runAgainstFakeAWS builds the fetchers for regions against a fake AWS, runs
// every fetcher once and returns the requests they sent. Each call uses its own
// credentials, so the process-global regions cache, which is kept per access
// key, holds nothing for it.
func runAgainstFakeAWS(t *testing.T, regions awslib.ResolvedRegions) []fakeRequest {
	t.Helper()
	var (
		mu       sync.Mutex
		requests []fakeRequest
	)
	accessKey := fmt.Sprintf("AKIATEST%d", time.Now().UnixNano())
	cfg := fakeAWSConfig("eu-west-1", accessKey, func(region, operation string) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, fakeRequest{region: region, operation: operation})
	})

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	fetchers := New(ctx, testhelper.NewLogger(t), &cloud.Identity{Account: "123", Partition: "aws"}, cfg, statushandler.NOOP{}, regions)
	require.NotEmpty(t, fetchers)
	runFetchersOnce(ctx, fetchers)

	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(requests)
}

func runFetchersOnce(ctx context.Context, fetchers []inventory.AssetFetcher) {
	ch := make(chan inventory.AssetEvent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range ch { // drain
		}
	}()
	for _, f := range fetchers {
		f.Fetch(ctx, ch)
	}
	close(ch)
	<-done
}

type fakeInputKey struct{}

// fakeAWSConfig returns an aws.Config in region whose requests never reach AWS.
// EC2 DescribeRegions answers three enabled regions; every other call fails.
// onRequest is called with the region and operation name of every request.
func fakeAWSConfig(region, accessKey string, onRequest func(region, operation string)) awssdk.Config {
	keepInput := middleware.InitializeMiddlewareFunc("fakeAWSInput",
		func(ctx context.Context, in middleware.InitializeInput, next middleware.InitializeHandler) (middleware.InitializeOutput, middleware.Metadata, error) {
			return next.HandleInitialize(middleware.WithStackValue(ctx, fakeInputKey{}, in.Parameters), in)
		})
	answer := middleware.FinalizeMiddlewareFunc("fakeAWSAnswer",
		func(ctx context.Context, _ middleware.FinalizeInput, _ middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
			onRequest(awsmiddleware.GetRegion(ctx), awsmiddleware.GetOperationName(ctx))
			if _, ok := middleware.GetStackValue(ctx, fakeInputKey{}).(*ec2.DescribeRegionsInput); ok {
				out := &ec2.DescribeRegionsOutput{}
				for _, r := range []string{"ap-south-1", "eu-west-1", "us-east-1"} {
					out.Regions = append(out.Regions, ec2types.Region{RegionName: pointers.Ref(r)})
				}
				return middleware.FinalizeOutput{Result: out}, middleware.Metadata{}, nil
			}
			return middleware.FinalizeOutput{}, middleware.Metadata{}, errors.New("no fake response")
		})

	return awssdk.Config{
		Region:      region,
		Credentials: awssdk.NewCredentialsCache(credentials.NewStaticCredentialsProvider(accessKey, "secret", "")),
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
