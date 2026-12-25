package nodekit

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestBackgroundWaitsForStartedWork(t *testing.T) {
	var b Background
	ctx, cancel := context.WithCancel(context.Background())
	wait := b.Open(ctx)
	release := make(chan struct{})
	var finished atomic.Bool
	b.Go(func(ctx context.Context) {
		<-ctx.Done()
		<-release
		finished.Store(true)
	})
	cancel()
	waited := make(chan bool)
	go func() {
		wait()
		waited <- finished.Load()
	}()
	close(release)
	if !<-waited {
		t.Fatal("wait returned before the work it started had finished")
	}
}

func TestBackgroundStartsNothingAfterItsContextEnds(t *testing.T) {
	var b Background
	ctx, cancel := context.WithCancel(context.Background())
	wait := b.Open(ctx)
	cancel()
	var ran atomic.Bool
	b.Go(func(context.Context) { ran.Store(true) })
	wait()
	if ran.Load() {
		t.Fatal("work started after the context ended")
	}
}

func TestBackgroundRunsBeforeOpen(t *testing.T) {
	var b Background
	done := make(chan error)
	b.Go(func(ctx context.Context) { done <- ctx.Err() })
	if err := <-done; err != nil {
		t.Fatalf("context before Open = %v, want a live one", err)
	}
}

func TestPollAtStopsWhenDoneOrCanceled(t *testing.T) {
	calls := 0
	PollAt(context.Background(), []time.Duration{0, 0, 0}, func() bool { calls++; return calls == 2 })
	if calls != 2 {
		t.Fatalf("calls = %d, want to stop at the 2nd, which reports done", calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls = 0
	// The second offset is an hour away: only the cancellation ends this call.
	PollAt(ctx, []time.Duration{0, time.Hour}, func() bool { calls++; cancel(); return false })
	if calls != 1 {
		t.Fatalf("calls = %d, want none after cancellation", calls)
	}
}
