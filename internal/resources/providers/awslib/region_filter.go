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
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// NormalizeRegions splits, trims, unquotes, lowercases, deduplicates and sorts
// a list of region names. It returns nil when the list is empty or contains the
// "*" wildcard, meaning no filtering. Each item may hold several names
// separated by commas or whitespace, as in "eu-west-1, eu-central-1". An item,
// or each name in it, wrapped in one pair of single or double quotes is accepted
// because Kibana asks users to quote a leading "*" in the form and the
// integration passes the quotes through. Names are not validated (see
// IsValidRegionName). The input is not modified.
func NormalizeRegions(in []string) []string {
	out := make([]string, 0, len(in))
	for _, item := range in {
		for _, r := range strings.FieldsFunc(unquoteItem(strings.TrimSpace(item)), isRegionSeparator) {
			r = strings.ToLower(unquote(r))
			if r == "*" {
				return nil
			}
			if r == "" {
				continue
			}
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// unquoteItem removes one pair of matching surrounding quotes from an item
// whose content has no other quote, as in "eu-west-1, eu-central-1". An item
// such as "eu-west-1", "eu-central-1" is returned unchanged, so that each name
// is unquoted after the split.
func unquoteItem(item string) string {
	unquoted := unquote(item)
	if unquoted != item && strings.ContainsAny(unquoted, `"'`) {
		return item
	}
	return unquoted
}

func isRegionSeparator(r rune) bool {
	return r == ',' || unicode.IsSpace(r)
}

// regionNamePattern is the shape of an AWS region name: a prefix of two or
// more letters, one or more lowercase words and a number, joined by single
// hyphens, as in us-east-1, us-gov-west-1, eu-isoe-west-1 or eusc-de-east-1.
var regionNamePattern = regexp.MustCompile(`^[a-z]{2,}(-[a-z]+)+-[0-9]+$`)

// IsValidRegionName reports whether name has the shape of an AWS region name.
// It does not tell whether the region exists. The AWS SDK rejects a client
// region that is not a valid host name label before sending a request.
func IsValidRegionName(name string) bool {
	return regionNamePattern.MatchString(name)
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
