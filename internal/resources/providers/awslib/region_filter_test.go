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
