package db

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type safeRetryUsageError struct{}

func (safeRetryUsageError) Error() string     { return "injected retryable usage write" }
func (safeRetryUsageError) SafeToRetry() bool { return true }

func usageTestCall() ModelCall {
	return ModelCall{Purpose: "triage", Route: "api", Provider: "p", Model: "m"}
}

func TestModelUsageBatcherRetryCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &DB{}
		var calls atomic.Int32
		d.modelUsageWriteFn = func(context.Context, []ModelUsageDelta) error {
			calls.Add(1)
			return safeRetryUsageError{}
		}
		err := d.AddModelCallBatched(context.Background(), time.Now(), usageTestCall())
		if err == nil {
			t.Fatal("retryable write error was not returned")
		}
		if got := calls.Load(); got != int32(modelUsageMaxRetries+1) {
			t.Fatalf("write attempts=%d, want initial + %d retries", got, modelUsageMaxRetries)
		}
	})
}

func TestModelUsageBatcherDropsOversizedRequeue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &DB{}
		d.requeueModelUsage(make([]ModelUsageDelta, modelUsageRequeueMaxRows+1), 0)
		var calls atomic.Int32
		d.modelUsageWriteFn = func(context.Context, []ModelUsageDelta) error {
			calls.Add(1)
			return safeRetryUsageError{}
		}
		if err := d.AddModelCallBatched(context.Background(), time.Now(), usageTestCall()); err == nil {
			t.Fatal("write error was not returned")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("oversized batch was retried %d times", got)
		}
	})
}

func TestModelUsageBatcherCancelFlushesFinalBatch(t *testing.T) {
	d := &DB{}
	var writes atomic.Int32
	var rows atomic.Int32
	d.modelUsageWriteFn = func(_ context.Context, batch []ModelUsageDelta) error {
		writes.Add(1)
		rows.Add(int32(len(batch)))
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.AddModelCallBatched(ctx, time.Now(), usageTestCall()); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 1 || rows.Load() != 1 {
		t.Fatalf("final flush writes=%d rows=%d", writes.Load(), rows.Load())
	}
}

func TestModelUsageBatcherCloseDrainsAndDoubleCloseIsSafe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &DB{}
		started := make(chan struct{})
		release := make(chan struct{})
		var writes atomic.Int32
		d.modelUsageWriteFn = func(_ context.Context, batch []ModelUsageDelta) error {
			if writes.Add(1) == 1 {
				close(started)
				<-release
			}
			return nil
		}
		firstDone := make(chan error, 1)
		go func() { firstDone <- d.AddModelCallBatched(context.Background(), time.Now(), usageTestCall()) }()
		<-started
		if err := d.AddModelCallBatched(context.Background(), time.Now(), usageTestCall()); err != nil {
			t.Fatal(err)
		}
		closed := make(chan struct{})
		go func() { d.closeModelUsage(context.Background()); close(closed) }()
		close(release)
		select {
		case err := <-firstDone:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("flusher did not finish")
		}
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("close did not finish")
		}
		if got := writes.Load(); got != 2 {
			t.Fatalf("writes=%d, want initial batch and final drain", got)
		}
		d.closeModelUsage(context.Background())
		if got := writes.Load(); got != 2 {
			t.Fatalf("double close wrote %d times", got)
		}
	})
}

func TestModelUsageDBCloseTwice(t *testing.T) {
	d := open(t)
	d.Close()
	d.Close()
}
