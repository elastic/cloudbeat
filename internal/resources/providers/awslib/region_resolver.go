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
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/elastic/cloudbeat/internal/infra/clog"
)

// ErrNoUsableRegions is returned by RegionResolver.Resolve when none of the
// configured regions can be scanned: either the lookup of the account's
// enabled regions succeeded and none of the configured regions is among them,
// or the lookup was tried from every configured region and each attempt failed
// because that region is not usable: its endpoint does not exist, or, for a
// single account (RegionResolver.SingleAccount), it is not enabled for the
// account.
var ErrNoUsableRegions = errors.New("none of the configured aws regions is enabled for this account")

// ResolvedRegions is the outcome of checking the configured regions against
// the account's enabled regions.
type ResolvedRegions struct {
	// Included is the list of regions to scan. Nil means all regions.
	Included []string
	// Unverified is true when the enabled regions could not be looked up and
	// Included is the configured list as typed. That happens when a lookup was
	// denied by policy, when the lookups failed for another reason that does
	// not show the regions are unusable (timeouts, throttling, server errors,
	// or, for an organization, a region not enabled in the lookup account),
	// or when ctx ended.
	Unverified bool
}

// RegionResolver checks the configured regions against the account's enabled
// regions once and remembers the outcome. It is safe for concurrent use.
type RegionResolver struct {
	// SingleAccount is true when the regions are resolved for one account
	// only. Then a region that is not enabled for the account (EC2 answers
	// AuthFailure) is unusable. When false, the default, the resolver serves
	// an organization: regions are looked up with one member account, and
	// opt-in regions are enabled per account, so a region not enabled in that
	// account may be enabled in others and is not taken as unusable. Set it
	// before the first Resolve.
	SingleAccount bool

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

// Resolve returns the regions to scan. The enabled regions are looked up with
// each configured region as the client region in turn until one lookup
// succeeds. The first call does the work; later calls return the first call's
// result and error without calling AWS.
//
// When every lookup fails:
//   - if ctx was cancelled or timed out, the configured regions are returned
//     as unverified and the call is not remembered, so the next call looks
//     them up again;
//   - else if any lookup was denied by policy (IAM or an SCP), the configured
//     regions are returned as unverified;
//   - else if every lookup failed because its region is not usable (the
//     endpoint does not exist, or, when SingleAccount is set, the region is
//     not enabled for the account), an error wrapping ErrNoUsableRegions is
//     returned;
//   - otherwise the configured regions are returned as unverified.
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

	enabled, unusable, lookupErr := r.lookupEnabled(ctx, cfg, listed)
	if lookupErr != nil {
		// Every listed region was tried as the client region and none can be
		// used. Cloudbeat obtained its identity from AWS STS moments earlier,
		// which shows the credentials are valid and the network works in
		// general; it proves nothing about the ec2.<region> host names, and in
		// an organization the identity was checked with other credentials. A
		// DNS "not found" for a region's endpoint is taken as final on one
		// unretried answer. An organization does not take AuthFailure as
		// unusable, because region enablement is per account.
		if ctx.Err() == nil && len(unusable) == len(listed) {
			reasons := strings.Join(unusable, ", ")
			log.Errorf("None of the configured aws regions can be used: %s", reasons)
			return ResolvedRegions{}, true, fmt.Errorf("%w: configured %v (%s)", ErrNoUsableRegions, listed, reasons)
		}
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

// lookupEnabled looks up the enabled regions with each listed region as the
// client region in turn until one lookup succeeds. When all fail, err is the
// last error and unusable has one "region: reason" entry per listed region
// whose lookup showed the region is not usable: its endpoint was not found,
// or, when SingleAccount is set, it is not enabled. A denied or other failure
// adds no entry.
func (r *RegionResolver) lookupEnabled(ctx context.Context, cfg aws.Config, listed []string) (enabled, unusable []string, err error) {
	unusable = make([]string, 0, len(listed))
	for _, region := range listed {
		regionCfg := cfg.Copy()
		regionCfg.Region = region
		enabled, err = r.lookup(ctx, regionCfg)
		if err == nil {
			return enabled, nil, nil
		}
		failure := classifyRegionLookupError(err)
		if failure == regionEndpointNotFound || (failure == regionNotEnabled && r.SingleAccount) {
			unusable = append(unusable, fmt.Sprintf("%s: %s", region, failure))
		}
	}
	return nil, unusable, err
}

// regionLookupFailure is why a lookup of the enabled regions failed.
type regionLookupFailure int

const (
	// regionLookupOtherFailure is a failure that says nothing about the
	// region: a timeout, throttling, a server error or an unknown error.
	regionLookupOtherFailure regionLookupFailure = iota
	// regionLookupDenied is a lookup denied by policy (IAM or an SCP).
	regionLookupDenied
	// regionEndpointNotFound is a region whose endpoint host name does not
	// exist, so the request could not be sent: the region does not exist.
	regionEndpointNotFound
	// regionNotEnabled is a region that exists but is not enabled for the
	// account (an opt-in region): EC2 answers AuthFailure.
	regionNotEnabled
)

func (f regionLookupFailure) String() string {
	switch f {
	case regionLookupDenied:
		return "access denied"
	case regionEndpointNotFound:
		return "endpoint not found"
	case regionNotEnabled:
		return "region not enabled"
	default:
		return "lookup failed"
	}
}

var regionNotEnabledErrorCodes = map[string]struct{}{
	"AuthFailure": {},
}

// classifyRegionLookupError tells why a DescribeRegions call failed.
func classifyRegionLookupError(err error) regionLookupFailure {
	if isPermissionError(err) {
		return regionLookupDenied
	}
	if hasAWSErrorCode(err, regionNotEnabledErrorCodes) {
		return regionNotEnabled
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return regionEndpointNotFound
	}
	return regionLookupOtherFailure
}
