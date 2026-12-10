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
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"
	"go.uber.org/goleak"

	"github.com/elastic/cloudbeat/internal/resources/fetching/cycle"
	"github.com/elastic/cloudbeat/internal/resources/fetching/registry"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

type ManagerTestSuite struct {
	suite.Suite
	registry      *registry.MockRegistry
	statusHandler *statushandler.MockStatusHandlerAPI
	opts          goleak.Option
}

const timeout = 2 * time.Second

func TestManagerTestSuite(t *testing.T) {
	testhelper.SkipLong(t)

	s := new(ManagerTestSuite)

	suite.Run(t, s)
}

func (s *ManagerTestSuite) SetupTest() {
	s.opts = goleak.IgnoreCurrent()
	s.registry = &registry.MockRegistry{}
	s.statusHandler = statushandler.NewMockStatusHandlerAPI(s.T())
}

func (s *ManagerTestSuite) TearDownTest() {
	// Verify no goroutines are leaking. Safest to keep this on top of the function.
	// Go defers are implemented as a LIFO stack. This should be the last one to run.
	goleak.VerifyNone(s.T(), s.opts)
}

func (s *ManagerTestSuite) TestManagerRun() {
	t := s.T()
	interval := 5 * time.Second
	fetcherName := "test_fetcher"

	s.registry.EXPECT().Keys().Return([]string{fetcherName, fetcherName, fetcherName, fetcherName, fetcherName}).Twice()
	s.registry.EXPECT().ShouldRun(mock.Anything).Return(true).Times(5)
	s.registry.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).Return(nil).Times(5)
	s.registry.EXPECT().Update(mock.Anything).Once()
	s.registry.EXPECT().Stop().Once()

	s.statusHandler.EXPECT().Reset().Once()

	m, err := NewManager(t.Context(), testhelper.NewLogger(s.T()), interval, timeout, s.registry, s.statusHandler)
	s.Require().NoError(err)

	m.Run()
	waitForACycleToEnd(interval)
	m.Stop()

	s.registry.AssertExpectations(s.T())
}

func (s *ManagerTestSuite) TestManagerRunPanic() {
	t := s.T()
	interval := 3 * time.Second
	fetcherMessage := "fetcher got panic"
	fetcherName := "panic_fetcher"

	s.registry.EXPECT().Keys().Return([]string{fetcherName}).Twice()
	s.registry.EXPECT().ShouldRun(mock.Anything).Return(true).Once()
	s.registry.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).Panic(fetcherMessage).Once()
	s.registry.EXPECT().Update(mock.Anything).Once()
	s.registry.EXPECT().Stop().Once()

	s.statusHandler.EXPECT().Reset().Once()

	m, err := NewManager(t.Context(), testhelper.NewLogger(s.T()), interval, timeout, s.registry, s.statusHandler)
	s.Require().NoError(err)

	m.Run()
	waitForACycleToEnd(interval)
	m.Stop()

	s.registry.AssertExpectations(s.T())
}

func (s *ManagerTestSuite) TestManagerRunTimeout() {
	t := s.T()
	fetcherDelay := 4 * time.Second
	interval := 5 * time.Second
	fetcherName := "delay_fetcher"

	s.registry.EXPECT().Keys().Return([]string{fetcherName}).Twice()
	s.registry.EXPECT().ShouldRun(mock.Anything).Return(true).Once()
	s.registry.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).WaitUntil(time.After(fetcherDelay)).Once()
	s.registry.EXPECT().Update(mock.Anything).Once()
	s.registry.EXPECT().Stop().Once()

	s.statusHandler.EXPECT().Reset().Once()

	m, err := NewManager(t.Context(), testhelper.NewLogger(s.T()), interval, timeout, s.registry, s.statusHandler)
	s.Require().NoError(err)

	m.Run()
	waitForACycleToEnd(interval)

	m.Stop()

	s.registry.AssertExpectations(s.T())
}

func (s *ManagerTestSuite) TestManagerFetchSingleTimeout() {
	t := s.T()
	fetcherDelay := 4 * time.Second
	interval := 3 * time.Second
	fetcherName := "timeout_fetcher"

	s.registry.EXPECT().ShouldRun(mock.Anything).Return(true).Once()
	s.registry.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).Call.Return(func(ctx context.Context, _ string, _ cycle.Metadata) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(fetcherDelay):
			return
		}
	}).Once()

	// call to status handler reset is not expected here

	m, err := NewManager(t.Context(), testhelper.NewLogger(s.T()), interval, timeout, s.registry, s.statusHandler)
	s.Require().NoError(err)

	err = m.fetchSingle(t.Context(), fetcherName, cycle.Metadata{})
	s.Require().Error(err)
	s.registry.AssertExpectations(s.T())
}

func (s *ManagerTestSuite) TestManagerRunShouldNotRun() {
	t := s.T()
	interval := 5 * time.Second
	fetcherName := "not_run_fetcher"

	s.registry.EXPECT().Keys().Return([]string{fetcherName}).Twice()
	s.registry.EXPECT().ShouldRun(mock.Anything).Return(false).Once()
	s.registry.EXPECT().Update(mock.Anything).Once()
	s.registry.EXPECT().Stop().Once()

	s.statusHandler.EXPECT().Reset().Once()

	d, err := NewManager(t.Context(), testhelper.NewLogger(s.T()), interval, timeout, s.registry, s.statusHandler)
	s.Require().NoError(err)

	d.Run()
	waitForACycleToEnd(interval)
	d.Stop()
	s.registry.AssertExpectations(s.T())
}

func (s *ManagerTestSuite) TestManagerStop() {
	t := s.T()
	interval := 30 * time.Second
	fetcherName := "run_fetcher"

	s.registry.EXPECT().Keys().Return([]string{fetcherName}).Twice()
	s.registry.EXPECT().ShouldRun(mock.Anything).Return(true).Once()
	s.registry.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
	s.registry.EXPECT().Update(mock.Anything).Once()
	s.registry.EXPECT().Stop().Once()

	s.statusHandler.EXPECT().Reset().Once()

	m, err := NewManager(t.Context(), testhelper.NewLogger(s.T()), interval, time.Second*5, s.registry, s.statusHandler)
	s.Require().NoError(err)

	m.Run()
	waitForACycleToEnd(2 * time.Second)
	m.Stop()
	time.Sleep(2 * time.Second)

	s.registry.AssertExpectations(s.T())
	s.Require().EqualError(context.Canceled, m.ctx.Err().Error())
}

func (s *ManagerTestSuite) TestManagerStopWithTimeout() {
	t := s.T()
	interval := 30 * time.Second
	fetcherName := "run_fetcher"

	ctx, cancel := context.WithTimeout(t.Context(), time.Second*2)
	defer cancel()

	s.registry.EXPECT().Keys().Return([]string{fetcherName}).Twice()
	s.registry.EXPECT().ShouldRun(mock.Anything).Return(true).Once()
	s.registry.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
	s.registry.EXPECT().Update(mock.Anything).Once()

	s.statusHandler.EXPECT().Reset().Once()

	m, err := NewManager(ctx, testhelper.NewLogger(s.T()), interval, time.Second*5, s.registry, s.statusHandler)
	s.Require().NoError(err)

	m.Run()
	time.Sleep(3 * time.Second)
	s.Require().EqualError(context.DeadlineExceeded, ctx.Err().Error())
	s.registry.AssertExpectations(s.T())
}

func (s *ManagerTestSuite) TestManagerRetryAfterFetcherError() {
	m, calls := s.runWithRetryingFetcher(30*time.Second, 50*time.Millisecond, func(call int32) error {
		if call == 1 {
			return errFetcher
		}
		return nil
	})

	s.Require().Eventually(func() bool { return calls.Load() == 2 }, 2*time.Second, 10*time.Millisecond, "the failed fetcher was not retried before the next interval")
	time.Sleep(500 * time.Millisecond)
	s.Equal(int32(2), calls.Load(), "a successful retry must not be followed by another retry")
	m.Stop()

	s.registry.AssertExpectations(s.T())
}

func (s *ManagerTestSuite) TestManagerRetryBudget() {
	m, calls := s.runWithRetryingFetcher(time.Second, 50*time.Millisecond, func(int32) error { return errFetcher })

	s.Require().Eventually(func() bool { return calls.Load() >= 1+maxRetries }, 2*time.Second, 10*time.Millisecond, "the failed fetcher was not retried enough times")
	time.Sleep(500 * time.Millisecond) // longer than the next doubled backoff would be, shorter than the interval
	s.Equal(int32(1+maxRetries), calls.Load(), "a fetcher that keeps failing must wait for the next interval after the retries are spent")

	s.Require().Eventually(func() bool { return calls.Load() >= 2+maxRetries }, 2*time.Second, 10*time.Millisecond, "the next interval did not run")
	time.Sleep(500 * time.Millisecond) // longer than all the retries together, shorter than the interval
	s.Equal(int32(2+maxRetries), calls.Load(), "the retries must not start again while the fetcher keeps failing")
	m.Stop()

	s.registry.AssertExpectations(s.T())
}

func (s *ManagerTestSuite) TestManagerNoRetryWithoutError() {
	m, calls := s.runWithRetryingFetcher(30*time.Second, 50*time.Millisecond, func(int32) error { return nil })

	time.Sleep(500 * time.Millisecond)
	s.Equal(int32(1), calls.Load(), "a clean cycle must not be retried")
	m.Stop()

	s.registry.AssertExpectations(s.T())
}

func (s *ManagerTestSuite) TestManagerStopCancelsRetry() {
	m, calls := s.runWithRetryingFetcher(30*time.Second, 300*time.Millisecond, func(int32) error { return errFetcher })

	s.Require().Eventually(func() bool { return calls.Load() == 1 }, 2*time.Second, 10*time.Millisecond)
	m.Stop()
	time.Sleep(time.Second)
	s.Equal(int32(1), calls.Load(), "a retry must not run after the manager is stopped")

	s.registry.AssertExpectations(s.T())
}

func (s *ManagerTestSuite) TestManagerRetryNotLaterThanInterval() {
	m, calls := s.runWithRetryingFetcher(500*time.Millisecond, time.Hour, func(int32) error { return errFetcher })

	s.Require().Eventually(func() bool { return calls.Load() >= 2 }, 2*time.Second, 10*time.Millisecond, "a backoff longer than the interval must not delay the next cycle")
	m.Stop()

	s.registry.AssertExpectations(s.T())
}

var errFetcher = errors.New("AccessDenied")

// runWithRetryingFetcher starts a manager with one fetcher. run gets the 1-based number of the call and returns its result.
func (s *ManagerTestSuite) runWithRetryingFetcher(interval, retryBackoff time.Duration, run func(call int32) error) (*Manager, *atomic.Int32) {
	t := s.T()
	fetcherName := "retry_fetcher"
	calls := &atomic.Int32{}

	s.registry.EXPECT().Keys().Return([]string{fetcherName})
	s.registry.EXPECT().ShouldRun(fetcherName).Return(true)
	s.registry.EXPECT().Run(mock.Anything, fetcherName, mock.Anything).RunAndReturn(func(_ context.Context, _ string, _ cycle.Metadata) error {
		return run(calls.Add(1))
	})
	s.registry.EXPECT().Update(mock.Anything)
	s.registry.EXPECT().Stop().Once()

	s.statusHandler.EXPECT().Reset()

	m, err := NewManager(t.Context(), testhelper.NewLogger(t), interval, timeout, s.registry, s.statusHandler)
	s.Require().NoError(err)
	m.retryBackoff = retryBackoff

	m.Run()
	return m, calls
}

func waitForACycleToEnd(interval time.Duration) {
	time.Sleep(interval - 1*time.Second)
}
