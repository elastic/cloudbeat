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
	"slices"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/elastic/cloudbeat/internal/infra/clog"
)

var ErrNoUsableRegions = errors.New("none of the configured aws regions is enabled for this account")

// ResolvedRegions is the outcome of checking the configured regions against
// the account's enabled regions.
type ResolvedRegions struct {
	// Included is the list of regions to scan. Nil means all regions.
	Included []string
	// Unverified is true when the enabled regions could not be looked up and
	// Included is the configured list as typed.
	Unverified bool
}

// RegionResolver checks the configured regions against the account's enabled
// regions once and remembers the outcome. It is safe for concurrent use.
type RegionResolver struct {
	lookup func(ctx context.Context, cfg aws.Config) ([]string, error)

	mu       sync.Mutex
	resolved bool
	result   ResolvedRegions
	err      error
}

func NewRegionResolver() *RegionResolver {
	return NewRegionResolverWithLookup(func(ctx context.Context, cfg aws.Config) ([]string, error) {
		return (&allRegionSelector{}).Regions(ctx, cfg)
	})
}

// NewRegionResolverWithLookup returns a resolver that asks lookup for the
// account's enabled regions instead of calling AWS EC2 DescribeRegions.
func NewRegionResolverWithLookup(lookup func(ctx context.Context, cfg aws.Config) ([]string, error)) *RegionResolver {
	return &RegionResolver{lookup: lookup}
}

// Resolve returns the regions to scan. The first call does the work; later
// calls return the first call's result and error without calling AWS. A call
// whose lookups failed because ctx was cancelled or timed out returns the
// configured regions as unverified and is not remembered, so the next call
// looks them up again.
func (r *RegionResolver) Resolve(ctx context.Context, cfg aws.Config, configured []string, log *clog.Logger) (ResolvedRegions, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.resolved {
		result, final, err := r.resolve(ctx, cfg, configured, log)
		if !final {
			return result, err
		}
		r.result, r.err = result, err
		r.resolved = true
	}
	result := r.result
	result.Included = slices.Clone(result.Included)
	return result, r.err
}

// resolve does the work of Resolve. final is false when the outcome must not
// be remembered.
func (r *RegionResolver) resolve(ctx context.Context, cfg aws.Config, configured []string, log *clog.Logger) (_ ResolvedRegions, final bool, _ error) {
	// An unverified list seeded by an earlier resolver, for an earlier
	// configuration, must not keep answering AllRegionSelector.
	if allRegionCacheUnverified.Load() {
		ClearAllRegionCache()
	}

	listed := NormalizeRegions(configured)
	if listed == nil {
		return ResolvedRegions{}, true, nil
	}

	var enabled []string
	var lookupErr error
	for _, region := range listed {
		regionCfg := cfg.Copy()
		regionCfg.Region = region
		enabled, lookupErr = r.lookup(ctx, regionCfg)
		if lookupErr == nil {
			break
		}
	}

	if lookupErr != nil {
		log.Errorf("Could not look up the enabled aws regions, using the configured regions as typed %v: %v", listed, lookupErr)
		if ctx.Err() != nil {
			// The lookups may have failed only because ctx ended: use the list
			// for this call and look the regions up again on the next one.
			log.Infof("Included aws regions (unverified, for this cycle): %v", listed)
			//nolint:nilerr // the lookup error is logged above; continue with the list as typed
			return ResolvedRegions{Included: listed, Unverified: true}, false, nil
		}
		if !seedUnverifiedAllRegionCache(listed) {
			log.Errorf("Failed setting regions cache")
		}
		log.Infof("Included aws regions (unverified): %v", listed)
		return ResolvedRegions{Included: listed, Unverified: true}, true, nil
	}

	if !seedVerifiedAllRegionCache(enabled) {
		log.Errorf("Failed setting regions cache")
	}

	included := IntersectRegions(listed, enabled)
	for _, region := range listed {
		if !slices.Contains(enabled, region) {
			log.Warnf("Configured aws region %q is not enabled for this account and will not be scanned", region)
		}
	}
	if len(included) == 0 {
		return ResolvedRegions{}, true, fmt.Errorf("%w: configured %v, enabled %v", ErrNoUsableRegions, listed, enabled)
	}

	excluded := make([]string, 0, len(enabled))
	for _, region := range enabled {
		if !slices.Contains(listed, region) {
			excluded = append(excluded, region)
		}
	}
	log.Infof("Included aws regions: %v; enabled aws regions excluded: %v", included, excluded)
	return ResolvedRegions{Included: included}, true, nil
}
