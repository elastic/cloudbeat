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
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/resources/fetching/cycle"
	"github.com/elastic/cloudbeat/internal/resources/fetching/manager"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

// blockingRegistry is a registry.Registry with fetchers that run until the context is done.
type blockingRegistry struct {
	keys    []string
	running *atomic.Int64
}

func (r *blockingRegistry) Keys() []string         { return r.keys }
func (r *blockingRegistry) ShouldRun(string) bool  { return true }
func (r *blockingRegistry) Update(context.Context) {}
func (r *blockingRegistry) Stop()                  {}
func (r *blockingRegistry) Run(ctx context.Context, _ string, _ cycle.Metadata) error {
	r.running.Add(1)
	defer r.running.Add(-1)
	<-ctx.Done()
	return ctx.Err()
}

// The limit of accounts fetched at the same time comes from the configuration for every benchmark, and it
// has an effect on a benchmark that has fetchers for each account.
func TestBuilder_ManagerFetchesTheAccountsOfTheConfigurationLimit(t *testing.T) {
	accountOf := func(key string) string {
		account, _, _ := strings.Cut(key, "-")
		return account
	}
	// 4 accounts with 2 fetchers each
	keys := []string{"111-a", "111-b", "222-a", "222-b", "333-a", "333-b", "444-a", "444-b"}

	tests := []struct {
		name         string
		opts         []Option
		limit        int
		wantFetchers int64
	}{
		{
			name:         "fetchers for each account: the limit of the configuration",
			opts:         []Option{WithAccountFetchers(accountOf)},
			limit:        2,
			wantFetchers: 2 * 2,
		},
		{
			name:         "fetchers for each account: the default limit when the configuration has no limit",
			opts:         []Option{WithAccountFetchers(accountOf)},
			limit:        0,
			wantFetchers: config.DefaultMaxConcurrentAccounts * 2,
		},
		{
			name:         "no fetchers for each account: all the fetchers start together",
			opts:         nil,
			limit:        2,
			wantFetchers: 8,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var running atomic.Int64
				reg := &blockingRegistry{keys: keys, running: &running}
				cfg := &config.Config{
					Period:      time.Hour,
					CloudConfig: config.CloudConfig{MaxConcurrentAccounts: tt.limit},
				}

				m, err := manager.NewManager(t.Context(), testhelper.NewLogger(t), cfg.Period, time.Hour, reg, statushandler.NOOP{}, New(tt.opts...).managerOpts(cfg)...)
				require.NoError(t, err)

				m.Run()
				synctest.Wait()
				assert.Equal(t, tt.wantFetchers, running.Load(), "fetchers running at the same time")

				m.Stop()
				synctest.Wait()
			})
		})
	}
}
