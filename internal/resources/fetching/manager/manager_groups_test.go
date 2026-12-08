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

package manager

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"

	"github.com/elastic/cloudbeat/internal/resources/fetching/cycle"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

// fakeRegistry is a registry.Registry that runs every key with the run function.
type fakeRegistry struct {
	keys    []string
	run     func(ctx context.Context, key string) error
	updates atomic.Int64
}

func (r *fakeRegistry) Keys() []string        { return r.keys }
func (r *fakeRegistry) ShouldRun(string) bool { return true }
func (r *fakeRegistry) Update(context.Context) {
	r.updates.Add(1)
}
func (r *fakeRegistry) Stop() {}
func (r *fakeRegistry) Run(ctx context.Context, key string, _ cycle.Metadata) error {
	return r.run(ctx, key)
}

// running records the keys of the fetchers that are running.
type running struct {
	mu   sync.Mutex
	keys []string
}

func (r *running) add(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, key)
}

func (r *running) remove(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = slices.DeleteFunc(r.keys, func(k string) bool { return k == key })
}

func (r *running) sorted() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(slices.Values(r.keys))
}

// accountOf returns the group of keys such as "account-fetcher".
func accountOf(key string) string {
	account, _, _ := strings.Cut(key, "-")
	return account
}

func newTestManager(t *testing.T, interval time.Duration, timeout time.Duration, reg *fakeRegistry, options ...Option) *Manager {
	t.Helper()
	m, err := NewManager(t.Context(), testhelper.NewLogger(t), interval, timeout, reg, statushandler.NOOP{}, options...)
	require.NoError(t, err)
	return m
}

func TestManager_RunsAtMostTheLimitOfGroupsAtTheSameTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		accounts := []string{"111", "222", "333", "444", "555"}
		finish := make(map[string]chan struct{})
		var keys []string
		for _, account := range accounts {
			finish[account] = make(chan struct{})
			keys = append(keys, account+"-iam", account+"-s3", account+"-rds")
		}
		// The order of the keys in the registry is not the order of the groups.
		slices.Reverse(keys)

		var active running
		reg := &fakeRegistry{keys: keys, run: func(_ context.Context, key string) error {
			active.add(key)
			<-finish[accountOf(key)]
			active.remove(key)
			return nil
		}}
		m := newTestManager(t, time.Hour, time.Hour, reg, WithGroups("account", accountOf), WithMaxConcurrentGroups(2))

		done := make(chan struct{})
		go func() {
			defer close(done)
			m.fetchIteration(t.Context())
		}()

		// Two accounts run at a time, in the order of the accounts. All the fetchers of an account run together.
		rounds := [][]string{
			{"111-iam", "111-rds", "111-s3", "222-iam", "222-rds", "222-s3"},
			{"222-iam", "222-rds", "222-s3", "333-iam", "333-rds", "333-s3"},
			{"333-iam", "333-rds", "333-s3", "444-iam", "444-rds", "444-s3"},
			{"444-iam", "444-rds", "444-s3", "555-iam", "555-rds", "555-s3"},
			{"555-iam", "555-rds", "555-s3"},
		}
		for i, want := range rounds {
			synctest.Wait()
			assert.Equal(t, want, active.sorted(), "fetchers running in round %d", i)
			close(finish[accounts[i]])
		}

		<-done
		assert.Empty(t, active.sorted())
	})
}

func TestManager_RunsAllTheFetchersTogetherWithoutGroups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keys := []string{"111-iam", "111-s3", "222-iam", "222-s3", "333-iam", "333-s3"}
		finish := make(chan struct{})

		var active running
		reg := &fakeRegistry{keys: keys, run: func(_ context.Context, key string) error {
			active.add(key)
			<-finish
			active.remove(key)
			return nil
		}}
		// The limit has no effect when the fetchers are not in groups.
		m := newTestManager(t, time.Hour, time.Hour, reg, WithMaxConcurrentGroups(1))

		done := make(chan struct{})
		go func() {
			defer close(done)
			m.fetchIteration(t.Context())
		}()

		synctest.Wait()
		assert.Equal(t, keys, active.sorted())

		close(finish)
		<-done
	})
}

func TestManager_FetcherTimeoutStartsWhenItsGroupStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			fetchDuration = 50 * time.Second
			timeout       = time.Minute
		)

		var timedOut atomic.Int64
		reg := &fakeRegistry{
			keys: []string{"111-iam", "222-iam", "333-iam"},
			run: func(ctx context.Context, _ string) error {
				select {
				case <-time.After(fetchDuration):
					return nil
				case <-ctx.Done():
					timedOut.Add(1)
					return ctx.Err()
				}
			},
		}
		m := newTestManager(t, time.Hour, timeout, reg, WithGroups("account", accountOf), WithMaxConcurrentGroups(1))

		start := time.Now()
		m.fetchIteration(t.Context())

		// The groups run one after the other. The last group starts after the timeout of a fetcher,
		// and it still has the full timeout.
		assert.Equal(t, 3*fetchDuration, time.Since(start))
		assert.Zero(t, timedOut.Load(), "fetchers that reached the timeout")
	})
}

func TestManager_DoesNotStartGroupsWhenContextIsDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var started running
		reg := &fakeRegistry{
			keys: []string{"111-iam", "222-iam", "333-iam"},
			run: func(ctx context.Context, key string) error {
				started.add(key)
				<-ctx.Done()
				return ctx.Err()
			},
		}
		m := newTestManager(t, time.Hour, time.Hour, reg, WithGroups("account", accountOf), WithMaxConcurrentGroups(1))

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			m.fetchIteration(ctx)
		}()

		synctest.Wait()
		cancel()
		<-done

		assert.Equal(t, []string{"111-iam"}, started.sorted(), "only the first group started")
	})
}

func TestManager_DoesNotStartACycleWhileOneIsRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		finishCycle := make(chan struct{})
		reg := &fakeRegistry{
			keys: []string{"fetcher"},
			run: func(ctx context.Context, _ string) error {
				select {
				case <-finishCycle:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
		}
		m := newTestManager(t, time.Minute, time.Hour, reg)

		m.Run()

		// The interval ends 3 times while the first cycle is running.
		time.Sleep(3*time.Minute + 30*time.Second)
		synctest.Wait()
		assert.EqualValues(t, 1, reg.updates.Load(), "a cycle must not start while the first cycle is running")

		// The first cycle finishes, so the next interval starts a cycle.
		finishCycle <- struct{}{}
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.EqualValues(t, 2, reg.updates.Load(), "a cycle must start in the interval after the first cycle finished")

		m.Stop()
		synctest.Wait()
	})
}

// groupLogs returns the messages that the manager logs for the start and the finish of each group,
// without the duration.
func groupLogs(logs *observer.ObservedLogs) []string {
	var messages []string
	for _, entry := range logs.All() {
		if !strings.HasPrefix(entry.Message, "Fetching ") {
			continue
		}
		message, _, _ := strings.Cut(entry.Message, " after ")
		messages = append(messages, message)
	}
	return messages
}

func TestManager_LogsTheStartAndTheFinishOfEachGroup(t *testing.T) {
	reg := &fakeRegistry{
		keys: []string{"222-iam", "111-s3", "111-iam", "333-iam"},
		run:  func(context.Context, string) error { return nil },
	}

	t.Run("with groups", func(t *testing.T) {
		logger, logs := testhelper.NewObserverLogger(t)
		m, err := NewManager(t.Context(), logger, time.Hour, time.Hour, reg, statushandler.NOOP{},
			WithGroups("account", accountOf), WithMaxConcurrentGroups(1))
		require.NoError(t, err)

		m.fetchIteration(t.Context())

		// One group at a time, so the start and the finish of the groups are in the order of their names.
		assert.Equal(t, []string{
			"Fetching account 111", "Fetching account 111 - Finished",
			"Fetching account 222", "Fetching account 222 - Finished",
			"Fetching account 333", "Fetching account 333 - Finished",
		}, groupLogs(logs))
	})

	t.Run("without groups", func(t *testing.T) {
		logger, logs := testhelper.NewObserverLogger(t)
		m, err := NewManager(t.Context(), logger, time.Hour, time.Hour, reg, statushandler.NOOP{}, WithMaxConcurrentGroups(1))
		require.NoError(t, err)

		m.fetchIteration(t.Context())

		assert.Empty(t, groupLogs(logs))
	})
}

func TestManager_groupKeys(t *testing.T) {
	keys := []string{"333-s3", "111-iam", "222-iam", "111-s3", "333-iam"}

	tests := []struct {
		name    string
		groupOf func(string) string
		want    []fetcherGroup
	}{
		{
			name: "without groups all the keys are one group",
			want: []fetcherGroup{{name: "", keys: keys}},
		},
		{
			name:    "groups are in the order of their names",
			groupOf: accountOf,
			want: []fetcherGroup{
				{name: "111", keys: []string{"111-iam", "111-s3"}},
				{name: "222", keys: []string{"222-iam"}},
				{name: "333", keys: []string{"333-s3", "333-iam"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Manager{groupOf: tt.groupOf}
			assert.Equal(t, tt.want, m.groupKeys(keys))
		})
	}
}

func TestManager_concurrentGroups(t *testing.T) {
	tests := []struct {
		name   string
		limit  int
		groups int
		want   int
	}{
		{name: "no limit runs all the groups", limit: 0, groups: 50, want: 50},
		{name: "limit below 1 runs all the groups", limit: -1, groups: 50, want: 50},
		{name: "limit below the groups", limit: 3, groups: 50, want: 3},
		{name: "limit above the groups", limit: 100, groups: 50, want: 50},
		{name: "no groups", limit: 3, groups: 0, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Manager{maxConcurrentGroups: tt.limit}
			assert.Equal(t, tt.want, m.concurrentGroups(tt.groups))
		})
	}
}
