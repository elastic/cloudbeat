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
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/elastic/cloudbeat/internal/infra/clog"
	"github.com/elastic/cloudbeat/internal/resources/fetching/cycle"
	"github.com/elastic/cloudbeat/internal/resources/fetching/registry"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

const scopeName = "github.com/elastic/cloudbeat/internal/resources/fetching/manager"

// After a cycle with a fetcher error the next cycle starts after a bounded backoff instead of a whole interval
const (
	defaultRetryBackoff = time.Minute
	maxRetries          = 3
)

var (
	tracer = otel.Tracer(scopeName)
	meter  = otel.Meter(scopeName)
)

type Manager struct {
	log *clog.Logger

	// Duration of a single fetcher
	timeout time.Duration

	// Duration between two consecutive cycles
	interval time.Duration

	// Delay before the first retry of a cycle with a fetcher error, doubled on each further retry
	retryBackoff time.Duration

	fetcherRegistry registry.Registry

	// groupOf returns the group of a fetcher from its key. It is nil when the fetchers are not in groups.
	groupOf func(key string) string

	// groupKind is what a group is, for the logs. For example "account".
	groupKind string

	// Number of groups that run at the same time
	maxConcurrentGroups int

	ctx    context.Context //nolint:containedctx
	cancel context.CancelFunc

	statusHandler statushandler.StatusHandlerAPI
}

type Option func(m *Manager)

// WithGroups puts the fetchers in groups, where groupOf returns the group of a fetcher from its key.
// A benchmark that makes fetchers for each account of an organization uses the account as the group.
// The fetchers of a group start together, and WithMaxConcurrentGroups limits the groups that run at the same
// time. The duration limit of a fetcher starts when its group starts.
//
// kind is what a group is, for example "account". The manager logs when it starts and when it finishes each
// group, as "Fetching account 123456789012" and "Fetching account 123456789012 - Finished after 2m3s".
//
// Without this option all the fetchers are one group, so they all start together.
func WithGroups(kind string, groupOf func(key string) string) Option {
	return func(m *Manager) {
		m.groupKind = kind
		m.groupOf = groupOf
	}
}

// WithMaxConcurrentGroups sets the number of groups of fetchers that run at the same time, see WithGroups.
// Without this option, or with a number below 1, all the groups run at the same time.
func WithMaxConcurrentGroups(maxConcurrent int) Option {
	return func(m *Manager) {
		m.maxConcurrentGroups = maxConcurrent
	}
}

func NewManager(ctx context.Context, log *clog.Logger, interval time.Duration, timeout time.Duration, fetchers registry.Registry, statusHandler statushandler.StatusHandlerAPI, options ...Option) (*Manager, error) {
	ctx, cancel := context.WithCancel(ctx)

	m := &Manager{
		log:             log,
		timeout:         timeout,
		interval:        interval,
		retryBackoff:    defaultRetryBackoff,
		fetcherRegistry: fetchers,
		ctx:             ctx,
		cancel:          cancel,
		statusHandler:   statusHandler,
	}
	for _, fn := range options {
		fn(m)
	}
	return m, nil
}

// Run starts all configured fetchers to collect resources.
func (m *Manager) Run() {
	go m.fetchAndSleep(m.ctx)
}

func (m *Manager) Stop() {
	m.cancel()
	m.fetcherRegistry.Stop()
}

func (m *Manager) fetchAndSleep(ctx context.Context) {
	counter, err := meter.Int64Counter("cloudbeat.fetcher.manager.cycles")
	if err != nil {
		m.log.Errorf("Failed to create fetcher manager cycles counter: %v", err)
	}

	// set immediate exec for first time run
	timer := time.NewTimer(0)
	defer timer.Stop()

	retries := 0
	for {
		select {
		case <-ctx.Done():
			m.log.Info("Fetchers manager canceled")
			return
		case <-timer.C:
			counter.Add(ctx, 1)
			start := time.Now()
			// this is blocking so a retry can not overlap a cycle that is still running
			// in case there is a blocking fetcher it will halt (til the m.timeout)
			// Two cycles at the same time use twice the memory, so a cycle that takes longer than the interval
			// makes the next cycle start when it ends.
			failed := m.fetchIteration(ctx)
			next := m.interval - time.Since(start)
			if failed && ctx.Err() == nil && retries < maxRetries {
				// a transient error (e.g. RBAC propagation right after onboarding) must not leave a gap of a whole interval
				next = min(next, m.retryBackoff<<retries)
				retries++
				m.log.Infof("Cycle had fetcher errors, next cycle in %v (retry %d/%d)", next, retries, maxRetries)
			} else if !failed {
				retries = 0
			}
			timer.Reset(next)
		}
	}
}

// fetchIteration waits for all the registered fetchers and trigger them to fetch relevant resources.
// It reports whether any fetcher failed. The function must not get called in parallel.
func (m *Manager) fetchIteration(ctx context.Context) bool {
	ctx, span := tracer.Start(
		ctx,
		"manager.Manager.fetchIteration",
		trace.WithAttributes(attribute.String("transaction.type", "request")),
	)
	defer span.End()
	logger := m.log.WithSpanContext(span.SpanContext())

	m.statusHandler.Reset()

	m.fetcherRegistry.Update(ctx)
	logger.Infof("Manager triggered fetching for %d fetchers", len(m.fetcherRegistry.Keys()))

	start := time.Now()
	seq := start.Unix()
	logger.Infof("Cycle %d has started", seq)

	var failed atomic.Bool
	groups := m.groupKeys(m.fetcherRegistry.Keys())
	// A group takes one of these slots while it runs.
	slots := make(chan struct{}, m.concurrentGroups(len(groups)))
	wg := &sync.WaitGroup{}
	for _, group := range groups {
		if !takeSlot(ctx, slots) {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			if m.fetchGroup(ctx, logger, group, cycle.Metadata{Sequence: seq}) {
				failed.Store(true)
			}
		})
	}

	wg.Wait()
	logger.Infof("Manager finished waiting and sending data after %d milliseconds", time.Since(start).Milliseconds())
	logger.Infof("Cycle %d resource fetching has ended", seq)
	return failed.Load()
}

// fetcherGroup is the keys of the fetchers of one group.
type fetcherGroup struct {
	name string
	keys []string
}

// fetchGroup runs the fetchers of a group together and waits for them. It reports whether any fetcher failed.
func (m *Manager) fetchGroup(ctx context.Context, logger *clog.Logger, group fetcherGroup, cycleMetadata cycle.Metadata) bool {
	// Without groups there is one group with all the fetchers, and the logs of the cycle are enough.
	if m.groupOf != nil {
		start := time.Now()
		logger.Infof("Fetching %s %s", m.groupKind, group.name)
		defer func() {
			logger.Infof("Fetching %s %s - Finished after %s", m.groupKind, group.name, time.Since(start))
		}()
	}

	var failed atomic.Bool
	wg := &sync.WaitGroup{}
	for _, key := range group.keys {
		wg.Go(func() {
			err := m.fetchSingle(ctx, key, cycleMetadata)
			if err != nil {
				failed.Store(true)
				logger.Errorf("Error running fetcher for key %s: %v", key, err)
			}
		})
	}
	wg.Wait()
	return failed.Load()
}

// groupKeys returns the keys of each group. The groups are in the order of their names, so that a group runs at
// about the same time in each cycle. All the keys are one group when the fetchers are not in groups.
func (m *Manager) groupKeys(keys []string) []fetcherGroup {
	if m.groupOf == nil {
		return []fetcherGroup{{name: "", keys: keys}}
	}

	byGroup := make(map[string][]string)
	for _, key := range keys {
		group := m.groupOf(key)
		byGroup[group] = append(byGroup[group], key)
	}

	groups := make([]fetcherGroup, 0, len(byGroup))
	for _, name := range slices.Sorted(maps.Keys(byGroup)) {
		groups = append(groups, fetcherGroup{name: name, keys: byGroup[name]})
	}
	return groups
}

// concurrentGroups returns the number of groups to run at the same time. It is all the groups when there is no limit.
func (m *Manager) concurrentGroups(groups int) int {
	if m.maxConcurrentGroups < 1 {
		return groups
	}
	return min(m.maxConcurrentGroups, groups)
}

// takeSlot waits for a slot and takes it. It returns false if the context is done first.
func takeSlot(ctx context.Context, slots chan<- struct{}) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case slots <- struct{}{}:
		return true
	}
}

func (m *Manager) fetchSingle(ctx context.Context, k string, cycleMetadata cycle.Metadata) error {
	if !m.fetcherRegistry.ShouldRun(k) {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()

	// The buffer is required to avoid go-routine leaks in a case a fetcher timed out
	errCh := make(chan error, 1)

	go func() {
		defer close(errCh)
		errCh <- m.fetchProtected(ctx, k, cycleMetadata)
	}()

	select {
	case <-ctx.Done():
		switch ctx.Err() {
		case context.DeadlineExceeded:
			return fmt.Errorf("fetcher %s reached a timeout after %v seconds", k, m.timeout.Seconds())
		case context.Canceled:
			return fmt.Errorf("fetcher %s %s", k, ctx.Err().Error())
		default:
			return fmt.Errorf("fetcher %s failed with an unknown error: %v", k, ctx.Err())
		}

	case err := <-errCh:
		return err
	}
}

// fetchProtected protect the fetching goroutine from getting panic
func (m *Manager) fetchProtected(ctx context.Context, k string, metadata cycle.Metadata) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("fetcher %s recovered from panic: %v", k, r)
		}
	}()

	return m.fetcherRegistry.Run(ctx, k, metadata)
}
