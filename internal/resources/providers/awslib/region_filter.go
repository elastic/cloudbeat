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
	"slices"
	"strings"
)

// NormalizeRegions trims, unquotes, lowercases, deduplicates and sorts a list
// of region names. It returns nil when the list is empty or contains the "*"
// wildcard, meaning no filtering. Items wrapped in one pair of single or double
// quotes are accepted because Kibana asks users to quote a leading "*" in the
// form and the integration passes the quotes through. The input is not
// modified.
func NormalizeRegions(in []string) []string {
	out := make([]string, 0, len(in))
	for _, r := range in {
		r = strings.ToLower(unquote(strings.TrimSpace(r)))
		if r == "*" {
			return nil
		}
		if r == "" {
			continue
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// unquote removes one pair of matching surrounding quotes (" or ') from s and
// trims the whitespace left inside them. Anything else is returned unchanged.
func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// BaseRegion returns current when included is empty or contains it, otherwise
// the first included region in sorted order. included must be the output of
// NormalizeRegions (lowercase, without blanks or "*"). The input is not
// modified.
func BaseRegion(current string, included []string) string {
	if len(included) == 0 || slices.Contains(included, current) {
		return current
	}
	return slices.Min(included)
}

// IntersectRegions returns the elements of available that are in included, in
// available order. When included is empty it returns available itself, not a
// copy. included must be the output of NormalizeRegions (lowercase, without
// blanks or "*"). The inputs are not modified.
func IntersectRegions(available []string, included []string) []string {
	if len(included) == 0 {
		return available
	}
	out := make([]string, 0, len(available))
	for _, r := range available {
		if slices.Contains(included, r) {
			out = append(out, r)
		}
	}
	return out
}
