package runtimesdk

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestEventDedupRepeatedTTLReuseKeepsOrderBounded is the regression test for
// the expired-key path: seen() deleted entries but left the key in order, so
// reusing one key across many TTL cycles grew order without bound.
func TestEventDedupRepeatedTTLReuseKeepsOrderBounded(t *testing.T) {
	cur := time.Unix(1_700_000_000, 0)
	d := newEventDedup(time.Minute, 1024, func() time.Time { return cur })
	const key = "reused-event-key"

	for cycle := 0; cycle < 500; cycle++ {
		d.mark(key)

		d.mu.Lock()
		orderLen, entryLen := len(d.order), len(d.entries)
		d.mu.Unlock()
		if orderLen != 1 || entryLen != 1 {
			t.Fatalf("cycle %d after mark: order=%d entries=%d, want 1/1", cycle, orderLen, entryLen)
		}

		// Advance past the TTL: seen reports expiry and must remove both the
		// entry and its queue node.
		cur = cur.Add(2 * time.Minute)
		if d.seen(key) {
			t.Fatalf("cycle %d: key must be expired after TTL", cycle)
		}
		d.mu.Lock()
		orderLen, entryLen = len(d.order), len(d.entries)
		d.mu.Unlock()
		if orderLen != 0 || entryLen != 0 {
			t.Fatalf("cycle %d after expiry: order=%d entries=%d, want 0/0", cycle, orderLen, entryLen)
		}
	}

	// Re-marking within the TTL must not append a second queue node.
	d.mark(key)
	d.mark(key)
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.order) != 1 || len(d.entries) != 1 {
		t.Fatalf("duplicate in-TTL marks: order=%d entries=%d, want 1/1", len(d.order), len(d.entries))
	}
}

// TestEventDedupExpiryRemovesOnlyExpiredOrderNode checks the queue stays
// consistent when one of several keys expires.
func TestEventDedupExpiryRemovesOnlyExpiredOrderNode(t *testing.T) {
	cur := time.Unix(1_700_000_000, 0)
	d := newEventDedup(time.Minute, 1024, func() time.Time { return cur })

	d.mark("a")
	cur = cur.Add(30 * time.Second)
	d.mark("b")
	cur = cur.Add(31 * time.Second) // a is now past TTL (61s), b is fresh (31s)

	if d.seen("a") {
		t.Fatal("a should be expired")
	}
	if !d.seen("b") {
		t.Fatal("b should still be within TTL")
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.order) != 1 || d.order[0] != "b" {
		t.Fatalf("order after a expiry = %#v, want [b]", d.order)
	}
	if _, ok := d.entries["a"]; ok {
		t.Fatal("a entry must be deleted")
	}
	if _, ok := d.entries["b"]; !ok {
		t.Fatal("b entry must remain")
	}
}

func TestSendDedupUnseenExpiresAfterTTL(t *testing.T) {
	cur := time.Unix(1_700_000_000, 0)
	d := newSendDedup(time.Minute, 10, func() time.Time { return cur })

	var calls int
	res, err := d.do(context.Background(), "m1", false, func(context.Context) (SendResult, error) {
		calls++
		return SendResult{OK: true, Queued: false}, nil
	})
	if err != nil || !res.OK || calls != 1 {
		t.Fatalf("initial send: res=%+v err=%v calls=%d", res, err, calls)
	}

	cur = cur.Add(2 * time.Minute)
	res, err = d.do(context.Background(), "m1", true, func(context.Context) (SendResult, error) {
		calls++
		return SendResult{OK: true, Queued: true}, nil
	})
	if err != nil || !res.OK || !res.Queued || calls != 2 {
		t.Fatalf("post-TTL send_unseen: res=%+v err=%v calls=%d, want Queued=true calls=2", res, err, calls)
	}
}

func TestSendDedupCapacityDoesNotEvictInFlight(t *testing.T) {
	d := newSendDedup(time.Minute, 2, time.Now)

	m1Started := make(chan struct{})
	allowM1 := make(chan struct{})
	var releaseOnce sync.Once
	releaseM1 := func() { releaseOnce.Do(func() { close(allowM1) }) }
	t.Cleanup(releaseM1)

	var m1Calls atomic.Int32
	g1Done := make(chan error, 1)
	go func() {
		_, err := d.do(context.Background(), "m1", false, func(context.Context) (SendResult, error) {
			m1Calls.Add(1)
			close(m1Started)
			<-allowM1
			return SendResult{OK: true}, nil
		})
		g1Done <- err
	}()
	<-m1Started

	// Insert two settled entries so total entries exceed max=2 while m1 is still in flight.
	for _, key := range []string{"m2", "m3"} {
		if _, err := d.do(context.Background(), key, false, func(context.Context) (SendResult, error) {
			return SendResult{OK: true}, nil
		}); err != nil {
			t.Fatalf("send %s: %v", key, err)
		}
	}

	// Duplicate m1 while original m1 is still running must coalesce instead of re-executing.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	g2Done := make(chan error, 1)
	go func() {
		_, err := d.do(ctx, "m1", false, func(context.Context) (SendResult, error) {
			m1Calls.Add(1)
			return SendResult{OK: true}, nil
		})
		g2Done <- err
	}()

	// Let both finish; check m1 still mapped before release.
	d.mu.Lock()
	_, m1Present := d.entries["m1"]
	d.mu.Unlock()
	if !m1Present {
		releaseM1()
		<-g1Done
		<-g2Done
		t.Fatalf("in-flight entry m1 was evicted before settling (calls=%d)", m1Calls.Load())
	}

	releaseM1()
	if err := <-g1Done; err != nil {
		t.Fatalf("g1 err: %v", err)
	}
	if err := <-g2Done; err != nil {
		t.Fatalf("g2 err: %v", err)
	}
	if got := m1Calls.Load(); got != 1 {
		t.Fatalf("m1 handler executed %d times, want 1", got)
	}

	d.mu.Lock()
	entryCount := len(d.entries)
	d.mu.Unlock()
	if entryCount > 2 {
		t.Fatalf("settled entry count = %d, want <= 2", entryCount)
	}
}

func TestSendDedupPanicEvictsEntryAndAllowsRetry(t *testing.T) {
	d := newSendDedup(time.Minute, 10, time.Now)

	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		_, _ = d.do(context.Background(), "m-panic", false, func(context.Context) (SendResult, error) {
			panic("boom")
		})
	}()
	if !panicked {
		t.Fatal("expected panic from fn to propagate")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	res, err := d.do(ctx, "m-panic", false, func(context.Context) (SendResult, error) {
		return SendResult{OK: true}, nil
	})
	if err != nil || !res.OK {
		t.Fatalf("retry after panic: res=%+v err=%v, want OK=true nil", res, err)
	}
}

type observeDoneCtx struct {
	context.Context
	once   sync.Once
	onDone func()
}

func (c *observeDoneCtx) Done() <-chan struct{} {
	c.once.Do(func() {
		if c.onDone != nil {
			c.onDone()
		}
	})
	return c.Context.Done()
}

func TestSendDedupLiveWaiterRetriesWhenLeaderCancelled(t *testing.T) {
	d := newSendDedup(time.Minute, 10, time.Now)

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leaderStarted := make(chan struct{})
	waiterBlocked := make(chan struct{})

	var calls atomic.Int32
	leaderDone := make(chan error, 1)
	go func() {
		_, err := d.do(leaderCtx, "m-cancel", false, func(ctx context.Context) (SendResult, error) {
			calls.Add(1)
			close(leaderStarted)
			<-ctx.Done()
			return SendResult{}, ctx.Err()
		})
		leaderDone <- err
	}()
	<-leaderStarted

	waiterCtx, cancelWaiter := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelWaiter()
	obsCtx := &observeDoneCtx{
		Context: waiterCtx,
		onDone:  func() { close(waiterBlocked) },
	}

	type sendOutcome struct {
		res SendResult
		err error
	}
	waiterDone := make(chan sendOutcome, 1)
	go func() {
		res, err := d.do(obsCtx, "m-cancel", false, func(ctx context.Context) (SendResult, error) {
			calls.Add(1)
			return SendResult{OK: true}, nil
		})
		waiterDone <- sendOutcome{res: res, err: err}
	}()

	<-waiterBlocked
	cancelLeader()

	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}
	out := <-waiterDone
	if out.err != nil || !out.res.OK {
		t.Fatalf("live waiter after cancelled leader: res=%+v err=%v, want OK=true nil", out.res, out.err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler calls = %d, want 2", got)
	}
}

func TestSendDedupLiveWaiterRetriesWhenLeaderPanics(t *testing.T) {
	d := newSendDedup(time.Minute, 10, time.Now)

	leaderStarted := make(chan struct{})
	waiterBlocked := make(chan struct{})
	var calls atomic.Int32

	leaderDone := make(chan bool, 1)
	go func() {
		recovered := false
		defer func() {
			if recover() != nil {
				recovered = true
			}
			leaderDone <- recovered
		}()
		_, _ = d.do(context.Background(), "m-panic-wait", false, func(context.Context) (SendResult, error) {
			calls.Add(1)
			close(leaderStarted)
			<-waiterBlocked
			panic("boom")
		})
	}()
	<-leaderStarted

	waiterCtx, cancelWaiter := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelWaiter()
	obsCtx := &observeDoneCtx{
		Context: waiterCtx,
		onDone:  func() { close(waiterBlocked) },
	}

	res, err := d.do(obsCtx, "m-panic-wait", false, func(context.Context) (SendResult, error) {
		calls.Add(1)
		return SendResult{OK: true}, nil
	})
	if !<-leaderDone {
		t.Fatal("expected leader panic")
	}
	if err != nil || !res.OK {
		t.Fatalf("live waiter after panicked leader: res=%+v err=%v, want OK=true nil", res, err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler calls = %d, want 2", got)
	}
}

func TestSendDedupSendUnseenDoesNotSupersedePendingUnknown(t *testing.T) {
	d := newSendDedup(time.Minute, 10, time.Now)

	unknownData, err := json.Marshal(SendErrorData{Delivered: "unknown"})
	if err != nil {
		t.Fatalf("marshal SendErrorData: %v", err)
	}
	unknownErr := NewRPCError(ErrCodeInternal, "delivery unknown", unknownData)

	leaderStarted := make(chan struct{})
	waiterBlocked := make(chan struct{})
	var calls atomic.Int32

	leaderDone := make(chan error, 1)
	go func() {
		_, err := d.do(context.Background(), "m-unknown", false, func(context.Context) (SendResult, error) {
			calls.Add(1)
			close(leaderStarted)
			<-waiterBlocked
			return SendResult{}, unknownErr
		})
		leaderDone <- err
	}()
	<-leaderStarted

	waiterCtx, cancelWaiter := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelWaiter()
	obsCtx := &observeDoneCtx{
		Context: waiterCtx,
		onDone:  func() { close(waiterBlocked) },
	}

	// A send_unseen joining an in-flight attempt must inherit its outcome
	// instead of launching a second unverified send when it settles unknown.
	_, err = d.do(obsCtx, "m-unknown", true, func(context.Context) (SendResult, error) {
		calls.Add(1)
		return SendResult{OK: true, Queued: true}, nil
	})
	if lerr := <-leaderDone; !isDeliveredUnknown(lerr) {
		t.Fatalf("leader err = %v, want delivered=unknown", lerr)
	}
	if !isDeliveredUnknown(err) {
		t.Fatalf("send_unseen joining pending unknown err = %v, want delivered=unknown", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler calls while pending = %d, want 1", got)
	}

	// Once settled as unknown, a subsequent checked send_unseen supersedes it.
	res, err := d.do(context.Background(), "m-unknown", true, func(context.Context) (SendResult, error) {
		calls.Add(1)
		return SendResult{OK: true, Queued: true}, nil
	})
	if err != nil || !res.OK || !res.Queued {
		t.Fatalf("send_unseen after settled unknown: res=%+v err=%v, want OK=true Queued=true", res, err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler calls after settled supersede = %d, want 2", got)
	}
}

func TestSendDedupOrdinaryErrorStillCoalescesInFlightWaiter(t *testing.T) {
	d := newSendDedup(time.Minute, 10, time.Now)
	busyErr := NewRPCError("busy", "session busy", nil)

	leaderStarted := make(chan struct{})
	waiterBlocked := make(chan struct{})
	var calls atomic.Int32

	leaderDone := make(chan error, 1)
	go func() {
		_, err := d.do(context.Background(), "m-busy", false, func(context.Context) (SendResult, error) {
			calls.Add(1)
			close(leaderStarted)
			<-waiterBlocked
			return SendResult{}, busyErr
		})
		leaderDone <- err
	}()
	<-leaderStarted

	waiterCtx, cancelWaiter := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelWaiter()
	obsCtx := &observeDoneCtx{
		Context: waiterCtx,
		onDone:  func() { close(waiterBlocked) },
	}

	_, err := d.do(obsCtx, "m-busy", false, func(context.Context) (SendResult, error) {
		calls.Add(1)
		return SendResult{OK: true}, nil
	})
	if lerr := <-leaderDone; !errors.Is(lerr, busyErr) {
		t.Fatalf("leader err = %v, want busyErr", lerr)
	}
	if !errors.Is(err, busyErr) {
		t.Fatalf("waiter err = %v, want coalesced busyErr", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler calls = %d, want 1", got)
	}

	// Entry was evicted, so a subsequent retry executes fresh.
	res, err := d.do(context.Background(), "m-busy", false, func(context.Context) (SendResult, error) {
		calls.Add(1)
		return SendResult{OK: true}, nil
	})
	if err != nil || !res.OK || calls.Load() != 2 {
		t.Fatalf("post-error retry: res=%+v err=%v calls=%d, want OK=true calls=2", res, err, calls.Load())
	}
}
