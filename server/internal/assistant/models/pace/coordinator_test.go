package pace_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/pace"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start.UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

func zeroRand(int64) int64 { return 0 }

func TestIsolatedTransient429StaysInPacingAndDeduplicates(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	coord := pace.New(clk.Now, zeroRand)
	key := assistantwire.ChannelPaceKey{Channel: "pool:gw-main:claude", Model: "claude-sonnet"}
	turnAt := clk.Now()

	// First isolated 429 with short Retry-After stays in Tier 1 pacing (no shared cooldown).
	st := coord.RecordRateLimit(key, "sess-1", turnAt, 5*time.Second, nil, clk.Now())
	if st.State != assistantwire.ChannelPacePacing {
		t.Fatalf("state = %q, want pacing", st.State)
	}
	if st.Consecutive429 != 1 || st.CooldownTrips != 0 {
		t.Fatalf("unexpected counters after 1st 429: %+v", st)
	}
	if _, cooling := coord.CooldownUntil(key, nil, clk.Now()); cooling {
		t.Fatal("isolated transient 429 must not arm shared cooldown")
	}
	if coord.AllowFailover(key, false, false, nil, clk.Now()) {
		t.Fatal("isolated transient 429 must not allow premature failover")
	}

	// Re-observing the exact same (sessionID, turnAt) from polling must not double-count.
	stDup := coord.RecordRateLimit(key, "sess-1", turnAt, 5*time.Second, nil, clk.Advance(time.Second))
	if stDup.State != assistantwire.ChannelPacePacing || stDup.Consecutive429 != 1 || stDup.CooldownTrips != 0 {
		t.Fatalf("duplicate observation escalated state: %+v", stDup)
	}

	// Peer workers waking while in pacing get staggered gently instead of lockstep bursts.
	clk.Advance(2 * time.Second) // past initial pacing slot
	d1 := coord.Acquire(key, nil, clk.Now())
	d2 := coord.Acquire(key, nil, clk.Now())
	d3 := coord.Acquire(key, nil, clk.Now())
	if d1.Action != assistantwire.ChannelPaceAdmit || d1.State != assistantwire.ChannelPacePacing {
		t.Fatalf("first pacing acquire = %+v, want admit", d1)
	}
	if d2.Action != assistantwire.ChannelPaceDefer || d3.Action != assistantwire.ChannelPaceDefer {
		t.Fatalf("peer pacing acquires = %+v / %+v, want defer", d2, d3)
	}
	if !d3.RetryAt.After(d2.RetryAt) {
		t.Fatalf("expected staggered pacing slots: d2=%v d3=%v", d2.RetryAt, d3.RetryAt)
	}

	// Clean completion returns to normal immediately.
	recovered := coord.RecordSuccess(key, turnAt.Add(10*time.Second), nil, clk.Advance(10*time.Second))
	if recovered.State != assistantwire.ChannelPaceNormal || recovered.Consecutive429 != 0 {
		t.Fatalf("after clean success = %+v, want normal", recovered)
	}
}

func TestLongRetryAfterClampingAndJitter(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	key := assistantwire.ChannelPaceKey{Channel: "pool:gw-main:codex", Model: "gpt-5"}

	// Long Retry-After (e.g. 24h) arms shared cooldown directly and clamps to CooldownMax (300s).
	coordZero := pace.New(clk.Now, zeroRand)
	st := coordZero.RecordRateLimit(key, "s1", clk.Now(), 24*time.Hour, nil, clk.Now())
	if st.State != assistantwire.ChannelPaceCooling || st.CooldownTrips != 1 {
		t.Fatalf("long Retry-After status = %+v, want cooling with 1 trip", st)
	}
	if got := st.CoolingUntil.Sub(clk.Now()); got != 300*time.Second {
		t.Fatalf("clamped cooldown = %v, want 300s", got)
	}

	// Bounded positive jitter spreads delays above base without exceeding CooldownMax.
	key2 := assistantwire.ChannelPaceKey{Channel: "pool:gw-main:claude", Model: "claude-opus"}
	maxRand := func(n int64) int64 {
		if n <= 1 {
			return 0
		}
		return n - 1
	}
	coordJitter := pace.New(clk.Now, maxRand)
	stJ := coordJitter.RecordRateLimit(key2, "s1", clk.Now(), 40*time.Second, nil, clk.Now())
	if stJ.State != assistantwire.ChannelPaceCooling {
		t.Fatalf("state = %q, want cooling", stJ.State)
	}
	// 40s + up to 25% (10s) = 50s.
	if got := stJ.CoolingUntil.Sub(clk.Now()); got != 50*time.Second {
		t.Fatalf("jittered 40s cooldown = %v, want 50s", got)
	}
}

func TestConcurrentWorker429StormSharedCooldownAndHalfOpenProbeRecovery(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	var step atomic.Int64
	seqRand := func(n int64) int64 {
		if n <= 1 {
			return 0
		}
		return step.Add(1) % n
	}
	coord := pace.New(clk.Now, seqRand)
	key := assistantwire.ChannelPaceKey{Channel: "pool:relay-a:claude", Model: "claude-sonnet"}
	otherKey := assistantwire.ChannelPaceKey{Channel: "pool:relay-b:codex", Model: "gpt-5"}

	// Two concurrent workers on the same shared channel hit 429 within burst window -> arms shared cooldown.
	const workers = 16
	coord.RecordRateLimit(key, "w-0", clk.Now(), 0, nil, clk.Now())
	st := coord.RecordRateLimit(key, "w-1", clk.Now(), 0, nil, clk.Advance(500*time.Millisecond))
	if st.State != assistantwire.ChannelPaceCooling || st.CooldownLevel != 1 || st.CooldownTrips != 1 {
		t.Fatalf("expected shared cooling after 2nd 429: %+v", st)
	}
	cooldownUntil := st.CoolingUntil

	// Unrelated channel stays completely normal and unaffected.
	if decOther := coord.Acquire(otherKey, nil, clk.Now()); decOther.Action != assistantwire.ChannelPaceAdmit || decOther.State != assistantwire.ChannelPaceNormal {
		t.Fatalf("unrelated channel affected: %+v", decOther)
	}

	// During active cooldown, all 16 concurrent workers racing Acquire are deferred (0 admitted).
	var wg sync.WaitGroup
	var admittedDuringCool atomic.Int32
	var deferredDuringCool atomic.Int32
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			dec := coord.Acquire(key, nil, clk.Now())
			if dec.Action == assistantwire.ChannelPaceDefer {
				deferredDuringCool.Add(1)
				if dec.RetryAt.Before(cooldownUntil) {
					t.Errorf("worker %d RetryAt %v before cooldownUntil %v", id, dec.RetryAt, cooldownUntil)
				}
			} else {
				admittedDuringCool.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if admittedDuringCool.Load() != 0 || deferredDuringCool.Load() != workers {
		t.Fatalf("during cooldown: admitted=%d deferred=%d, want 0 / %d", admittedDuringCool.Load(), deferredDuringCool.Load(), workers)
	}

	// Advance fake clock to cooldown expiry: all 16 workers race Acquire simultaneously.
	// Exactly ONE worker wins the single half-open probe; all 15 peers are deferred.
	clk.Advance(cooldownUntil.Sub(clk.Now()))
	var probes atomic.Int32
	var busyDefers atomic.Int32
	var probeToken atomic.Uint64
	retryTimes := make([]time.Time, workers)
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			dec := coord.Acquire(key, nil, clk.Now())
			switch dec.Action {
			case assistantwire.ChannelPaceProbe:
				probes.Add(1)
				probeToken.Store(dec.ProbeToken)
			case assistantwire.ChannelPaceDefer:
				busyDefers.Add(1)
				retryTimes[id] = dec.RetryAt
			default:
				t.Errorf("unexpected action during half-open storm: %+v", dec)
			}
		}(i)
	}
	wg.Wait()
	if probes.Load() != 1 || busyDefers.Load() != workers-1 || probeToken.Load() == 0 {
		t.Fatalf("half-open storm: probes=%d defers=%d token=%d, want 1 / %d / >0", probes.Load(), busyDefers.Load(), probeToken.Load(), workers-1)
	}

	// Local delivery failure on probe releases slot immediately; a stale token is ignored.
	coord.ReleaseProbe(key, probeToken.Load()+999) // wrong token: must not release
	if dec := coord.Acquire(key, nil, clk.Now()); dec.Action != assistantwire.ChannelPaceDefer {
		t.Fatalf("wrong token released probe: %+v", dec)
	}
	coord.ReleaseProbe(key, probeToken.Load())
	reprobe := coord.Acquire(key, nil, clk.Now())
	if reprobe.Action != assistantwire.ChannelPaceProbe || reprobe.ProbeToken <= probeToken.Load() {
		t.Fatalf("expected immediate re-probe after release: %+v", reprobe)
	}

	// Probe fails with 429 -> re-arms shared cooldown with escalated level (level 2, trips 2).
	clk.Advance(time.Second)
	escalated := coord.RecordRateLimit(key, "w-probe", clk.Now(), 0, nil, clk.Now())
	if escalated.State != assistantwire.ChannelPaceCooling || escalated.CooldownLevel != 2 || escalated.CooldownTrips != 2 {
		t.Fatalf("failed probe should escalate cooldown: %+v", escalated)
	}
	if escalated.CoolingUntil.Sub(clk.Now()) < 30*time.Second {
		t.Fatalf("level-2 cooldown = %v, want >= 30s", escalated.CoolingUntil.Sub(clk.Now()))
	}
	// Tier 3 invariant: after 2 sustained cooldown trips while cooling, failover is now eligible.
	if !coord.AllowFailover(key, false, false, nil, clk.Now()) {
		t.Fatal("expected AllowFailover=true after 2 sustained cooldown trips")
	}

	// Advance past level-2 cooldown, admit probe, then simulate probe timeout -> new probe allowed.
	clk.Advance(escalated.CoolingUntil.Sub(clk.Now()))
	timedOutProbe := coord.Acquire(key, nil, clk.Now())
	if timedOutProbe.Action != assistantwire.ChannelPaceProbe {
		t.Fatalf("expected probe after level-2 cooldown: %+v", timedOutProbe)
	}
	clk.Advance(90 * time.Second) // default ProbeTimeout
	replacementProbe := coord.Acquire(key, nil, clk.Now())
	if replacementProbe.Action != assistantwire.ChannelPaceProbe || replacementProbe.ProbeToken <= timedOutProbe.ProbeToken {
		t.Fatalf("expected replacement probe after timeout: %+v", replacementProbe)
	}

	// Replacement probe succeeds -> transitions to gradual paced ramp-up (RampRemaining == 2), NOT instant flood!
	clk.Advance(time.Second)
	ramp := coord.RecordSuccess(key, clk.Now(), nil, clk.Now())
	if ramp.State != assistantwire.ChannelPacePacing || ramp.RampRemaining != 2 || ramp.ProbeInFlight {
		t.Fatalf("after probe success = %+v, want pacing with rampRemaining=2", ramp)
	}

	// During ramp-up, concurrent peers are paced one per slot rather than all waking at once.
	r1 := coord.Acquire(key, nil, clk.Now())
	r2 := coord.Acquire(key, nil, clk.Now())
	if r1.Action != assistantwire.ChannelPaceAdmit || r1.Reason != assistantwire.ChannelPaceReasonRampUp {
		t.Fatalf("first ramp-up worker = %+v, want admit ramp_up", r1)
	}
	if r2.Action != assistantwire.ChannelPaceDefer || r2.Reason != assistantwire.ChannelPaceReasonRampUp {
		t.Fatalf("second ramp-up worker = %+v, want defer ramp_up", r2)
	}

	// Two clean ramp-up completions return channel fully to normal and reset cooldownLevel.
	clk.Advance(3 * time.Second)
	sRamp1 := coord.RecordSuccess(key, clk.Now(), nil, clk.Now())
	if sRamp1.State != assistantwire.ChannelPacePacing || sRamp1.RampRemaining != 1 {
		t.Fatalf("after 1st ramp success = %+v, want pacing ramp=1", sRamp1)
	}
	clk.Advance(3 * time.Second)
	sNormal := coord.RecordSuccess(key, clk.Now(), nil, clk.Now())
	if sNormal.State != assistantwire.ChannelPaceNormal || sNormal.CooldownLevel != 0 || sNormal.RampRemaining != 0 {
		t.Fatalf("after 2nd ramp success = %+v, want normal level=0", sNormal)
	}

	// Snapshot reports structured metrics deterministically.
	snap := coord.Snapshot(clk.Now())
	if len(snap) != 1 || snap[0].Key != key || snap[0].CooldownTrips != 2 || snap[0].ProbeCount < 3 || snap[0].DeferredCount < workers {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
}

func TestStaleTurnTombstoneDoesNotRetripCooldown(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	coord := pace.New(clk.Now, zeroRand)
	key := assistantwire.ChannelPaceKey{Channel: "channel:primary", Model: "claude-sonnet"}

	t0 := clk.Now()
	coord.RecordRateLimit(key, "s1", t0, 0, nil, t0)
	coord.RecordRateLimit(key, "s2", t0, 0, nil, clk.Advance(time.Second))

	// Recovery succeeds at t0 + 30s.
	tRecovered := clk.Advance(30 * time.Second)
	coord.RecordSuccess(key, tRecovered, nil, tRecovered)
	coord.RecordSuccess(key, tRecovered.Add(time.Second), nil, clk.Advance(time.Second))
	coord.RecordSuccess(key, tRecovered.Add(2*time.Second), nil, clk.Advance(time.Second))

	// A stale session row whose turnAt <= clearedAt arrives late: must be ignored.
	st := coord.RecordRateLimit(key, "s-stale", t0, 45*time.Second, nil, clk.Advance(time.Second))
	if st.State != assistantwire.ChannelPaceNormal {
		t.Fatalf("stale 429 re-tripped recovered channel: %+v", st)
	}
}

func TestBackwardCompatibleSwitchesAndNoPrematureFailover(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	coord := pace.New(clk.Now, zeroRand)
	key := assistantwire.ChannelPaceKey{Channel: "pool:main:claude", Model: "claude-sonnet"}

	// Disabled policy bypasses recording and always admits.
	disabled := &assistantwire.ChannelPacePolicy{Mode: assistantwire.ChannelPaceModeDisabled}
	st := coord.RecordRateLimit(key, "s1", clk.Now(), 60*time.Second, disabled, clk.Now())
	if st.State != assistantwire.ChannelPaceNormal {
		t.Fatalf("disabled policy recorded state: %+v", st)
	}
	dec := coord.Acquire(key, disabled, clk.Now())
	if dec.Action != assistantwire.ChannelPaceAdmit || dec.Reason != assistantwire.ChannelPaceReasonDisabled {
		t.Fatalf("disabled acquire = %+v, want admit/disabled", dec)
	}

	// Default DispatchPacing=false adds zero delay in normal state across rapid concurrent calls.
	for i := range 5 {
		d := coord.Acquire(key, nil, clk.Now())
		if d.Action != assistantwire.ChannelPaceAdmit {
			t.Fatalf("default normal acquire %d deferred: %+v", i, d)
		}
	}

	// Opt-in DispatchPacing=true paces concurrent burst dispatches in normal state.
	optIn := &assistantwire.ChannelPacePolicy{DispatchPacing: true, PacingIntervalMs: 1500}
	d0 := coord.Acquire(key, optIn, clk.Now())
	d1 := coord.Acquire(key, optIn, clk.Now())
	if d0.Action != assistantwire.ChannelPaceAdmit || d1.Action != assistantwire.ChannelPaceDefer {
		t.Fatalf("opt-in dispatch pacing = %+v / %+v, want admit then defer", d0, d1)
	}
	if d1.RetryAt.Sub(clk.Now()) != 1500*time.Millisecond {
		t.Fatalf("opt-in pacing delay = %v, want 1.5s", d1.RetryAt.Sub(clk.Now()))
	}

	// No premature failover on 1st cooldown trip, allowed on exhausted retries or confirmed hard quota.
	keyFail := assistantwire.ChannelPaceKey{Channel: "pool:fail:claude", Model: "claude-sonnet"}
	coord.RecordRateLimit(keyFail, "w1", clk.Now(), 0, nil, clk.Now())
	coord.RecordRateLimit(keyFail, "w2", clk.Now(), 0, nil, clk.Advance(time.Second))
	if coord.AllowFailover(keyFail, false, false, nil, clk.Now()) {
		t.Fatal("must not fail over on first shared cooldown trip while worker budget remains")
	}
	if !coord.AllowFailover(keyFail, true, false, nil, clk.Now()) {
		t.Fatal("must allow failover once worker retry budget is exhausted")
	}
	if !coord.AllowFailover(keyFail, false, true, nil, clk.Now()) {
		t.Fatal("must allow failover on confirmed hard quota exhaustion")
	}
}

func TestBurstWindowDecayResetsIsolatedPacing(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	coord := pace.New(clk.Now, zeroRand)
	key := assistantwire.ChannelPaceKey{Channel: "launcher:m1/claude", Model: "claude-sonnet"}

	coord.RecordRateLimit(key, "s1", clk.Now(), 0, nil, clk.Now())
	// Advance past default 60s burst window: pacing decays back to normal, and next 429 starts at count 1.
	clk.Advance(61 * time.Second)
	dec := coord.Acquire(key, nil, clk.Now())
	if dec.Action != assistantwire.ChannelPaceAdmit || dec.State != assistantwire.ChannelPaceNormal {
		t.Fatalf("expected burst decay to normal: %+v", dec)
	}
	st := coord.RecordRateLimit(key, "s2", clk.Now(), 0, nil, clk.Now())
	if st.State != assistantwire.ChannelPacePacing || st.Consecutive429 != 1 {
		t.Fatalf("post-decay 429 should be isolated count 1: %+v", st)
	}
}

func TestParallelMultiChannelStressNoRace(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	coord := pace.New(clk.Now, nil)
	var wg sync.WaitGroup
	for ch := range 4 {
		key := assistantwire.ChannelPaceKey{Channel: fmt.Sprintf("pool:gw-%d:claude", ch), Model: "claude-sonnet"}
		for w := range 8 {
			wg.Add(1)
			go func(k assistantwire.ChannelPaceKey, id int) {
				defer wg.Done()
				now := clk.Now()
				coord.RecordRateLimit(k, fmt.Sprintf("s-%d", id), now, time.Duration(id)*time.Second, nil, now)
				dec := coord.Acquire(k, nil, now.Add(20*time.Second))
				if dec.Action == assistantwire.ChannelPaceProbe {
					if id%2 == 0 {
						coord.ReleaseProbe(k, dec.ProbeToken)
					} else {
						coord.RecordSuccess(k, now.Add(21*time.Second), nil, now.Add(21*time.Second))
					}
				}
				_ = coord.AllowFailover(k, false, false, nil, now)
				_ = coord.Status(k, now)
			}(key, w)
		}
	}
	wg.Wait()
	_ = coord.Snapshot(clk.Now())
}

func TestAcquireDeferredWorkersAdmittedAtRetryAt(t *testing.T) {
	t.Run("dispatch_pacing_normal", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
		coord := pace.New(clk.Now, zeroRand)
		key := assistantwire.ChannelPaceKey{Channel: "pool:main:claude", Model: "claude-sonnet"}
		pol := &assistantwire.ChannelPacePolicy{DispatchPacing: true, PacingIntervalMs: 2000}

		d1 := coord.Acquire(key, pol, clk.Now())
		d2 := coord.Acquire(key, pol, clk.Now())
		d3 := coord.Acquire(key, pol, clk.Now())
		if d1.Action != assistantwire.ChannelPaceAdmit {
			t.Fatalf("d1 = %+v, want admit", d1)
		}
		if d2.Action != assistantwire.ChannelPaceDefer || d3.Action != assistantwire.ChannelPaceDefer {
			t.Fatalf("d2/d3 = %+v / %+v, want defer", d2, d3)
		}
		if !d3.RetryAt.After(d2.RetryAt) {
			t.Fatalf("d3.RetryAt (%v) should stagger after d2.RetryAt (%v)", d3.RetryAt, d2.RetryAt)
		}

		// Retrying d2 at its own RetryAt must admit instead of deferring forever.
		r2 := coord.Acquire(key, pol, d2.RetryAt)
		if r2.Action != assistantwire.ChannelPaceAdmit {
			t.Fatalf("retry d2 at %v = %+v, want admit", d2.RetryAt, r2)
		}
		// Retrying d3 at its own RetryAt must also admit.
		r3 := coord.Acquire(key, pol, d3.RetryAt)
		if r3.Action != assistantwire.ChannelPaceAdmit {
			t.Fatalf("retry d3 at %v = %+v, want admit", d3.RetryAt, r3)
		}
	})

	t.Run("pacing_after_isolated_429", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
		coord := pace.New(clk.Now, zeroRand)
		key := assistantwire.ChannelPaceKey{Channel: "pool:main:claude", Model: "claude-sonnet"}
		pol := &assistantwire.ChannelPacePolicy{PacingIntervalMs: 2000}

		coord.RecordRateLimit(key, "s1", clk.Now(), 0, pol, clk.Now())
		d1 := coord.Acquire(key, pol, clk.Now())
		d2 := coord.Acquire(key, pol, clk.Now())
		if d1.Action != assistantwire.ChannelPaceDefer || d2.Action != assistantwire.ChannelPaceDefer {
			t.Fatalf("d1/d2 = %+v / %+v, want defer", d1, d2)
		}
		if !d2.RetryAt.After(d1.RetryAt) {
			t.Fatalf("d2.RetryAt (%v) should stagger after d1.RetryAt (%v)", d2.RetryAt, d1.RetryAt)
		}

		r1 := coord.Acquire(key, pol, d1.RetryAt)
		if r1.Action != assistantwire.ChannelPaceAdmit {
			t.Fatalf("retry d1 at %v = %+v, want admit", d1.RetryAt, r1)
		}
		r2 := coord.Acquire(key, pol, d2.RetryAt)
		if r2.Action != assistantwire.ChannelPaceAdmit {
			t.Fatalf("retry d2 at %v = %+v, want admit", d2.RetryAt, r2)
		}
	})

	t.Run("ramp_up_after_probe_success", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
		coord := pace.New(clk.Now, zeroRand)
		key := assistantwire.ChannelPaceKey{Channel: "pool:main:claude", Model: "claude-sonnet"}
		pol := &assistantwire.ChannelPacePolicy{PacingIntervalMs: 2000, CooldownInitialSeconds: 10}

		coord.RecordRateLimit(key, "s1", clk.Now(), 0, pol, clk.Now())
		coord.RecordRateLimit(key, "s2", clk.Now(), 0, pol, clk.Advance(time.Second))
		clk.Advance(11 * time.Second)
		probe := coord.Acquire(key, pol, clk.Now())
		if probe.Action != assistantwire.ChannelPaceProbe {
			t.Fatalf("probe = %+v, want probe", probe)
		}
		coord.RecordSuccess(key, clk.Now(), pol, clk.Now())

		w1 := coord.Acquire(key, pol, clk.Now())
		w2 := coord.Acquire(key, pol, clk.Now())
		w3 := coord.Acquire(key, pol, clk.Now())
		if w1.Action != assistantwire.ChannelPaceAdmit || w2.Action != assistantwire.ChannelPaceDefer || w3.Action != assistantwire.ChannelPaceDefer {
			t.Fatalf("ramp acquire = %+v / %+v / %+v", w1, w2, w3)
		}
		if !w3.RetryAt.After(w2.RetryAt) {
			t.Fatalf("w3.RetryAt (%v) should stagger after w2.RetryAt (%v)", w3.RetryAt, w2.RetryAt)
		}
		if r2 := coord.Acquire(key, pol, w2.RetryAt); r2.Action != assistantwire.ChannelPaceAdmit {
			t.Fatalf("retry w2 at %v = %+v, want admit", w2.RetryAt, r2)
		}
		if r3 := coord.Acquire(key, pol, w3.RetryAt); r3.Action != assistantwire.ChannelPaceAdmit {
			t.Fatalf("retry w3 at %v = %+v, want admit", w3.RetryAt, r3)
		}
	})

	t.Run("positive_jitter_converges_without_livelock", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
		var seq int64
		jitter := func(n int64) int64 {
			seq++
			if n <= 1 {
				return 0
			}
			return (seq * 137) % n
		}
		coord := pace.New(clk.Now, jitter)
		key := assistantwire.ChannelPaceKey{Channel: "pool:main:claude", Model: "claude-sonnet"}
		pol := &assistantwire.ChannelPacePolicy{DispatchPacing: true, PacingIntervalMs: 2000}

		if d := coord.Acquire(key, pol, clk.Now()); d.Action != assistantwire.ChannelPaceAdmit {
			t.Fatalf("w1 = %+v, want admit", d)
		}
		d2 := coord.Acquire(key, pol, clk.Now())
		if d2.Action != assistantwire.ChannelPaceDefer {
			t.Fatalf("w2 = %+v, want defer", d2)
		}
		// Single deferred worker retrying at its RetryAt must admit on the very first retry even under positive jitter.
		if r2 := coord.Acquire(key, pol, d2.RetryAt); r2.Action != assistantwire.ChannelPaceAdmit {
			t.Fatalf("w2 retry at %v = %+v, want admit", d2.RetryAt, r2)
		}
	})
}

func TestAllowFailoverUsesCurrentIncidentCooldownLevelNotLifetimeTrips(t *testing.T) {
	t.Run("clean recovery resets failover trip threshold for subsequent incidents", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
		coord := pace.New(clk.Now, zeroRand)
		key := assistantwire.ChannelPaceKey{Channel: "pool:main:claude", Model: "claude-sonnet"}
		pol := &assistantwire.ChannelPacePolicy{
			CooldownInitialSeconds: 15,
			RampUpSuccesses:        2,
			FailoverCooldownTrips:  2,
		}

		// Incident 1 escalates through two sustained cooldown trips.
		st1 := coord.RecordRateLimit(key, "s1", clk.Now(), 40*time.Second, pol, clk.Now())
		if st1.CooldownLevel != 1 || st1.CooldownTrips != 1 {
			t.Fatalf("incident 1 trip 1 = %+v", st1)
		}
		if coord.AllowFailover(key, false, false, pol, clk.Now()) {
			t.Fatal("incident 1 trip 1 must not allow failover")
		}
		clk.Advance(41 * time.Second)
		if probe := coord.Acquire(key, pol, clk.Now()); probe.Action != assistantwire.ChannelPaceProbe {
			t.Fatalf("probe = %+v, want probe", probe)
		}
		st2 := coord.RecordRateLimit(key, "s2", clk.Now(), 40*time.Second, pol, clk.Now())
		if st2.CooldownLevel != 2 || st2.CooldownTrips != 2 {
			t.Fatalf("incident 1 trip 2 = %+v", st2)
		}
		if !coord.AllowFailover(key, false, false, pol, clk.Now()) {
			t.Fatal("incident 1 trip 2 must allow failover")
		}

		// Clean probe + ramp-up returns the channel to normal (cooldownLevel=0, CooldownTrips remains 2).
		clk.Advance(41 * time.Second)
		if probe := coord.Acquire(key, pol, clk.Now()); probe.Action != assistantwire.ChannelPaceProbe {
			t.Fatalf("recovery probe = %+v, want probe", probe)
		}
		coord.RecordSuccess(key, clk.Now(), pol, clk.Now())
		coord.RecordSuccess(key, clk.Advance(time.Second), pol, clk.Now())
		recovered := coord.RecordSuccess(key, clk.Advance(time.Second), pol, clk.Now())
		if recovered.State != assistantwire.ChannelPaceNormal || recovered.CooldownLevel != 0 || recovered.CooldownTrips != 2 {
			t.Fatalf("recovered status = %+v, want normal/level=0/trips=2", recovered)
		}

		// Later brand-new Incident 2 starts at cooldownLevel=1: must NOT prematurely allow failover.
		clk.Advance(5 * time.Minute)
		stNew1 := coord.RecordRateLimit(key, "s3", clk.Now(), 40*time.Second, pol, clk.Now())
		if stNew1.State != assistantwire.ChannelPaceCooling || stNew1.CooldownLevel != 1 || stNew1.CooldownTrips != 3 {
			t.Fatalf("incident 2 trip 1 = %+v, want cooling/level=1/trips=3", stNew1)
		}
		if coord.AllowFailover(key, false, false, pol, clk.Now()) {
			t.Fatal("new incident's first cooldown trip after clean recovery must not allow premature failover")
		}

		// Escalating Incident 2 on a failed recovery probe reaches cooldownLevel=2 and allows failover.
		clk.Advance(41 * time.Second)
		if probe := coord.Acquire(key, pol, clk.Now()); probe.Action != assistantwire.ChannelPaceProbe {
			t.Fatalf("incident 2 probe = %+v, want probe", probe)
		}
		stNew2 := coord.RecordRateLimit(key, "s4", clk.Now(), 40*time.Second, pol, clk.Now())
		if stNew2.CooldownLevel != 2 || stNew2.CooldownTrips != 4 {
			t.Fatalf("incident 2 trip 2 = %+v, want level=2/trips=4", stNew2)
		}
		if !coord.AllowFailover(key, false, false, pol, clk.Now()) {
			t.Fatal("incident 2 trip 2 must allow failover")
		}
	})

	t.Run("unrelated single-trip incidents separated past burst window do not trigger failover", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
		coord := pace.New(clk.Now, zeroRand)
		key := assistantwire.ChannelPaceKey{Channel: "pool:main:codex", Model: "gpt-5"}
		pol := &assistantwire.ChannelPacePolicy{
			CooldownInitialSeconds: 15,
			BurstWindowSeconds:     60,
			FailoverCooldownTrips:  2,
		}

		// First single-trip cooldown.
		st1 := coord.RecordRateLimit(key, "s1", clk.Now(), 30*time.Second, pol, clk.Now())
		if st1.CooldownLevel != 1 || st1.CooldownTrips != 1 {
			t.Fatalf("first incident = %+v", st1)
		}
		if coord.AllowFailover(key, false, false, pol, clk.Now()) {
			t.Fatal("first single trip must not allow failover")
		}

		// Advance past both cooldown and burstWindow without probing; RecordRateLimit resets cooldownLevel to 1.
		clk.Advance(2 * time.Minute)
		st2 := coord.RecordRateLimit(key, "s2", clk.Now(), 30*time.Second, pol, clk.Now())
		if st2.CooldownLevel != 1 || st2.CooldownTrips != 2 {
			t.Fatalf("second unrelated incident = %+v, want level=1/trips=2", st2)
		}
		if coord.AllowFailover(key, false, false, pol, clk.Now()) {
			t.Fatal("unrelated single-trip incident past burst window must not allow premature failover")
		}
	})
}
