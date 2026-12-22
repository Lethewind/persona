package rpc

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSideEffectGateModesAndTransitions(t *testing.T) {
	if got := ParseGateMode(""); !got.IsObserve() || got.String() != "observe" {
		t.Fatalf("empty mode = %v, want observe", got)
	}
	if got := ParseGateMode("ENFORCE"); !got.IsEnforce() || got.String() != "enforce" {
		t.Fatalf("ENFORCE mode = %v, want enforce", got)
	}
	t.Setenv(EnvSideEffectGateMode, "enforce")
	if got := GateModeFromEnv(); !got.IsEnforce() {
		t.Fatalf("env mode = %v, want enforce", got)
	}
	t.Setenv(EnvSideEffectGateMode, "")
	if got := GateModeFromEnv(); !got.IsObserve() {
		t.Fatalf("default env mode = %v, want observe", got)
	}

	// Nil gate is always a safe no-op.
	var nilGate *SideEffectGate
	if err := nilGate.Pass(t.Context()); err != nil {
		t.Fatalf("nil gate Pass = %v", err)
	}
	rel, err := nilGate.Acquire(t.Context(), "p")
	if err != nil {
		t.Fatalf("nil gate Acquire = %v", err)
	}
	rel()
	if err := nilGate.Drain(t.Context()); err != nil {
		t.Fatalf("nil gate Drain = %v", err)
	}
}

func TestSideEffectGateObserveSoftensPassiveFencedOnly(t *testing.T) {
	g := NewSideEffectGateWithMode(GateModeObserve)
	var bypassMu sync.Mutex
	var bypasses []string
	g.SetOnBypass(func(producer, state string) {
		bypassMu.Lock()
		bypasses = append(bypasses, producer+":"+state)
		bypassMu.Unlock()
	})
	var logs atomic.Int32
	g.SetLogf(func(string, ...any) { logs.Add(1) })

	// Open passes normally.
	if err := g.PassOp(t.Context(), "outbox", "op1"); err != nil {
		t.Fatalf("open PassOp = %v", err)
	}
	if g.BypassCount() != 0 {
		t.Fatalf("open BypassCount = %d, want 0", g.BypassCount())
	}

	// Passive Fence in observe mode counts bypass, fires OnBypass, rate-limits log, and passes.
	g.Fence("lease_lost")
	// Fence is terminal: Open cannot reopen it.
	g.Open()
	if !g.Snapshot().State().IsFenced() {
		t.Fatalf("state after Open on Fenced = %v, want fenced", g.Snapshot().State())
	}
	if err := g.PassOp(t.Context(), "devices", "op2"); err != nil {
		t.Fatalf("observe fenced PassOp = %v, want nil", err)
	}
	if err := g.PassOp(t.Context(), "outbox", "op3"); err != nil {
		t.Fatalf("observe fenced PassOp #2 = %v, want nil", err)
	}
	if g.BypassCount() != 2 {
		t.Fatalf("BypassCount = %d, want 2", g.BypassCount())
	}
	if logs.Load() != 1 {
		t.Fatalf("rate-limited log count = %d, want 1", logs.Load())
	}
	bypassMu.Lock()
	got := append([]string(nil), bypasses...)
	bypassMu.Unlock()
	if len(got) != 2 || got[0] != "devices:fenced" || got[1] != "outbox:fenced" {
		t.Fatalf("bypasses = %v, want [devices:fenced outbox:fenced]", got)
	}

	// Enforce mode rejects GateFenced with ErrSideEffectFenced.
	g.SetMode(GateModeEnforce)
	if err := g.PassOp(t.Context(), "outbox", "op4"); !errors.Is(err, ErrSideEffectFenced) {
		t.Fatalf("enforce fenced PassOp = %v, want ErrSideEffectFenced", err)
	}
}

// W5-1 Forward Hook #5: explicit FreezeEnforced / EnterProbationEnforced MUST block
// Pass / PassOp / Acquire even when GateMode is observe, until Open() or ctx.Done().
func TestSideEffectGateEnforcedHoldBlocksEvenInObserveMode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		enter func(*SideEffectGate)
		want  GateState
	}{
		{name: "FreezeEnforced", enter: func(g *SideEffectGate) { g.FreezeEnforced("handover_drain") }, want: GateFrozen},
		{name: "EnterProbationEnforced", enter: func(g *SideEffectGate) { g.EnterProbationEnforced() }, want: GateProbation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewSideEffectGateWithMode(GateModeObserve)
			tc.enter(g)
			snap := g.Snapshot()
			if snap.State() != tc.want || !snap.EnforcedHold() {
				t.Fatalf("snapshot = (%v, enforced=%v), want (%v, true)", snap.State(), snap.EnforcedHold(), tc.want)
			}

			// Must fail with context error when ctx cancels while blocked.
			cctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := g.Pass(cctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled Pass under %s = %v, want context.Canceled", tc.name, err)
			}

			// Blocking Acquire unblocks cleanly once Open() is called.
			started := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				close(started)
				rel, err := g.Acquire(t.Context(), "producer")
				if err == nil {
					rel()
				}
				done <- err
			}()
			<-started
			select {
			case err := <-done:
				t.Fatalf("Acquire passed while %s active: err=%v", tc.name, err)
			default:
			}
			g.Open()
			if err := <-done; err != nil {
				t.Fatalf("Acquire after Open() = %v", err)
			}
			if g.BypassCount() != 0 {
				t.Fatalf("enforced hold must not bypass: BypassCount=%d", g.BypassCount())
			}
		})
	}
}

// W5-1 Forward Hook #5: Acquire + FreezeEnforced + Drain waits for in-flight work.
func TestSideEffectGateAcquireAndDrain(t *testing.T) {
	g := NewSideEffectGateWithMode(GateModeObserve)
	rel1, err := g.Acquire(t.Context(), "p1")
	if err != nil {
		t.Fatalf("Acquire #1: %v", err)
	}
	rel2, err := g.Acquire(t.Context(), "p2")
	if err != nil {
		t.Fatalf("Acquire #2: %v", err)
	}
	if got := g.Snapshot().Inflight(); got != 2 {
		t.Fatalf("inflight = %d, want 2", got)
	}

	g.FreezeEnforced("handover")

	// New Acquire blocks while frozen.
	blockedDone := make(chan error, 1)
	go func() {
		r, err := g.Acquire(t.Context(), "p3")
		if err == nil {
			r()
		}
		blockedDone <- err
	}()

	// Drain blocks until both rel1 and rel2 complete.
	drainDone := make(chan error, 1)
	go func() { drainDone <- g.Drain(t.Context()) }()

	rel1()
	rel1() // idempotent double release
	if got := g.Snapshot().Inflight(); got != 1 {
		t.Fatalf("inflight after double rel1 = %d, want 1", got)
	}
	select {
	case err := <-drainDone:
		t.Fatalf("Drain returned early with inflight=1: %v", err)
	default:
	}

	rel2()
	if err := <-drainDone; err != nil {
		t.Fatalf("Drain after all releases = %v", err)
	}
	if got := g.Snapshot().Inflight(); got != 0 {
		t.Fatalf("inflight after Drain = %d, want 0", got)
	}

	// Open releases the waiter.
	g.Open()
	if err := <-blockedDone; err != nil {
		t.Fatalf("blocked Acquire after Open = %v", err)
	}
}

func TestSideEffectGateBeforePassHook(t *testing.T) {
	g := NewSideEffectGateWithMode(GateModeEnforce)
	boom := errors.New("wake db unreachable")
	var calls atomic.Int32
	g.SetBeforePass(func(ctx context.Context) error {
		if calls.Add(1) == 1 {
			return boom
		}
		return nil
	})
	if err := g.Pass(t.Context()); !errors.Is(err, boom) {
		t.Fatalf("Pass #1 = %v, want %v", err, boom)
	}
	if err := g.Pass(t.Context()); err != nil {
		t.Fatalf("Pass #2 = %v, want nil", err)
	}

	// BeforePass error fails closed directly even in GateModeObserve (preventing polarity
	// inversion when wake reverify rejects a confirmed split-brain), and subsequent calls
	// short-circuit beforePass once GateFenced is terminal.
	obs := NewSideEffectGateWithMode(GateModeObserve)
	obs.SetLogf(func(string, ...any) {})
	var beforeCalls atomic.Int32
	wakeErr := errors.New("writer lease lost")
	obs.SetBeforePass(func(ctx context.Context) error {
		beforeCalls.Add(1)
		obs.Fence("wake_lost")
		return wakeErr
	})
	if err := obs.PassOp(t.Context(), "devices", "send"); !errors.Is(err, wakeErr) {
		t.Fatalf("observe beforePass error = %v, want %v", err, wakeErr)
	}
	if !obs.Snapshot().State().IsFenced() || obs.BypassCount() != 0 || beforeCalls.Load() != 1 {
		t.Fatalf("after beforePass fence: state=%v bypass=%d beforeCalls=%d", obs.Snapshot().State(), obs.BypassCount(), beforeCalls.Load())
	}
	// Terminal GateFenced must NOT re-invoke beforePass on subsequent calls.
	if err := obs.PassOp(t.Context(), "devices", "send2"); err != nil {
		t.Fatalf("passive observe after terminal fence = %v, want nil", err)
	}
	if beforeCalls.Load() != 1 || obs.BypassCount() != 1 {
		t.Fatalf("terminal fence must skip beforePass: beforeCalls=%d bypass=%d", beforeCalls.Load(), obs.BypassCount())
	}

	// Verify rate-limiting resets when clock advances past 1 minute.
	now := time.Now()
	obs.mu.Lock()
	obs.nowFn = func() time.Time { return now }
	obs.lastLogAt = now
	var logCount int
	obs.logf = func(string, ...any) { logCount++ }
	obs.mu.Unlock()
	_ = obs.Pass(t.Context())
	if logCount != 0 {
		t.Fatalf("log should be rate-limited within 1m, got %d", logCount)
	}
	now = now.Add(sideEffectGateLogEvery + time.Second)
	_ = obs.Pass(t.Context())
	if logCount != 1 {
		t.Fatalf("log should fire after 1m, got %d", logCount)
	}
}

func TestSideEffectGateEnforcedHoldPreservedAcrossFenceInObserveMode(t *testing.T) {
	t.Run("FreezeEnforced then Fence rejects waiters and callers", func(t *testing.T) {
		g := NewSideEffectGateWithMode(GateModeObserve)
		g.FreezeEnforced("handover_drain")
		// Passive Freeze must NOT downgrade an active enforcedHold.
		g.Freeze("passive_overlay")

		done := make(chan error, 1)
		go func() {
			rel, err := g.Acquire(t.Context(), "devices")
			if err == nil {
				rel()
			}
			done <- err
		}()
		// Let waiter park on waitCh by checking it hasn't returned.
		select {
		case err := <-done:
			t.Fatalf("Acquire returned before Fence: %v", err)
		default:
		}

		g.Fence("lease_lost_during_handover")
		if err := <-done; !errors.Is(err, ErrSideEffectFenced) {
			t.Fatalf("waiter after FreezeEnforced->Fence = %v, want ErrSideEffectFenced", err)
		}
		if err := g.PassOp(t.Context(), "outbox", "op1"); !errors.Is(err, ErrSideEffectFenced) {
			t.Fatalf("subsequent PassOp after FreezeEnforced->Fence = %v, want ErrSideEffectFenced", err)
		}
		if err := g.TryPassOp("bus.tell", "ev"); !errors.Is(err, ErrSideEffectFenced) {
			t.Fatalf("TryPassOp after FreezeEnforced->Fence = %v, want ErrSideEffectFenced", err)
		}
		if snap := g.Snapshot(); snap.Inflight() != 0 || snap.BypassTotal() != 0 || !snap.EnforcedHold() {
			t.Fatalf("unexpected snapshot: inflight=%d bypass=%d enforced=%v", snap.Inflight(), snap.BypassTotal(), snap.EnforcedHold())
		}
	})

	t.Run("EnterProbationEnforced then Fence rejects in observe mode", func(t *testing.T) {
		g := NewSideEffectGateWithMode(GateModeObserve)
		g.EnterProbationEnforced()
		if err := g.TryPassOp("bus.tell", "ev"); !errors.Is(err, ErrSideEffectProbation) {
			t.Fatalf("TryPassOp during EnterProbationEnforced = %v, want ErrSideEffectProbation", err)
		}
		g.Fence("lease_lost_during_probation")
		if _, err := g.Acquire(t.Context(), "devices"); !errors.Is(err, ErrSideEffectFenced) {
			t.Fatalf("Acquire after EnterProbationEnforced->Fence = %v, want ErrSideEffectFenced", err)
		}
		if snap := g.Snapshot(); snap.Inflight() != 0 || snap.BypassTotal() != 0 {
			t.Fatalf("unexpected inflight=%d bypass=%d", snap.Inflight(), snap.BypassTotal())
		}
	})

	t.Run("Fence then FreezeEnforced upgrades to enforced rejection", func(t *testing.T) {
		g := NewSideEffectGateWithMode(GateModeObserve)
		g.SetLogf(func(string, ...any) {})
		g.Fence("passive_fence")
		if err := g.Pass(t.Context()); err != nil || g.BypassCount() != 1 {
			t.Fatalf("passive Fence in observe mode: err=%v bypass=%d", err, g.BypassCount())
		}
		g.FreezeEnforced("handover_upgrade")
		if err := g.Pass(t.Context()); !errors.Is(err, ErrSideEffectFenced) {
			t.Fatalf("Pass after Fence->FreezeEnforced = %v, want ErrSideEffectFenced", err)
		}
		if g.BypassCount() != 1 || g.Snapshot().Inflight() != 0 {
			t.Fatalf("bypass=%d inflight=%d, want 1/0", g.BypassCount(), g.Snapshot().Inflight())
		}
	})
}

func TestSideEffectGateSetModeObserveWakesPassiveHoldWaiters(t *testing.T) {
	for _, tc := range []struct {
		name  string
		enter func(*SideEffectGate)
	}{
		{name: "Freeze", enter: func(g *SideEffectGate) { g.Freeze("passive_freeze") }},
		{name: "EnterProbation", enter: func(g *SideEffectGate) { g.EnterProbation("passive_probation") }},
		{name: "Revalidate", enter: func(g *SideEffectGate) { g.Revalidate("passive_revalidate") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewSideEffectGateWithMode(GateModeEnforce)
			g.SetLogf(func(string, ...any) {})
			tc.enter(g)
			// Clear the pre-allocated waitCh so observing waitCh != nil proves Acquire
			// already entered admit()'s blocking branch and captured that channel.
			g.mu.Lock()
			g.waitCh = nil
			g.mu.Unlock()

			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				rel, err := g.Acquire(ctx, "devices")
				if err == nil {
					rel()
				}
				done <- err
			}()

			for {
				g.mu.Lock()
				waiting := g.waitCh != nil
				g.mu.Unlock()
				if waiting {
					break
				}
				if ctx.Err() != nil {
					t.Fatalf("Acquire never entered wait path under %s", tc.name)
				}
				runtime.Gosched()
			}
			select {
			case err := <-done:
				t.Fatalf("Acquire returned before SetMode(GateModeObserve): %v", err)
			default:
			}

			g.SetMode(GateModeObserve)

			if err := <-done; err != nil {
				t.Fatalf("Acquire blocked on %s did not unblock after SetMode(GateModeObserve): %v", tc.name, err)
			}
			if g.BypassCount() != 1 {
				t.Fatalf("BypassCount = %d, want 1", g.BypassCount())
			}
		})
	}

	t.Run("enforced hold stays blocked after SetMode(GateModeObserve)", func(t *testing.T) {
		g := NewSideEffectGateWithMode(GateModeEnforce)
		g.SetLogf(func(string, ...any) {})
		g.FreezeEnforced("handover_drain")

		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		if err := g.Pass(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Pass before SetMode = %v, want DeadlineExceeded", err)
		}

		ctx2, cancel2 := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel2()
		done := make(chan error, 1)
		go func() { done <- g.Pass(ctx2) }()
		g.SetMode(GateModeObserve)
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("enforced hold Pass after SetMode(GateModeObserve) = %v, want DeadlineExceeded", err)
		}
		if g.BypassCount() != 0 {
			t.Fatalf("enforced hold must not bypass: BypassCount = %d", g.BypassCount())
		}
	})
}
