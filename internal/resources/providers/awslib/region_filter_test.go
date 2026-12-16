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
	"testing"

	route53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/stretchr/testify/assert"
)

func TestNormalizeRegions(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{name: "trims, lowercases, dedupes and sorts", in: []string{" EU-West-1 ", "eu-west-1", "", "us-east-1"}, want: []string{"eu-west-1", "us-east-1"}},
		{name: "sorts", in: []string{"us-east-1", "ap-south-1"}, want: []string{"ap-south-1", "us-east-1"}},
		{name: "nil input", in: nil, want: nil},
		{name: "empty input", in: []string{}, want: nil},
		{name: "wildcard only", in: []string{"*"}, want: nil},
		{name: "wildcard among regions", in: []string{"eu-west-1", "*"}, want: nil},
		{name: "empty string only", in: []string{""}, want: nil},
		{name: "empty string among regions", in: []string{"", "eu-west-1"}, want: []string{"eu-west-1"}},
		{name: "double-quoted wildcard", in: []string{`"*"`}, want: nil},
		{name: "single-quoted wildcard", in: []string{"'*'"}, want: nil},
		{name: "double-quoted region", in: []string{`"eu-west-1"`, "us-east-1"}, want: []string{"eu-west-1", "us-east-1"}},
		{name: "quoted region with spaces and case", in: []string{`" EU-West-1 "`}, want: []string{"eu-west-1"}},
		{name: "quoted empty strings", in: []string{`""`, "''", "us-east-1"}, want: []string{"us-east-1"}},
		{name: "lone quote is kept", in: []string{`"eu-west-1`}, want: []string{`"eu-west-1`}},
		{name: "mismatched quotes are kept", in: []string{`'eu-west-1"`}, want: []string{`'eu-west-1"`}},
		{name: "only one layer of quotes is removed", in: []string{`""x""`}, want: []string{`"x"`}},
		{name: "deduped after unquoting", in: []string{`"eu-west-1"`, "eu-west-1"}, want: []string{"eu-west-1"}},
		{name: "one item with comma separated regions", in: []string{"eu-west-1, eu-central-1"}, want: []string{"eu-central-1", "eu-west-1"}},
		{name: "one item with comma separated regions without spaces", in: []string{"eu-west-1,eu-central-1,"}, want: []string{"eu-central-1", "eu-west-1"}},
		{name: "one item with whitespace separated regions", in: []string{"eu-west-1 eu-central-1\tus-east-1"}, want: []string{"eu-central-1", "eu-west-1", "us-east-1"}},
		{name: "quotes around the whole item", in: []string{`"eu-west-1, eu-central-1"`}, want: []string{"eu-central-1", "eu-west-1"}},
		{name: "single quotes around the whole item", in: []string{`'EU-West-1 , US-East-1'`}, want: []string{"eu-west-1", "us-east-1"}},
		{name: "quotes around each piece", in: []string{`"eu-west-1", "eu-central-1"`}, want: []string{"eu-central-1", "eu-west-1"}},
		{name: "split pieces are deduped with other items", in: []string{"eu-west-1, us-east-1", "us-east-1"}, want: []string{"eu-west-1", "us-east-1"}},
		{name: "wildcard as a piece", in: []string{"*, eu-west-1"}, want: nil},
		{name: "quoted wildcard as a piece", in: []string{`"*", eu-west-1`}, want: nil},
		{name: "only separators", in: []string{" , ,"}, want: nil},
		{name: "invalid names are kept", in: []string{"eu_west_1", "EU-WEST"}, want: []string{"eu-west", "eu_west_1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizeRegions(tt.in))
		})
	}
}

func TestNormalizeRegionsDoesNotMutateInput(t *testing.T) {
	in := []string{"US-East-1", "ap-south-1"}
	_ = NormalizeRegions(in)
	assert.Equal(t, []string{"US-East-1", "ap-south-1"}, in)
}

func TestIsValidRegionName(t *testing.T) {
	valid := []string{
		"us-east-1", "eu-central-2", "ap-southeast-4", "us-gov-west-1", "cn-north-1",
		"il-central-1", "mx-central-1", "eu-isoe-west-1", "us-iso-east-1", "ca-west-1",
		"eusc-de-east-1", "us-isob-east-1", "us-isof-south-1", "cn-northwest-1",
	}
	for _, name := range valid {
		assert.True(t, IsValidRegionName(name), "%q is valid", name)
	}
	invalid := []string{
		"eu_west_1", "eu-west", "euwest1", "eu-west-1a", "-eu-west-1", "eu--west-1", "",
		"eu-west-1, eu-central-1", "eu-west-1 ", " eu-west-1", `"eu-west-1"`, "'eu-west-1'",
		"EU-WEST-1", "eu-west-1-", "e-west-1", "*",
	}
	for _, name := range invalid {
		assert.False(t, IsValidRegionName(name), "%q is invalid", name)
	}
}

// TestIsValidRegionNameAcceptsTheSDKRegions guards against a new partition
// whose region names have another shape. The SDK's partition data
// (partitions.json) is in an internal package that cannot be imported; the
// Route 53 enums are the exported region lists of the pinned SDK that span
// every partition (commercial, China, GovCloud, ISO and the European
// Sovereign Cloud).
func TestIsValidRegionNameAcceptsTheSDKRegions(t *testing.T) {
	var names []string
	for _, r := range route53types.CloudWatchRegion("").Values() {
		names = append(names, string(r))
	}
	for _, r := range route53types.VPCRegion("").Values() {
		names = append(names, string(r))
	}
	for _, r := range route53types.ResourceRecordSetRegion("").Values() {
		names = append(names, string(r))
	}
	assert.Contains(t, names, "eusc-de-east-1", "the lists span the newest partition")
	for _, name := range names {
		assert.True(t, IsValidRegionName(name), "%q is an AWS region", name)
	}
}

func TestBaseRegion(t *testing.T) {
	tests := []struct {
		name     string
		current  string
		included []string
		want     string
	}{
		{name: "no included regions", current: "us-east-1", included: nil, want: "us-east-1"},
		{name: "current not included", current: "us-east-1", included: []string{"eu-west-1", "ap-south-1"}, want: "ap-south-1"},
		{name: "current included", current: "eu-west-1", included: []string{"eu-west-1", "ap-south-1"}, want: "eu-west-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, BaseRegion(tt.current, tt.included))
		})
	}
}

func TestBaseRegionDoesNotMutateInput(t *testing.T) {
	included := []string{"eu-west-1", "ap-south-1"}
	_ = BaseRegion("us-east-1", included)
	assert.Equal(t, []string{"eu-west-1", "ap-south-1"}, included)
}

func TestIntersectRegions(t *testing.T) {
	tests := []struct {
		name      string
		available []string
		included  []string
		want      []string
	}{
		{name: "no included regions", available: []string{"a", "b", "c"}, included: nil, want: []string{"a", "b", "c"}},
		{name: "partial overlap keeps available order", available: []string{"a", "b", "c"}, included: []string{"c", "a", "zz"}, want: []string{"a", "c"}},
		{name: "no overlap", available: []string{"a", "b", "c"}, included: []string{"zz"}, want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IntersectRegions(tt.available, tt.included))
		})
	}
}

func TestIntersectRegionsDoesNotMutateInput(t *testing.T) {
	available := []string{"a", "b", "c"}
	included := []string{"c", "a"}
	_ = IntersectRegions(available, included)
	assert.Equal(t, []string{"a", "b", "c"}, available)
	assert.Equal(t, []string{"c", "a"}, included)
}
