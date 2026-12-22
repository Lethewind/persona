package bus

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestHandoverHoldFIFOReplayOnConfirm(t *testing.T) {
	var h HandoverHold
	defer h.Close()

	if err := h.Begin("assistant", 10, 11, 5*time.Second, nil); err != nil {
		t.Fatalf("Begin err = %v", err)
	}
	if !h.IsHolding("assistant") {
		t.Fatal("expected IsHolding=true after Begin")
	}

	const n = 8
	var orderMu sync.Mutex
	var gotOrder []int
	entered := make(chan int, n)
	done := make(chan error, n)

	for i := range n {
		go func(idx int) {
			entered <- idx
			outcome, release, err := h.WaitTurn(t.Context(), "assistant")
			if err != nil {
				done <- err
				return
			}
			if !outcome.IsConfirmed() {
				release()
				done <- errors.New("unexpected outcome: " + outcome.String())
				return
			}
			orderMu.Lock()
			gotOrder = append(gotOrder, idx)
			orderMu.Unlock()
			release()
			done <- nil
		}(i)
		<-entered
		deadline := time.Now().Add(2 * time.Second)
		for h.Stats("assistant").Waiters() < i+1 {
			if time.Now().After(deadline) {
				t.Fatalf("waiter %d did not enqueue in time", i)
			}
			runtime.Gosched()
		}
	}

	if got := h.Stats("assistant").Waiters(); got != n {
		t.Fatalf("waiters = %d, want %d", got, n)
	}

	if err := h.Confirm("assistant", 11); err != nil {
		t.Fatalf("Confirm err = %v", err)
	}
	for range n {
		if err := <-done; err != nil {
			t.Fatalf("waiter returned err = %v, want nil", err)
		}
	}
	if len(gotOrder) != n {
		t.Fatalf("replayed %d waiters, want %d", len(gotOrder), n)
	}
	for i, got := range gotOrder {
		if got != i {
			t.Fatalf("FIFO order violated at index %d: got %v", i, gotOrder)
		}
	}
	st := h.Stats("assistant")
	if st.Active() || st.Waiters() != 0 || st.HighWriterEpoch() != 11 || st.ReplayedTotal() != n || st.ConfirmedTotal() != 1 {
		t.Fatalf("unexpected post-confirm stats: active=%v waiters=%d highEpoch=%d replayed=%d confirmed=%d",
			st.Active(), st.Waiters(), st.HighWriterEpoch(), st.ReplayedTotal(), st.ConfirmedTotal())
	}
}

func TestHandoverHoldOverflowAndTimeoutAndZeroLeaks(t *testing.T) {
	var h HandoverHold
	h.SetLimits(5*time.Second, 2)
	defer h.Close()

	if err := h.Begin("assistant", 5, 6, 5*time.Second, nil); err != nil {
		t.Fatalf("Begin: %v", err)
	}

	waitDone := make(chan error, 2)
	for i := range 2 {
		go func() {
			_, err := h.Wait(t.Context(), "assistant")
			waitDone <- err
		}()
		deadline := time.Now().Add(2 * time.Second)
		for h.Stats("assistant").Waiters() < i+1 {
			if time.Now().After(deadline) {
				t.Fatalf("waiter %d failed to register", i)
			}
			runtime.Gosched()
		}
	}

	// 3rd waiter overflows maxWaiters=2 immediately with ErrHandoverHoldOverflow.
	if _, err := h.Wait(t.Context(), "assistant"); !errors.Is(err, ErrHandoverHoldOverflow) {
		t.Fatalf("overflow Wait err = %v, want ErrHandoverHoldOverflow", err)
	}
	if RetryAfterHandoverOverflow == "" || h.Remaining("assistant") <= 0 {
		t.Fatalf("expected positive remaining window and non-empty RetryAfterHandoverOverflow")
	}
	if got := h.Stats("assistant").OverflowTotal(); got != 1 {
		t.Fatalf("OverflowTotal = %d, want 1", got)
	}

	// Confirm releases the 2 admitted waiters cleanly.
	if err := h.Confirm("assistant", 6); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	for range 2 {
		if werr := <-waitDone; werr != nil {
			t.Fatalf("admitted waiter err = %v, want nil", werr)
		}
	}

	// Timeout test: hold expires after 25ms, invokes onTimeout, returns ErrHandoverHoldTimeout.
	var h2 HandoverHold
	h2.SetLimits(25*time.Millisecond, 16)
	defer h2.Close()
	timedOut := make(chan struct{}, 1)
	if err := h2.Begin("assistant", 3, 4, 25*time.Millisecond, func() { timedOut <- struct{}{} }); err != nil {
		t.Fatalf("h2 Begin: %v", err)
	}
	if _, err := h2.Wait(t.Context(), "assistant"); !errors.Is(err, ErrHandoverHoldTimeout) {
		t.Fatalf("Wait after timeout err = %v, want ErrHandoverHoldTimeout", err)
	}
	select {
	case <-timedOut:
	case <-time.After(2 * time.Second):
		t.Fatal("onTimeout callback was not invoked")
	}
	st := h2.Stats("assistant")
	if st.Active() || st.Waiters() != 0 || st.TimeoutTotal() != 1 {
		t.Fatalf("post-timeout stats: active=%v waiters=%d timeout=%d", st.Active(), st.Waiters(), st.TimeoutTotal())
	}
}

func TestHandoverHoldCancelDuringTurnstileDoesNotStallNextWaiter(t *testing.T) {
	var h HandoverHold
	defer h.Close()

	if err := h.Begin("assistant", 1, 2, 5*time.Second, nil); err != nil {
		t.Fatalf("Begin: %v", err)
	}

	cctx, cancel := context.WithCancel(t.Context())
	firstErr := make(chan error, 1)
	go func() {
		_, rel, err := h.WaitTurn(cctx, "assistant")
		rel()
		firstErr <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for h.Stats("assistant").Waiters() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("first waiter never queued")
		}
		runtime.Gosched()
	}

	var secondRan atomic.Bool
	secondErr := make(chan error, 1)
	go func() {
		_, rel, err := h.WaitTurn(t.Context(), "assistant")
		if err == nil {
			secondRan.Store(true)
		}
		rel()
		secondErr <- err
	}()
	deadline = time.Now().Add(2 * time.Second)
	for h.Stats("assistant").Waiters() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("second waiter never queued")
		}
		runtime.Gosched()
	}

	cancel()
	if err := <-firstErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter err = %v, want context.Canceled", err)
	}
	if err := h.Confirm("assistant", 2); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	if err := <-secondErr; err != nil {
		t.Fatalf("second waiter err = %v, want nil", err)
	}
	if !secondRan.Load() {
		t.Fatal("second waiter did not run")
	}
}

func TestHandoverHoldAbortAndEpochWatermarkAndClose(t *testing.T) {
	var h HandoverHold
	defer h.Close()

	if err := h.Begin("assistant", 10, 11, 5*time.Second, nil); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	waitCh := make(chan HandoverOutcome, 1)
	waitErr := make(chan error, 1)
	go func() {
		o, err := h.Wait(t.Context(), "assistant")
		waitCh <- o
		waitErr <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for h.Stats("assistant").Waiters() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("waiter did not register")
		}
		runtime.Gosched()
	}

	if err := h.Abort("assistant", 12); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if err := <-waitErr; err != nil {
		t.Fatalf("waiter after Abort err = %v, want nil", err)
	}
	if o := <-waitCh; !o.IsAborted() {
		t.Fatalf("waiter outcome = %s, want aborted", o)
	}
	if ok, high := h.CheckWriterEpoch("assistant", 11); ok || high != 12 {
		t.Fatalf("CheckWriterEpoch(11) = (%v, %d), want (false, 12)", ok, high)
	}
	if ok, high := h.CheckWriterEpoch("assistant", 12); !ok || high != 12 {
		t.Fatalf("CheckWriterEpoch(12) = (%v, %d), want (true, 12)", ok, high)
	}

	// Close releases active waiters immediately with ErrHandoverAborted.
	var hClose HandoverHold
	_ = hClose.Begin("assistant", 1, 2, 5*time.Second, nil)
	closeWait := make(chan error, 1)
	go func() {
		_, err := hClose.Wait(t.Context(), "assistant")
		closeWait <- err
	}()
	deadline = time.Now().Add(2 * time.Second)
	for hClose.Stats("assistant").Waiters() < 1 && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	hClose.Close()
	if err := <-closeWait; !errors.Is(err, ErrHandoverAborted) {
		t.Fatalf("Wait after Close err = %v, want ErrHandoverAborted", err)
	}
}

func TestHandoverHoldHandleRPCAndFlagOffNoOp(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "off")
	var off HandoverHold
	defer off.Close()

	beginMsg := assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 5, ExpectedNextEpoch: 6, HoldMS: 5000,
	}
	rep, err := off.HandleRPC("assistant", beginMsg, func() bool { return true }, nil, nil, nil)
	if err != nil || rep.OK || rep.Held || off.IsHolding("assistant") {
		t.Fatalf("HandleRPC while off = (%+v, %v), want OK=false Held=false nil", rep, err)
	}

	// Enable flag and verify full begin -> stale reject -> confirm promotion sequence.
	t.Setenv(assistantwire.EnvHotHandover, "on")
	var on HandoverHold
	defer on.Close()

	rep, err = on.HandleRPC("assistant", beginMsg, func() bool { return true }, nil, nil, nil)
	if err != nil || !rep.OK || !rep.Held || !on.IsHolding("assistant") {
		t.Fatalf("HandleRPC begin = (%+v, %v), want OK=true Held=true", rep, err)
	}

	// Stale epoch 4 must be rejected with CodeStaleConnection.
	_, err = on.HandleRPC("assistant", assistantwire.ManagerHandover{Phase: assistantwire.HandoverPhaseConfirmed, Epoch: 4}, nil, nil, nil, nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != CodeStaleConnection {
		t.Fatalf("stale HandleRPC err = %v, want %s", err, CodeStaleConnection)
	}

	var promotedEpoch int64
	var afterRan atomic.Bool
	rep, err = on.HandleRPC("assistant", assistantwire.ManagerHandover{Phase: assistantwire.HandoverPhaseConfirmed, Epoch: 6},
		func() bool { return false },
		func(ep int64) (func(), error) {
			promotedEpoch = ep
			return func() { afterRan.Store(true) }, nil
		},
		nil, nil,
	)
	if err != nil || !rep.OK || rep.Held || promotedEpoch != 6 || !afterRan.Load() {
		t.Fatalf("HandleRPC confirm = (%+v, %v) promoted=%d after=%v", rep, err, promotedEpoch, afterRan.Load())
	}
}

func TestHandoverHoldP06AndP24Regressions(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "on")

	// 1. P0-6: Reject epoch <= 0, probation Begin/Aborted, confirm < expectedNext / <= fromEpoch;
	//    P2-4: Same-epoch Begin idempotency MUST NOT extend original deadline.
	var nowMu sync.Mutex
	fakeNow := time.Unix(1_700_000_000, 0)
	var h HandoverHold
	h.SetNowFunc(func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return fakeNow
	})
	defer h.Close()

	// Epoch <= 0 rejected for all phases.
	for _, phase := range []assistantwire.HandoverPhase{
		assistantwire.HandoverPhaseBegin,
		assistantwire.HandoverPhaseConfirmed,
		assistantwire.HandoverPhaseAborted,
	} {
		_, err := h.HandleRPC("assistant", assistantwire.ManagerHandover{Phase: phase, Epoch: 0}, func() bool { return true }, nil, nil, nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != CodeStaleConnection {
			t.Fatalf("phase=%s epoch=0 err = %v, want %s", phase, err, CodeStaleConnection)
		}
	}

	// Probation connection MUST NOT begin or abort a hold.
	if _, err := h.HandleRPC("assistant", assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 10, ExpectedNextEpoch: 11, HoldMS: 5000,
	}, func() bool { return false }, nil, nil, nil); err == nil {
		t.Fatal("probation Begin unexpectedly succeeded")
	}

	// Valid current Begin at t=0 sets deadline = t + 5s.
	rep, err := h.HandleRPC("assistant", assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 10, ExpectedNextEpoch: 11, HoldMS: 5000,
	}, func() bool { return true }, nil, nil, nil)
	if err != nil || !rep.OK || !rep.Held {
		t.Fatalf("Begin err = %v rep = %+v", err, rep)
	}
	firstDeadline := h.Stats("assistant").Deadline()

	// Advance clock by 3s and re-send same-epoch Begin -> MUST NOT extend deadline!
	nowMu.Lock()
	fakeNow = fakeNow.Add(3 * time.Second)
	nowMu.Unlock()
	rep, err = h.HandleRPC("assistant", assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 10, ExpectedNextEpoch: 11, HoldMS: 5000,
	}, func() bool { return true }, nil, nil, nil)
	if err != nil || !rep.OK || !rep.Held {
		t.Fatalf("duplicate same-epoch Begin err = %v rep = %+v", err, rep)
	}
	if got := h.Stats("assistant").Deadline(); !got.Equal(firstDeadline) {
		t.Fatalf("same-epoch Begin extended deadline from %v to %v", firstDeadline, got)
	}

	// Probation connection MUST NOT abort an active hold.
	if _, err := h.HandleRPC("assistant", assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseAborted, Epoch: 12,
	}, func() bool { return false }, nil, nil, nil); err == nil {
		t.Fatal("probation Aborted unexpectedly succeeded")
	}
	if !h.IsHolding("assistant") {
		t.Fatal("hold was cleared by rejected probation Aborted")
	}

	// Probation confirm with epoch == fromEpoch (10 < expectedNext 11) MUST be rejected.
	if _, err := h.HandleRPC("assistant", assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseConfirmed, Epoch: 10,
	}, func() bool { return false }, nil, nil, nil); err == nil {
		t.Fatal("probation Confirm at epoch=10 (< expectedNext=11) unexpectedly succeeded")
	}

	// ValidateProbationHello enforces > 0, > current, >= existing probation.
	if err := ValidateProbationHello(0, 10, 0); err == nil {
		t.Fatal("ValidateProbationHello(0) succeeded")
	}
	if err := ValidateProbationHello(10, 10, 0); err == nil {
		t.Fatal("ValidateProbationHello(10 <= 10) succeeded")
	}
	if err := ValidateProbationHello(11, 10, 12); err == nil {
		t.Fatal("ValidateProbationHello(11 < existing 12) succeeded")
	}
	if err := ValidateProbationHello(12, 10, 11); err != nil {
		t.Fatalf("ValidateProbationHello(12) err = %v, want nil", err)
	}

	// AbortIfHigherEpoch ignores lower/equal epoch and aborts on strictly higher epoch.
	if h.AbortIfHigherEpoch("assistant", 10) {
		t.Fatal("AbortIfHigherEpoch(10) unexpectedly aborted epoch=10 hold")
	}
	if !h.AbortIfHigherEpoch("assistant", 12) || h.IsHolding("assistant") {
		t.Fatal("AbortIfHigherEpoch(12) did not abort active hold")
	}
	if ok, high := h.CheckWriterEpoch("assistant", 11); ok || high != 12 {
		t.Fatalf("watermark after AbortIfHigherEpoch(12) = (%v, %d), want (false, 12)", ok, high)
	}

	// 2. P2-4: Mid-queue cancel of waiter #1 MUST NOT let waiter #2 leapfrog waiter #0!
	var h2 HandoverHold
	defer h2.Close()
	if err := h2.Begin("assistant", 20, 21, 5*time.Second, nil); err != nil {
		t.Fatalf("h2 Begin: %v", err)
	}
	w0Ready := make(chan func(), 1)
	go func() {
		_, rel, err := h2.WaitTurn(t.Context(), "assistant")
		if err != nil {
			w0Ready <- nil
			return
		}
		w0Ready <- rel
	}()
	waitUntilWaiters := func(want int) {
		deadline := time.Now().Add(2 * time.Second)
		for h2.Stats("assistant").Waiters() < want {
			if time.Now().After(deadline) {
				t.Fatalf("waiters never reached %d", want)
			}
			runtime.Gosched()
		}
	}
	waitUntilWaiters(1)

	ctx1, cancel1 := context.WithCancel(t.Context())
	w1Err := make(chan error, 1)
	go func() {
		_, rel, err := h2.WaitTurn(ctx1, "assistant")
		rel()
		w1Err <- err
	}()
	waitUntilWaiters(2)

	w2Entered := make(chan struct{}, 1)
	w2Err := make(chan error, 1)
	go func() {
		_, rel, err := h2.WaitTurn(t.Context(), "assistant")
		if err == nil {
			w2Entered <- struct{}{}
		}
		rel()
		w2Err <- err
	}()
	waitUntilWaiters(3)

	if err := h2.Confirm("assistant", 21); err != nil {
		t.Fatalf("h2 Confirm: %v", err)
	}
	rel0 := <-w0Ready
	if rel0 == nil {
		t.Fatal("waiter #0 failed")
	}
	// Cancel waiter #1 while waiter #0 STILL holds its turnstile!
	cancel1()
	if err := <-w1Err; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter #1 err = %v, want context.Canceled", err)
	}
	// Waiter #2 MUST still be blocked behind waiter #0 (no leapfrog!).
	select {
	case <-w2Entered:
		t.Fatal("waiter #2 leapfrogged waiter #0 when waiter #1 was canceled!")
	case <-time.After(40 * time.Millisecond):
	}
	// Once waiter #0 releases its turnstile, waiter #2 MUST proceed immediately.
	rel0()
	select {
	case <-w2Entered:
	case <-time.After(2 * time.Second):
		t.Fatal("waiter #2 stalled after waiter #0 released turnstile")
	}
	if err := <-w2Err; err != nil {
		t.Fatalf("waiter #2 err = %v, want nil", err)
	}
}
