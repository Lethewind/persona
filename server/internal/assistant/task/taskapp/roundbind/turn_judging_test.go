package roundbind

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestJudgingWaitsForTheLastTurnEnd: Wait returns at once with no turn end handled, and otherwise once the last of
// them, of any task, is done; Stopped says whether Stop was called, and Done is closed by it.
func TestJudgingWaitsForTheLastTurnEnd(t *testing.T) {
	var j Judging
	j.Wait()
	j.Add("a", 1)
	j.Add("b", 1)
	waited := make(chan struct{})
	go func() { j.Wait(); close(waited) }()
	j.Add("a", -1)
	if j.Has("a") || !j.Has("b") {
		t.Fatalf("handled: a=%v b=%v, want b alone", j.Has("a"), j.Has("b"))
	}
	select {
	case <-waited:
		t.Fatal("Wait returned while a turn end of b was still handled")
	default:
	}
	j.Add("b", -1)
	<-waited
	j.Wait()
	if j.Stopped() {
		t.Fatal("stopped before Stop")
	}
	if !j.Enter("c") || !j.Has("c") {
		t.Fatal("Enter before Stop counted nothing")
	}
	done := j.Done()
	select {
	case <-done:
		t.Fatal("Done closed before Stop")
	default:
	}
	if j.Stop(); !j.Stopped() {
		t.Fatal("not stopped after Stop")
	}
	j.Stop() // a second Stop closes nothing twice
	<-done
	var late Judging
	late.Stop()
	<-late.Done() // asked for only after Stop: closed already
	if j.Enter("d") || j.Has("d") {
		t.Fatal("Enter after Stop counted a turn end that Wait could miss")
	}
	waited = make(chan struct{})
	go func() { j.Wait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("Wait returned while the turn end entered before Stop was still handled")
	default:
	}
	j.Add("c", -1)
	<-waited
}

// TestJudgingAfterEndsWithTheStop: After says it waited its time out, and says not at once when its context ended or
// the Judging was stopped, before or during the wait.
func TestJudgingAfterEndsWithTheStop(t *testing.T) {
	var j Judging
	if !j.After(t.Context(), time.Millisecond) {
		t.Fatal("After did not wait its time out")
	}
	ended, end := context.WithCancel(t.Context())
	end()
	if j.After(ended, time.Hour) {
		t.Fatal("After waited past its context's end")
	}
	waited := make(chan bool)
	go func() { waited <- j.After(t.Context(), time.Hour) }()
	j.Stop()
	if <-waited {
		t.Fatal("a wait under way outlasted Stop")
	}
	if j.After(t.Context(), time.Hour) {
		t.Fatal("After waited on a stopped Judging")
	}
}

// TestJudgingStopWakesEveryWait: Stop wakes every wait in After at once (and a second Stop is safe), Wait returns once
// a turn end waiting in After ends, and a short wait racing Stop is race free.
func TestJudgingStopWakesEveryWait(t *testing.T) {
	t.Run("many_concurrent_waiters_wake_at_once_on_stop", func(t *testing.T) {
		var j Judging
		const n = 32
		started := make(chan struct{}, n)
		var trueCount atomic.Int32
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				started <- struct{}{}
				if j.After(t.Context(), time.Hour) {
					trueCount.Add(1)
				}
			}()
		}
		for range n {
			<-started
		}
		j.Stop()
		j.Stop() // idempotent
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		tm := time.NewTimer(2 * time.Second)
		defer tm.Stop()
		select {
		case <-done:
		case <-tm.C:
			t.Fatal("Judging.After waiters did not wake promptly after Stop")
		}
		if got := trueCount.Load(); got != 0 {
			t.Fatalf("Judging.After returned true for %d waiter(s) after Stop", got)
		}
	})

	t.Run("stop_then_wait_unblocks_once_inflight_after_exits", func(t *testing.T) {
		var j Judging
		if !j.Enter("t1") {
			t.Fatal("Enter before Stop failed")
		}
		entered := make(chan struct{})
		go func() {
			defer j.Add("t1", -1)
			close(entered)
			if j.After(t.Context(), time.Hour) {
				t.Error("After returned true after Stop")
			}
		}()
		<-entered
		j.Stop()
		waited := make(chan struct{})
		go func() {
			j.Wait()
			close(waited)
		}()
		tm := time.NewTimer(2 * time.Second)
		defer tm.Stop()
		select {
		case <-waited:
		case <-tm.C:
			t.Fatal("Judging.Wait deadlocked on waiter in Judging.After")
		}
	})

	t.Run("short_expiry_racing_stop_is_race_free", func(t *testing.T) {
		for range 100 {
			var j Judging
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_ = j.After(context.Background(), time.Microsecond)
			}()
			go func() {
				defer wg.Done()
				j.Stop()
			}()
			wg.Wait()
			if !j.Stopped() {
				t.Fatal("expected Stopped() == true")
			}
		}
	})
}

// TestJudgingContextsEndWithTheStop: the contexts Ctx, Detach, Track and Go give out end when Stop is called, before it
// returns, with ErrStopped as their cause; once stopped, Ctx and Detach give ended ones, and Track and Go refuse.
func TestJudgingContextsEndWithTheStop(t *testing.T) {
	var j Judging
	parent, cancelParent := context.WithCancel(t.Context())
	defer cancelParent()
	ctx, release := j.Ctx(parent)
	detached, releaseDetached := j.Detach(parent, time.Hour)
	begun, leave, ok := j.Track(parent, "a")
	if !ok || !j.Has("a") {
		t.Fatal("Track before Stop counted nothing")
	}
	ran := make(chan context.Context, 1)
	block := make(chan struct{})
	if !j.Go(context.WithoutCancel(parent), "b", func(ctx context.Context) { <-block; ran <- ctx }) {
		t.Fatal("Go before Stop ran nothing")
	}
	cancelParent()
	if ctx.Err() == nil || begun.Err() == nil {
		t.Fatal("Ctx and Track do not end with their parent")
	}
	if detached.Err() != nil {
		t.Fatal("Detach ends with its parent")
	}
	j.Stop()
	if !errors.Is(context.Cause(detached), ErrStopped) {
		t.Fatalf("Detach's context after Stop: cause %v, want ErrStopped", context.Cause(detached))
	}
	close(block)
	if got := <-ran; !errors.Is(context.Cause(got), ErrStopped) {
		t.Fatalf("Go's context after Stop: cause %v, want ErrStopped", context.Cause(got))
	}
	release()
	releaseDetached()
	leave()
	if j.Has("a") {
		t.Fatal("leave did not end Track's count")
	}
	j.Wait() // Go's count ends with its run
	late, lateRelease := j.Ctx(t.Context())
	defer lateRelease()
	lateDetached, lateDetachedRelease := j.Detach(t.Context(), time.Hour)
	defer lateDetachedRelease()
	if !errors.Is(context.Cause(late), ErrStopped) || !errors.Is(context.Cause(lateDetached), ErrStopped) {
		t.Fatal("Ctx and Detach after Stop give a context not ended")
	}
	if _, _, ok := j.Track(t.Context(), "c"); ok || j.Has("c") {
		t.Fatal("Track after Stop counted a turn end")
	}
	if j.Go(t.Context(), "c", func(context.Context) { t.Error("Go after Stop ran") }) {
		t.Fatal("Go after Stop said it runs")
	}
}

// TestJudgingContextReleasedIsForgotten: a context released before Stop is no longer held (Stop ends what is left),
// and its end is context.Canceled, not ErrStopped.
func TestJudgingContextReleasedIsForgotten(t *testing.T) {
	var j Judging
	for range 3 {
		ctx, release := j.Ctx(t.Context())
		release()
		if !errors.Is(context.Cause(ctx), context.Canceled) {
			t.Fatalf("released context: cause %v, want context.Canceled", context.Cause(ctx))
		}
	}
	j.mu.Lock()
	held := len(j.ends)
	j.mu.Unlock()
	if held != 0 {
		t.Fatalf("%d released context(s) still held", held)
	}
	j.Stop()
}

// TestJudgingWriteIsTheGateOfTheStop: a write under way when Stop is called is counted (Wait waits for it) and ends
// on its caller's context, the stop does not cut it short; once stopped, Write runs nothing and says ErrStopped,
// whatever context it is given.
func TestJudgingWriteIsTheGateOfTheStop(t *testing.T) {
	var j Judging
	in, finish, out := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		out <- j.Write(context.WithoutCancel(t.Context()), func(ctx context.Context) error {
			close(in)
			<-finish
			return ctx.Err()
		})
	}()
	<-in
	j.Stop()
	waited := make(chan struct{})
	go func() { j.Wait(); close(waited) }()
	j.mu.Lock()
	counted := len(j.n)
	j.mu.Unlock()
	if counted != 1 {
		t.Fatalf("a write under way counted %d times, want once (what Wait waits for)", counted)
	}
	close(finish)
	if err := <-out; err != nil {
		t.Fatalf("the write under way at the stop ended with %v, want it to finish on its own context", err)
	}
	<-waited
	ran := false
	if err := j.Write(context.Background(), func(context.Context) error { ran = true; return nil }); !errors.Is(err, ErrStopped) || ran {
		t.Fatalf("Write after Stop: err %v, ran %v; want ErrStopped and nothing run", err, ran)
	}
}

// TestJudgingGatedStoreWritesThroughTheGate: a store from Gated writes through Write, so its errors are told to
// Observe's f and nothing is written once Stop was called; its reads are the store's, after the stop too.
func TestJudgingGatedStoreWritesThroughTheGate(t *testing.T) {
	var j Judging
	if j.Gated(nil) != nil {
		t.Fatal("Gated(nil) is not nil")
	}
	var told []error
	j.Observe(func(err error) { told = append(told, err) })
	st := &memoryRoundStore{}
	st.fail.Store(1)
	gated := j.Gated(st)
	if err := gated.PutSetting(t.Context(), RoundBasesKey, map[string]int{"a": 1}); err == nil || len(told) != 1 || told[0] != err {
		t.Fatalf("a failed write: err %v, told %v; want the error, told once", err, told)
	}
	if err := gated.PutSetting(t.Context(), RoundBasesKey, map[string]int{"a": 2}); err != nil {
		t.Fatalf("a write: %v", err)
	}
	j.Stop()
	if err := gated.PutSetting(t.Context(), RoundBasesKey, map[string]int{"a": 3}); !errors.Is(err, ErrStopped) || st.puts.Load() != 2 {
		t.Fatalf("a write after Stop: err %v, writes %d; want ErrStopped and none written", err, st.puts.Load())
	}
	var got map[string]int
	if ok, err := gated.Setting(t.Context(), RoundBasesKey, &got); !ok || err != nil || got["a"] != 2 {
		t.Fatalf("a read after Stop: %v %v %v; want the last write", got, ok, err)
	}
	if len(told) != 1 {
		t.Fatalf("told %v; want only the failed write's error (ErrStopped is no write's)", told)
	}
}

// TestRecoverGateWaitAdmitsNoneUntilItEnds: a Wait without a Stop (the end of a run) admits no recovery until those
// admitted before it are done, and admits them again after it; after Stop, none is admitted again.
func TestRecoverGateWaitAdmitsNoneUntilItEnds(t *testing.T) {
	var g RecoverGate
	if !g.Enter() {
		t.Fatal("Enter refused before any Wait or Stop")
	}
	waited := make(chan struct{})
	go func() { g.Wait(); close(waited) }()
	for {
		g.mu.Lock()
		waiting := g.waiting
		g.mu.Unlock()
		if waiting > 0 {
			break
		}
	}
	if g.Enter() {
		t.Fatal("Enter admitted a recovery while a Wait waits")
	}
	g.Done()
	<-waited
	if !g.Enter() {
		t.Fatal("Enter refused after the Wait ended, with no Stop")
	}
	g.Done()
	g.Stop()
	g.Wait()
	if g.Enter() {
		t.Fatal("Enter admitted a recovery after Stop")
	}
}

// TestJudgingBindEndsContextsWithFence proves that a transient fence lapse ends only outbound send contexts
// (BindSend / Fence) while leaving supervision contexts (Ctx / Detach / TrackTimeout) alive so work defers and
// resumes once the fence renews; Stop ends everything.
func TestJudgingBindEndsContextsWithFence(t *testing.T) {
	fenceErr := errors.New("writer lease lost")
	var fenceMu sync.Mutex
	fenceCtx, endFence := context.WithCancelCause(t.Context())
	var j Judging
	j.Bind(func(ctx context.Context) (context.Context, func()) {
		fenceMu.Lock()
		fc := fenceCtx
		fenceMu.Unlock()
		b, cancel := context.WithCancelCause(ctx)
		if err := context.Cause(fc); err != nil {
			cancel(err)
			return b, func() {}
		}
		stop := context.AfterFunc(fc, func() { cancel(context.Cause(fc)) })
		return b, func() { stop(); cancel(context.Canceled) }
	})
	if _, rel, fenced := BindSend(t.Context()); fenced {
		rel()
		t.Fatal("BindSend fenced a non-Judging context")
	}
	c1, rel1 := j.Ctx(t.Context())
	defer rel1()
	c2, rel2 := j.Detach(t.Context(), time.Hour)
	defer rel2()
	c3, leave3, ok := j.TrackTimeout(t.Context(), "a", time.Hour)
	if !ok {
		t.Fatal("TrackTimeout refused while fence held")
	}
	defer leave3()
	s1, uns1, f1 := BindSend(c1)
	defer uns1()
	s2, uns2, f2 := BindSend(c2)
	defer uns2()
	s3, uns3, f3 := BindSend(c3)
	defer uns3()
	if !f1 || !f2 || !f3 {
		t.Fatalf("BindSend did not fence Judging contexts: %v %v %v", f1, f2, f3)
	}
	endFence(fenceErr)
	for name, c := range map[string]context.Context{"BindSend(Ctx)": s1, "BindSend(Detach)": s2, "BindSend(TrackTimeout)": s3} {
		<-c.Done()
		if !errors.Is(context.Cause(c), fenceErr) {
			t.Fatalf("%s cause = %v, want %v", name, context.Cause(c), fenceErr)
		}
	}
	for name, c := range map[string]context.Context{"Ctx": c1, "Detach": c2, "TrackTimeout": c3} {
		if c.Err() != nil {
			t.Fatalf("supervision %s ended on transient fence lapse: %v", name, context.Cause(c))
		}
	}
	if lapsed, unl, fenced := BindSend(c1); !fenced || !errors.Is(context.Cause(lapsed), fenceErr) {
		unl()
		t.Fatalf("BindSend during lapse: fenced=%v cause=%v, want %v", fenced, context.Cause(lapsed), fenceErr)
	} else {
		unl()
	}
	// DoSend refused before fn runs wraps both ErrSendNotStarted and the fence cause.
	if _, err := DoSend(c1, func(context.Context) (int, error) {
		t.Fatal("DoSend ran fn while fence was lapsed")
		return 0, nil
	}); !errors.Is(err, ErrSendNotStarted) || !errors.Is(err, fenceErr) {
		t.Fatalf("DoSend during lapse: err=%v, want ErrSendNotStarted + %v", err, fenceErr)
	}
	fenceMu.Lock()
	var endRenewed context.CancelCauseFunc
	fenceCtx, endRenewed = context.WithCancelCause(t.Context())
	fenceMu.Unlock()
	defer endRenewed(nil)
	if renewed, unr, fenced := BindSend(c1); !fenced || renewed.Err() != nil {
		unr()
		t.Fatalf("BindSend after renewal: fenced=%v err=%v", fenced, renewed.Err())
	} else {
		unr()
	}
	// DoSend cancelled mid-send surfaces the fence cause WITHOUT ErrSendNotStarted (fn already ran).
	midStarted := make(chan struct{})
	midErrCh := make(chan error, 1)
	go func() {
		_, err := DoSend(c1, func(fctx context.Context) (int, error) {
			close(midStarted)
			<-fctx.Done()
			return 0, fctx.Err()
		})
		midErrCh <- err
	}()
	<-midStarted
	endRenewed(fenceErr)
	if err := <-midErrCh; !errors.Is(err, fenceErr) || errors.Is(err, ErrSendNotStarted) {
		t.Fatalf("DoSend cancelled mid-send: err=%v, want %v without ErrSendNotStarted", err, fenceErr)
	}
	j.Stop()
	<-c1.Done()
	if !errors.Is(context.Cause(c1), ErrStopped) {
		t.Fatalf("Ctx after Stop: cause=%v, want ErrStopped", context.Cause(c1))
	}
	if afterStop, unas, fenced := BindSend(c1); !fenced || !errors.Is(context.Cause(afterStop), ErrStopped) {
		unas()
		t.Fatalf("BindSend after Stop: fenced=%v cause=%v, want ErrStopped", fenced, context.Cause(afterStop))
	} else {
		unas()
	}
	if _, _, ok := j.TrackTimeout(t.Context(), "b", time.Hour); ok {
		t.Fatal("TrackTimeout admitted work after Stop")
	}
	ran := false
	j.RunTimeout(t.Context(), "c", time.Hour, func(context.Context) { ran = true })
	if ran {
		t.Fatal("RunTimeout ran after Stop")
	}
}
