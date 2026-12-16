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
// configured regions can be scanned in the account: no configured name is a
// valid AWS region name, or the lookup of the account's enabled regions
// succeeded and none of the configured regions is among them, or the lookup
// was tried from every valid configured region and each attempt failed because
// that region is not usable: its endpoint does not exist, or it is not enabled
// for the account.
var ErrNoUsableRegions = errors.New("none of the configured aws regions is enabled for this account")

// ResolvedRegions is the outcome of checking the configured regions against
// the account's enabled regions.
type ResolvedRegions struct {
	// Included is the list of regions to scan. Nil means all regions.
	Included []string
	// Unverified is true when the enabled regions could not be looked up and
	// Included is the configured list as typed, without the invalid names.
	// That happens when a lookup was denied by policy, when the lookups failed
	// for another reason that does not show the regions are unusable
	// (timeouts, throttling, server errors), or when ctx ended.
	Unverified bool
}

// RegionResolver checks the configured regions against the enabled regions of
// one account once and remembers the outcome. It is safe for concurrent use.
// An organization uses one resolver per member account, because opt-in
// regions are enabled per account.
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

// Resolve returns the regions to scan in the account of cfg. Configured names
// that are not valid AWS region names are dropped with a warning and never
// used as the client region; when none is valid, an error wrapping
// ErrNoUsableRegions is returned without a lookup. The enabled regions are
// looked up with each valid configured region as the client region in turn
// until one lookup succeeds. The first call does the work; later calls return
// the first call's result and error without calling AWS.
//
// When every lookup fails:
//   - if ctx was cancelled or timed out, the configured regions are returned
//     as unverified and the call is not remembered, so the next call looks
//     them up again;
//   - else if any lookup was denied by policy (IAM or an SCP), the configured
//     regions are returned as unverified;
//   - else if every lookup failed because its region is not usable (the
//     endpoint does not exist, or the region is not enabled for the account),
//     an error wrapping ErrNoUsableRegions is returned;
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
	listed := NormalizeRegions(configured)
	if listed == nil {
		return ResolvedRegions{}, true, nil
	}

	valid, invalid := splitInvalidRegionNames(listed, log)
	if len(valid) == 0 {
		reasons := strings.Join(invalid, ", ")
		log.Errorf("None of the configured aws regions can be used: %s", reasons)
		return ResolvedRegions{}, true, fmt.Errorf("%w: configured %v (%s)", ErrNoUsableRegions, listed, reasons)
	}

	enabled, unusable, lookupErr := r.lookupEnabled(ctx, cfg, valid)
	if lookupErr != nil {
		// Every valid listed region was tried as the client region and none
		// can be used. Cloudbeat obtained its identity from AWS STS moments
		// earlier, which shows the credentials are valid and the network works
		// in general; it proves nothing about the ec2.<region> host names, and
		// in an organization the identity was checked with other credentials.
		// A DNS "not found" for a region's endpoint is taken as final on one
		// unretried answer.
		if ctx.Err() == nil && len(unusable) == len(valid) {
			reasons := strings.Join(append(invalid, unusable...), ", ")
			log.Errorf("None of the configured aws regions can be used: %s", reasons)
			return ResolvedRegions{}, true, fmt.Errorf("%w: configured %v (%s)", ErrNoUsableRegions, listed, reasons)
		}
		log.Errorf("Could not look up the enabled aws regions, using the configured regions as typed %v: %v", valid, lookupErr)
		if ctx.Err() != nil {
			// The lookups may have failed only because ctx ended: use the list
			// for this call and look the regions up again on the next one.
			log.Infof("Included aws regions (unverified, for this cycle): %v", valid)
			//nolint:nilerr // the lookup error is logged above; continue with the list as typed
			return ResolvedRegions{Included: valid, Unverified: true}, false, nil
		}
		log.Infof("Included aws regions (unverified): %v", valid)
		return ResolvedRegions{Included: valid, Unverified: true}, true, nil
	}

	included := IntersectRegions(valid, enabled)
	for _, region := range valid {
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

// maxListedAccountFailures is how many accounts NoUsableAccountsError names.
const maxListedAccountFailures = 3

// NoUsableAccountsError returns the error for an organization in which no
// account can scan any of the configured regions. failures has one
// "account <id>: <reason>" entry per account. The message names the
// configured regions, the first few failures and how many more accounts
// failed, so its length does not grow with the organization.
func NoUsableAccountsError(configured []string, failures []string) error {
	listed := failures
	more := ""
	if len(failures) > maxListedAccountFailures {
		listed = failures[:maxListedAccountFailures]
		more = fmt.Sprintf("; and %d more accounts", len(failures)-maxListedAccountFailures)
	}
	return fmt.Errorf("none of the configured aws regions %v can be used in any of the %d AWS accounts: %s%s",
		NormalizeRegions(configured), len(failures), strings.Join(listed, "; "), more)
}

// splitInvalidRegionNames returns the names of listed that have the shape of
// an AWS region name, and one "name: invalid name" entry for each other name,
// which it logs as a warning.
func splitInvalidRegionNames(listed []string, log *clog.Logger) (valid, invalid []string) {
	valid = make([]string, 0, len(listed))
	for _, region := range listed {
		if !IsValidRegionName(region) {
			log.Warnf("Configured aws region %q is not a valid AWS region name and will not be scanned", region)
			invalid = append(invalid, region+": invalid name")
			continue
		}
		valid = append(valid, region)
	}
	return valid, invalid
}

// lookupEnabled looks up the enabled regions with each listed region as the
// client region in turn until one lookup succeeds. When all fail, err is the
// last error and unusable has one "region: reason" entry per listed region
// whose lookup showed the region is not usable: its endpoint was not found,
// or it is not enabled for the account. A denied or other failure adds no
// entry.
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
		if failure == regionEndpointNotFound || failure == regionNotEnabled {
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
