package outboundonce

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The same hand-off asked twice while its card waits is one card, answered for both; once allowed it goes again
// without a card; a refusal or a different hand-off asks again.
func TestOutboundOnceAsksOncePerHandOff(t *testing.T) {
	var o Once
	ctx := context.Background()
	var asked atomic.Int32
	release := make(chan bool)
	ask := func() (bool, string, error) { asked.Add(1); return <-release, "allowed", nil }
	key := Key("lead", "agent_send", "words", "to an Agent")
	var wg sync.WaitGroup
	got := make([]bool, 2)
	for i := range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); got[i], _, _ = o.Confirm(ctx, key, ask) }()
	}
	waitFor(t, "the first card", func() bool { return asked.Load() == 1 })
	waitFor(t, "the second call to join the card", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		f := o.flight[key]
		return f != nil && f.joined == 1
	})
	release <- true
	wg.Wait()
	if asked.Load() != 1 || !got[0] || !got[1] {
		t.Fatalf("asked %d times, answers %v", asked.Load(), got)
	}
	if ok, _, err := o.Confirm(ctx, key, func() (bool, string, error) { return false, "", errors.New("asked again") }); !ok || err != nil {
		t.Fatalf("an allowed hand-off was asked about again: %v %v", ok, err)
	}
	other := Key("lead", "agent_send", "other words", "to an Agent")
	if ok, _, _ := o.Confirm(ctx, other, func() (bool, string, error) { return false, "declined", nil }); ok {
		t.Fatal("a refused hand-off went")
	}
	if ok, _, _ := o.Confirm(ctx, other, func() (bool, string, error) { return true, "allowed", nil }); !ok {
		t.Fatal("a refusal was remembered")
	}
}

// waitFor waits up to 30 seconds for ok, yielding to the goroutines it waits on.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestOutboundOnceAbnormalAskExitReleasesFlightAndWakesWaiters(t *testing.T) {
	var o Once
	key := Key("lead", "agent_send", "aborted", "to an Agent")
	started := make(chan struct{})
	exitNow := make(chan struct{})
	leaderDone := make(chan struct{})

	go func() {
		defer close(leaderDone)
		_, _, _ = o.Confirm(context.Background(), key, func() (bool, string, error) {
			close(started)
			<-exitNow
			runtime.Goexit()
			return false, "", nil
		})
	}()
	<-started

	waiterCtx, cancelWaiter := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelWaiter()
	type result struct {
		ok      bool
		outcome string
		err     error
	}
	waiterDone := make(chan result, 1)
	go func() {
		ok, outcome, err := o.Confirm(waiterCtx, key, func() (bool, string, error) {
			return true, "unexpected", nil
		})
		waiterDone <- result{ok: ok, outcome: outcome, err: err}
	}()

	waitFor(t, "waiter joined", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		f := o.flight[key]
		return f != nil && f.joined == 1
	})

	close(exitNow)
	<-leaderDone

	got := <-waiterDone
	if got.ok || got.err == nil || errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("waiter after abnormal ask exit = (%v, %q, %v), want non-timeout abort error", got.ok, got.outcome, got.err)
	}

	o.mu.Lock()
	_, stillInFlight := o.flight[key]
	o.mu.Unlock()
	if stillInFlight {
		t.Fatal("abandoned flight remained wedged in o.flight")
	}

	nextCtx, cancelNext := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelNext()
	ok, outcome, err := o.Confirm(nextCtx, key, func() (bool, string, error) {
		return true, "allowed", nil
	})
	if err != nil || !ok || outcome != "allowed" {
		t.Fatalf("subsequent Confirm after abnormal exit = (%v, %q, %v), want (true, allowed, nil)", ok, outcome, err)
	}
}

func TestOutboundOnceAlreadyDoneContextSkipsAskAndWaiterJoin(t *testing.T) {
	var o Once
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	var asked atomic.Int32
	freshKey := Key("lead", "agent_send", "canceled-fresh", "to an Agent")
	ok, outcome, err := o.Confirm(canceledCtx, freshKey, func() (bool, string, error) {
		asked.Add(1)
		return true, "allowed", nil
	})
	if ok || outcome != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Confirm on fresh key = (%v, %q, %v), want (false, \"\", context.Canceled)", ok, outcome, err)
	}
	if asked.Load() != 0 {
		t.Fatalf("canceled Confirm invoked ask %d times, want 0", asked.Load())
	}

	// Already-canceled caller on an active flight must not increment f.joined.
	flightKey := Key("lead", "agent_send", "canceled-flight", "to an Agent")
	started := make(chan struct{})
	release := make(chan struct{})
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _, _ = o.Confirm(context.Background(), flightKey, func() (bool, string, error) {
			close(started)
			<-release
			return true, "allowed", nil
		})
	}()
	<-started

	ok, outcome, err = o.Confirm(canceledCtx, flightKey, func() (bool, string, error) {
		asked.Add(1)
		return true, "unexpected", nil
	})
	if ok || outcome != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Confirm on active flight = (%v, %q, %v), want (false, \"\", context.Canceled)", ok, outcome, err)
	}
	o.mu.Lock()
	f := o.flight[flightKey]
	joined := 0
	if f != nil {
		joined = f.joined
	}
	o.mu.Unlock()
	if joined != 0 {
		t.Fatalf("canceled Confirm incremented f.joined to %d, want 0", joined)
	}

	close(release)
	<-leaderDone
}
