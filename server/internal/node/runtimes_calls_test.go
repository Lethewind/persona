//go:build !node_shard || node_runtime

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
)

func TestRuntimeSessionItemsSingleflightCoalescesAndIsolatesCancel(t *testing.T) {
	t.Run("coalesce_and_single_caller_cancel_does_not_abort_peers", func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{}, 4)
		release := make(chan struct{})
		rtCtxCanceled := make(chan struct{}, 1)

		h := newPipeRuntimeConn(t, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if method != "session.items" {
				return nil, errors.New("unexpected method: " + method)
			}
			calls.Add(1)
			started <- struct{}{}
			select {
			case <-release:
				return json.RawMessage(`{"session_id":"rt-1","extra":"ok","items":[{"id":"i1","seq":1,"role":"assistant","kind":"text","text":"hello"}]}`), nil
			case <-ctx.Done():
				rtCtxCanceled <- struct{}{}
				return nil, ctx.Err()
			}
		})

		n := &Node{}
		p1 := json.RawMessage(`{"session_id":"rt-1","fold_work":false,"before_seq":0}`)
		p2 := json.RawMessage(`{ "before_seq": 0, "fold_work": false, "session_id": "rt-1" }`)
		p3 := json.RawMessage(`{"fold_work":false,"session_id":"rt-1","before_seq":0}`)

		type result struct {
			raw json.RawMessage
			err error
		}
		ctxA, cancelA := context.WithCancel(context.Background())
		defer cancelA()
		resA := make(chan result, 1)
		resB := make(chan result, 1)
		resC := make(chan result, 1)

		callOne := func(ctx context.Context, params json.RawMessage, ch chan<- result) {
			res, err, handled := n.runtimeHandle(ctx, h, "session.items", params)
			if !handled {
				ch <- result{err: errors.New("not handled")}
				return
			}
			raw, _ := res.(json.RawMessage)
			ch <- result{raw: raw, err: err}
		}

		go callOne(ctxA, p1, resA)
		<-started

		// Joiners enter while the first request is in flight.
		go callOne(context.Background(), p2, resB)
		go callOne(context.Background(), p3, resC)

		// Wait until both joiners are registered on the in-flight entry (no time.Sleep).
		key, ok := normalizeSessionItemsKey(h, "rt-1", p1)
		if !ok {
			t.Fatal("expected valid singleflight key")
		}
		for n.runtimeItemsFlights.fg.Waiters(key) != 3 {
		}

		// Cancel caller A: only A should fail; the underlying RPC must stay alive for B and C.
		cancelA()
		gotA := <-resA
		if !errors.Is(gotA.err, context.Canceled) {
			t.Fatalf("caller A err = %v, want context.Canceled", gotA.err)
		}
		select {
		case <-rtCtxCanceled:
			t.Fatal("underlying runtime RPC was canceled while peers were still waiting")
		default:
		}

		close(release)
		gotB := <-resB
		gotC := <-resC
		if gotB.err != nil || gotC.err != nil {
			t.Fatalf("peer errors: B=%v C=%v", gotB.err, gotC.err)
		}
		if calls.Load() != 1 {
			t.Fatalf("runtime RPC count = %d, want 1", calls.Load())
		}
		if !bytes.Equal(gotB.raw, gotC.raw) {
			t.Fatalf("peer payloads differ: B=%s C=%s", string(gotB.raw), string(gotC.raw))
		}

		// Mutating B's returned byte slice must not mutate C's copy.
		origC := string(gotC.raw)
		if len(gotB.raw) > 0 {
			gotB.raw[0] = 'X'
		}
		if string(gotC.raw) != origC {
			t.Fatal("mutating one caller's response mutated a peer's response slice")
		}

		// After the flight completes, a subsequent identical call must not hit a stale cache.
		resAfter, errAfter, handled := n.runtimeHandle(context.Background(), h, "session.items", p1)
		if !handled || errAfter != nil || len(resAfter.(json.RawMessage)) == 0 {
			t.Fatalf("post-flight call failed: handled=%v err=%v", handled, errAfter)
		}
		if calls.Load() != 2 {
			t.Fatalf("post-flight runtime RPC count = %d, want 2 (no stale caching)", calls.Load())
		}
	})

	t.Run("all_waiters_canceled_cancels_underlying_flight_and_invalidate_breaks_join", func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{}, 2)
		flightCanceled := make(chan struct{}, 1)

		n := &Node{}
		h := &runtimeConn{hello: runtimeHello{Runtime: "fake-rt"}}
		key, ok := normalizeSessionItemsKey(h, "rt-2", json.RawMessage(`{"session_id":"rt-2","before_seq":0}`))
		if !ok {
			t.Fatal("expected valid key")
		}

		run := func(ctx context.Context) (json.RawMessage, error) {
			calls.Add(1)
			started <- struct{}{}
			<-ctx.Done()
			flightCanceled <- struct{}{}
			return nil, ctx.Err()
		}

		ctx1, cancel1 := context.WithCancel(context.Background())
		ctx2, cancel2 := context.WithCancel(context.Background())
		err1 := make(chan error, 1)
		err2 := make(chan error, 1)

		go func() {
			_, err := n.runtimeItemsFlights.do(ctx1, key, run)
			err1 <- err
		}()
		<-started

		go func() {
			_, err := n.runtimeItemsFlights.do(ctx2, key, run)
			err2 <- err
		}()
		for n.runtimeItemsFlights.fg.Waiters(key) != 2 {
		}

		// Canceling first waiter keeps flight running.
		cancel1()
		if err := <-err1; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter 1 err = %v, want context.Canceled", err)
		}
		select {
		case <-flightCanceled:
			t.Fatal("flight canceled while waiter 2 was still active")
		default:
		}

		// Canceling the last waiter cancels the underlying flight context immediately.
		cancel2()
		if err := <-err2; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter 2 err = %v, want context.Canceled", err)
		}
		<-flightCanceled
		if calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", calls.Load())
		}

		// Invalidate detaches an in-flight read so post-write reads start a fresh RPC while pre-write readers finish.
		started1 := make(chan struct{}, 1)
		release1 := make(chan struct{})
		started2 := make(chan struct{}, 1)
		release2 := make(chan struct{})
		var seq atomic.Int32

		runWriteBarrier := func(ctx context.Context) (json.RawMessage, error) {
			n := seq.Add(1)
			if n == 1 {
				started1 <- struct{}{}
				<-release1
				return json.RawMessage(`{"items":[],"gen":1}`), nil
			}
			started2 <- struct{}{}
			<-release2
			return json.RawMessage(`{"items":[],"gen":2}`), nil
		}

		out1 := make(chan json.RawMessage, 1)
		out2 := make(chan json.RawMessage, 1)
		go func() {
			raw, err := n.runtimeItemsFlights.do(context.Background(), key, runWriteBarrier)
			if err != nil {
				t.Errorf("read 1 err: %v", err)
			}
			out1 <- raw
		}()
		<-started1

		n.runtimeItemsFlights.invalidate("rt-2")

		go func() {
			raw, err := n.runtimeItemsFlights.do(context.Background(), key, runWriteBarrier)
			if err != nil {
				t.Errorf("read 2 err: %v", err)
			}
			out2 <- raw
		}()
		<-started2

		close(release1)
		close(release2)
		if got := string(<-out1); got != `{"items":[],"gen":1}` {
			t.Fatalf("pre-write read got %s", got)
		}
		if got := string(<-out2); got != `{"items":[],"gen":2}` {
			t.Fatalf("post-write read got %s", got)
		}
	})
}
