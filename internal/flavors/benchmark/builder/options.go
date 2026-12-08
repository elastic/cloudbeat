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

package builder

import (
	"time"

	"github.com/elastic/cloudbeat/internal/dataprovider"
	"github.com/elastic/cloudbeat/internal/resources/fetching/manager"
)

type Option func(b *Builder)

func WithManagerTimeout(timeout time.Duration) Option {
	return func(b *Builder) {
		b.managerTimeout = timeout
	}
}

// WithAccountFetchers tells the fetchers manager which account each fetcher belongs to, where accountOf returns
// the account of a fetcher from its key in the registry. A benchmark that makes fetchers for each account of an
// organization uses it, so that the manager fetches a limited number of accounts at the same time. The limit is
// the same for every benchmark and comes from the configuration, see Builder.buildBase.
func WithAccountFetchers(accountOf func(key string) string) Option {
	return func(b *Builder) {
		b.managerOptions = append(b.managerOptions, manager.WithGroups("account", accountOf))
	}
}

func WithIdProvider(idp dataprovider.IdProvider) Option {
	return func(b *Builder) {
		b.idp = idp
	}
}

func WithBenchmarkDataProvider(cdp dataprovider.CommonDataProvider) Option {
	return func(b *Builder) {
		b.bdp = cdp
	}
}
