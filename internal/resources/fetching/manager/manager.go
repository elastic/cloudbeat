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

	ctx    context.Context //nolint:containedctx
	cancel context.CancelFunc

	statusHandler statushandler.StatusHandlerAPI
}

func NewManager(ctx context.Context, log *clog.Logger, interval time.Duration, timeout time.Duration, fetchers registry.Registry, statusHandler statushandler.StatusHandlerAPI) (*Manager, error) {
	ctx, cancel := context.WithCancel(ctx)

	return &Manager{
		log:             log,
		timeout:         timeout,
		interval:        interval,
		retryBackoff:    defaultRetryBackoff,
		fetcherRegistry: fetchers,
		ctx:             ctx,
		cancel:          cancel,
		statusHandler:   statusHandler,
	}, nil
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
	wg := &sync.WaitGroup{}
	for _, key := range m.fetcherRegistry.Keys() {
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			err := m.fetchSingle(ctx, k, cycle.Metadata{Sequence: seq})
			if err != nil {
				failed.Store(true)
				logger.Errorf("Error running fetcher for key %s: %v", k, err)
			}
		}(key)
	}

	wg.Wait()
	logger.Infof("Manager finished waiting and sending data after %d milliseconds", time.Since(start).Milliseconds())
	logger.Infof("Cycle %d resource fetching has ended", seq)
	return failed.Load()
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
