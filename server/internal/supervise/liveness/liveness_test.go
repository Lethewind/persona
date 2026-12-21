package liveness_test

import (
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/supervise/liveness"
)

type fakeClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newFakeClock() *fakeClock {
	return &fakeClock{
		wall: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC),
		mono: time.Second,
	}
}

func (c *fakeClock) now() liveness.ClockSample {
	c.mu.Lock()
	defer c.mu.Unlock()
	return liveness.NewClockSample(c.wall, c.mono)
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wall = c.wall.Add(d)
	c.mono += d
}

func (c *fakeClock) advanceSplit(wallDelta, monoDelta time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wall = c.wall.Add(wallDelta)
	c.mono += monoDelta
}

func TestParseModeDefaultsToObserve(t *testing.T) {
	for _, raw := range []string{"", "observe", "OBSERVE", "unknown", "shadow", "1", "true"} {
		if got := liveness.ParseMode(raw); got != liveness.ModeObserve {
			t.Fatalf("ParseMode(%q) = %v, want observe", raw, got)
		}
	}
	for _, raw := range []string{"enforce", "ENFORCE", "  Enforce  "} {
		if got := liveness.ParseMode(raw); got != liveness.ModeEnforce {
			t.Fatalf("ParseMode(%q) = %v, want enforce", raw, got)
		}
	}
}

func TestStrikeCounter(t *testing.T) {
	var sc liveness.StrikeCounter
	if sc.Count() != 0 {
		t.Fatalf("initial count = %d, want 0", sc.Count())
	}
	if n, tripped := sc.RecordFailure(3); n != 1 || tripped {
		t.Fatalf("strike 1 = (%d, %v), want (1, false)", n, tripped)
	}
	if n, tripped := sc.RecordFailure(3); n != 2 || tripped {
		t.Fatalf("strike 2 = (%d, %v), want (2, false)", n, tripped)
	}
	if n, tripped := sc.RecordFailure(3); n != 3 || !tripped {
		t.Fatalf("strike 3 = (%d, %v), want (3, true)", n, tripped)
	}
	sc.Reset()
	if sc.Count() != 0 {
		t.Fatalf("after Reset count = %d, want 0", sc.Count())
	}
}

func TestRestartTrackerOOMAndCrashBreakers(t *testing.T) {
	cfg := liveness.DefaultRestartConfig().
		WithBackoff(2*time.Second, 8*time.Second, time.Minute).
		WithOOMBackoff(30*time.Second, 2*time.Minute).
		WithCrashWindow(10*time.Minute).
		WithBreakers(3, 3)

	var rt liveness.RestartTracker
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	// Suspected OOM never resets backoff even when process ran >= RanAWhile.
	d1 := rt.RecordExit(t0, 5*time.Minute, true, "SIGKILL", cfg)
	if d1.Paused() || !d1.SuspectedOOM() || d1.OOMKills() != 1 || d1.Again() != 30*time.Second {
		t.Fatalf("oom #1 = %+v", d1)
	}
	d2 := rt.RecordExit(t0.Add(2*time.Minute), 5*time.Minute, true, "SIGKILL", cfg)
	if d2.Paused() || d2.OOMKills() != 2 || d2.Again() != time.Minute {
		t.Fatalf("oom #2 = %+v", d2)
	}
	d3 := rt.RecordExit(t0.Add(4*time.Minute), 5*time.Minute, true, "SIGKILL", cfg)
	if !d3.Paused() || !d3.SuspectedOOM() || d3.OOMKills() != 3 || d3.Signal() != "SIGKILL" {
		t.Fatalf("oom #3 should trip breaker, got %+v", d3)
	}

	// Manual reset clears histories and backoff.
	rt.Reset()
	cReset := rt.RecordExit(t0, 5*time.Minute, true, "SIGKILL", cfg)
	if cReset.Paused() || cReset.OOMKills() != 1 || cReset.RecentCrashes() != 0 {
		t.Fatalf("after Reset first oom = %+v", cReset)
	}
	rt.Reset()

	// Rapid non-OOM crashes back off exponentially and trip crash breaker.
	c1 := rt.RecordExit(t0, 10*time.Second, false, "", cfg)
	if c1.Paused() || c1.Again() != 2*time.Second || c1.RecentCrashes() != 1 {
		t.Fatalf("crash #1 = %+v", c1)
	}
	c2 := rt.RecordExit(t0.Add(time.Minute), 10*time.Second, false, "", cfg)
	if c2.Paused() || c2.Again() != 4*time.Second || c2.RecentCrashes() != 2 {
		t.Fatalf("crash #2 = %+v", c2)
	}
	// A healthy run (>= RanAWhile) resets wait backoff without counting as a rapid crash.
	cHealthy := rt.RecordExit(t0.Add(2*time.Minute), 2*time.Minute, false, "", cfg)
	if cHealthy.Paused() || cHealthy.Again() != 2*time.Second || cHealthy.RecentCrashes() != 2 {
		t.Fatalf("healthy exit = %+v", cHealthy)
	}
	// Third rapid crash within window trips crash breaker.
	c3 := rt.RecordExit(t0.Add(3*time.Minute), 5*time.Second, false, "SIGSEGV", cfg)
	if !c3.Paused() || c3.SuspectedOOM() || c3.RecentCrashes() != 3 || c3.Signal() != "SIGSEGV" {
		t.Fatalf("crash #3 should trip breaker, got %+v", c3)
	}

	// Sliding window pruning forgets exits older than crashWindow.
	rt.ResetWait()
	cAfterWindow := rt.RecordExit(t0.Add(20*time.Minute), 5*time.Second, false, "", cfg)
	if cAfterWindow.Paused() || cAfterWindow.RecentCrashes() != 1 || cAfterWindow.Again() != 2*time.Second {
		t.Fatalf("after window pruning = %+v", cAfterWindow)
	}
}

func TestMonitorObserveModeNeverQuarantinesAndTracksFalseAlive(t *testing.T) {
	clk := newFakeClock()
	m := liveness.NewMonitor(liveness.DefaultMonitorConfig().
		WithMode(liveness.ModeObserve).
		WithThreshold(3).
		WithExpectedMax(20 * time.Second).
		WithSleepGapThreshold(10 * time.Second).
		WithClock(clk.now))

	clk.advance(20 * time.Second)
	tr1 := m.RecordFailure()
	if tr1.To() != liveness.StateSuspect || tr1.ActionQuarantine() || tr1.WouldQuarantine() || m.Quarantined() {
		t.Fatalf("strike 1 = %+v, quarantined=%v", tr1, m.Quarantined())
	}

	clk.advance(20 * time.Second)
	tr2 := m.RecordFailure()
	if tr2.To() != liveness.StateSuspect || tr2.ActionQuarantine() || tr2.WouldQuarantine() {
		t.Fatalf("strike 2 = %+v", tr2)
	}

	clk.advance(20 * time.Second)
	tr3 := m.RecordFailure()
	if tr3.To() != liveness.StateSuspect || tr3.ActionQuarantine() || !tr3.WouldQuarantine() || m.Quarantined() {
		t.Fatalf("strike 3 = %+v, quarantined=%v", tr3, m.Quarantined())
	}

	// Continued wedge stays suspect without double-counting wouldQuarantineCount.
	clk.advance(20 * time.Second)
	tr4 := m.RecordFailure()
	if tr4.To() != liveness.StateSuspect || tr4.ActionQuarantine() || tr4.WouldQuarantine() {
		t.Fatalf("strike 4 = %+v", tr4)
	}
	snap := m.Snapshot()
	if snap.WouldQuarantineCount() != 1 || snap.QuarantineCount() != 0 || snap.FalseAliveDuration() != 60*time.Second {
		t.Fatalf("snapshot during wedge = %+v", snap)
	}

	// Recovery clears suspect and records exact false-alive duration (first failure -> recovery).
	clk.advance(15 * time.Second)
	trRec := m.RecordSuccess()
	if trRec.To() != liveness.StateHealthy || !trRec.Recovered() || trRec.FalseAliveDuration() != 75*time.Second {
		t.Fatalf("recovery = %+v", trRec)
	}
	snap = m.Snapshot()
	if snap.State() != liveness.StateHealthy || snap.TotalFalseAliveDuration() != 75*time.Second || snap.LastStallDuration() != 75*time.Second {
		t.Fatalf("snapshot after recovery = %+v", snap)
	}
}

func TestMonitorEnforceModeQuarantineAndRecovery(t *testing.T) {
	clk := newFakeClock()
	m := liveness.NewMonitor(liveness.DefaultMonitorConfig().
		WithMode(liveness.ModeEnforce).
		WithThreshold(3).
		WithRecoverSuccesses(2).
		WithExpectedMax(20 * time.Second).
		WithClock(clk.now))

	for i := 1; i <= 2; i++ {
		clk.advance(20 * time.Second)
		tr := m.RecordFailure()
		if tr.To() != liveness.StateSuspect || tr.ActionQuarantine() || m.Quarantined() {
			t.Fatalf("strike %d = %+v", i, tr)
		}
	}
	clk.advance(20 * time.Second)
	tr3 := m.RecordFailure()
	if tr3.To() != liveness.StateQuarantined || !tr3.ActionQuarantine() || !m.Quarantined() {
		t.Fatalf("strike 3 = %+v, quarantined=%v", tr3, m.Quarantined())
	}

	// Additional failure while already quarantined must not re-fire ActionQuarantine.
	clk.advance(20 * time.Second)
	tr4 := m.RecordFailure()
	if tr4.To() != liveness.StateQuarantined || tr4.ActionQuarantine() {
		t.Fatalf("strike 4 = %+v", tr4)
	}

	// First success enters Recovering; second restores Healthy.
	clk.advance(15 * time.Second)
	trRec1 := m.RecordSuccess()
	if trRec1.To() != liveness.StateRecovering || trRec1.Recovered() || m.Quarantined() {
		t.Fatalf("recover 1 = %+v", trRec1)
	}
	// A failure during Recovering re-quarantines immediately.
	clk.advance(20 * time.Second)
	trRelapse := m.RecordFailure()
	if trRelapse.To() != liveness.StateQuarantined || !trRelapse.ActionQuarantine() || !m.Quarantined() {
		t.Fatalf("relapse = %+v", trRelapse)
	}

	// Two consecutive successes complete recovery.
	clk.advance(15 * time.Second)
	if tr := m.RecordSuccess(); tr.To() != liveness.StateRecovering {
		t.Fatalf("recover step 1 = %+v", tr)
	}
	clk.advance(15 * time.Second)
	trHealthy := m.RecordSuccess()
	if trHealthy.To() != liveness.StateHealthy || !trHealthy.Recovered() || m.Quarantined() {
		t.Fatalf("recover step 2 = %+v", trHealthy)
	}
}

func TestMonitorSleepGapImmunityAndWakeGrace(t *testing.T) {
	t.Run("macOS 8h lid sleep wall jump forgives and enters wake grace", func(t *testing.T) {
		clk := newFakeClock()
		m := liveness.NewMonitor(liveness.DefaultMonitorConfig().
			WithMode(liveness.ModeEnforce).
			WithThreshold(2).
			WithExpectedMax(20 * time.Second).
			WithSleepGapThreshold(10 * time.Second).
			WithWakeGrace(30 * time.Second).
			WithClock(clk.now))

		// One pre-sleep strike puts monitor into Suspect.
		clk.advance(20 * time.Second)
		if tr := m.RecordFailure(); tr.To() != liveness.StateSuspect {
			t.Fatalf("pre-sleep strike = %+v", tr)
		}

		// 8h laptop sleep: wall jumps 8h while macOS monotonic pauses (only +15s).
		clk.advanceSplit(8*time.Hour, 15*time.Second)
		trWake := m.RecordFailure()
		if !trWake.SleepGap() || !trWake.InWakeGrace() || trWake.ActionQuarantine() || trWake.To() != liveness.StateHealthy {
			t.Fatalf("wake probe should be forgiven and clear suspect: %+v", trWake)
		}
		if m.Quarantined() || m.Snapshot().Strikes() != 0 {
			t.Fatalf("expected 0 strikes after sleep gap, got %+v", m.Snapshot())
		}

		// Failure inside 30s wake grace is also forgiven.
		clk.advance(15 * time.Second)
		trGrace := m.RecordFailure()
		if !trGrace.InWakeGrace() || trGrace.ActionQuarantine() || m.Snapshot().Strikes() != 0 {
			t.Fatalf("failure inside wake grace should be forgiven: %+v", trGrace)
		}

		// Any successful probe clears wake grace immediately.
		clk.advance(5 * time.Second)
		trOK := m.RecordSuccess()
		if trOK.To() != liveness.StateHealthy || m.Snapshot().InWakeGrace() {
			t.Fatalf("success should clear wake grace immediately: tr=%+v snap=%+v", trOK, m.Snapshot())
		}

		// Real failures after grace cleared count normally and enforce quarantine.
		clk.advance(20 * time.Second)
		m.RecordFailure()
		clk.advance(20 * time.Second)
		trQ := m.RecordFailure()
		if !trQ.ActionQuarantine() || !m.Quarantined() {
			t.Fatalf("real post-wake stall should quarantine: %+v", trQ)
		}
	})

	t.Run("SIGSTOP or VM pause monotonic overrun forgives", func(t *testing.T) {
		clk := newFakeClock()
		m := liveness.NewMonitor(liveness.DefaultMonitorConfig().
			WithMode(liveness.ModeEnforce).
			WithThreshold(1).
			WithExpectedMax(20 * time.Second).
			WithSleepGapThreshold(10 * time.Second).
			WithWakeGrace(30 * time.Second).
			WithClock(clk.now))

		// Both wall and mono advance 90s (>= expectedMax 20s + threshold 10s).
		clk.advance(90 * time.Second)
		tr := m.RecordFailure()
		if !tr.SleepGap() || tr.ActionQuarantine() || m.Quarantined() {
			t.Fatalf("SIGSTOP/VM pause must be forgiven: %+v", tr)
		}
	})

	t.Run("backward NTP clock jump forgives", func(t *testing.T) {
		prev := liveness.NewClockSample(time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC), 10*time.Second)
		curr := liveness.NewClockSample(time.Date(2026, 12, 19, 9, 59, 40, 0, time.UTC), 25*time.Second)
		if !liveness.DetectSleepGap(prev, curr, 20*time.Second, 10*time.Second) {
			t.Fatal("backward wall-clock jump must trigger DetectSleepGap")
		}
	})

	t.Run("NewClockSample strips monotonic clock from time.Now wall input", func(t *testing.T) {
		base := time.Now()
		prev := liveness.NewClockSample(base, 0)
		// Wall jumps +1h while mono advances only 1s: stripping monotonic preserves pure wall delta.
		curr := liveness.NewClockSample(base.Add(time.Hour), time.Second)
		if !liveness.DetectSleepGap(prev, curr, 20*time.Second, 10*time.Second) {
			t.Fatal("wall jump with time.Now() input must be detected")
		}
	})

	t.Run("SIGSTOP during probe call caught via RecordFailureSince", func(t *testing.T) {
		clk := newFakeClock()
		m := liveness.NewMonitor(liveness.DefaultMonitorConfig().
			WithMode(liveness.ModeEnforce).
			WithThreshold(1).
			WithExpectedMax(20 * time.Second).
			WithSleepGapThreshold(10 * time.Second).
			WithWakeGrace(30 * time.Second).
			WithClock(clk.now))

		// Tick at +10s, then SIGSTOP pauses 16s during the 5s probe call: total delta 26s < 30s,
		// but probe-span delta 16s >= timeout(5s) + threshold(10s) = 15s -> forgiven as sleep gap!
		clk.advance(10 * time.Second)
		before := m.Now()
		clk.advance(16 * time.Second)
		tr := m.RecordFailureSince(before, 5*time.Second)
		if !tr.SleepGap() || !tr.InWakeGrace() || tr.ActionQuarantine() || m.Quarantined() {
			t.Fatalf("SIGSTOP during probe call must be forgiven: %+v", tr)
		}
	})

	t.Run("sleep during RecordSkipped arms wakeGrace", func(t *testing.T) {
		clk := newFakeClock()
		m := liveness.NewMonitor(liveness.DefaultMonitorConfig().
			WithMode(liveness.ModeEnforce).
			WithThreshold(1).
			WithExpectedMax(20 * time.Second).
			WithSleepGapThreshold(10 * time.Second).
			WithWakeGrace(30 * time.Second).
			WithClock(clk.now))

		clk.advanceSplit(8*time.Hour, 15*time.Second)
		m.RecordSkipped()
		if !m.Snapshot().InWakeGrace() || m.Snapshot().SleepGapCount() != 1 {
			t.Fatalf("RecordSkipped during sleep must arm wakeGrace: %+v", m.Snapshot())
		}
		clk.advance(15 * time.Second)
		tr := m.RecordFailure()
		if !tr.InWakeGrace() || m.Quarantined() {
			t.Fatalf("failure in post-skip wakeGrace must be forgiven: %+v", tr)
		}
	})

	t.Run("recovery after VM pause excludes pause duration from falseAliveDuration", func(t *testing.T) {
		clk := newFakeClock()
		m := liveness.NewMonitor(liveness.DefaultMonitorConfig().
			WithMode(liveness.ModeObserve).
			WithThreshold(2).
			WithExpectedMax(20 * time.Second).
			WithSleepGapThreshold(10 * time.Second).
			WithClock(clk.now))

		clk.advance(15 * time.Second)
		m.RecordFailure() // stallStart = 16s
		clk.advance(15 * time.Second)
		m.RecordFailure() // prevSample = 31s, wouldQuarantined = true (stall = 15s)

		// VM pauses 2 hours, then probe succeeds immediately on wake.
		clk.advance(2 * time.Hour)
		tr := m.RecordSuccess()
		if !tr.SleepGap() || !tr.Recovered() || tr.FalseAliveDuration() != 15*time.Second || tr.StallDuration() != 15*time.Second {
			t.Fatalf("recovery after VM pause must cap stall at pre-pause sample (15s), got %+v", tr)
		}
	})
}

func TestMonitorLongInferenceResponsiveStaysHealthyAndConcurrentRace(t *testing.T) {
	clk := newFakeClock()
	m := liveness.NewMonitor(liveness.DefaultMonitorConfig().
		WithMode(liveness.ModeEnforce).
		WithThreshold(3).
		WithClock(clk.now))

	// Simulate 40 minutes of healthy probes during a long LLM inference turn.
	for range 160 {
		clk.advance(15 * time.Second)
		tr := m.RecordSuccess()
		if tr.To() != liveness.StateHealthy || tr.ActionQuarantine() || m.Quarantined() {
			t.Fatalf("long inference responsive probe failed: %+v", tr)
		}
	}

	// Concurrent readers and writers under -race.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				_ = m.State()
				_ = m.Quarantined()
				_ = m.Snapshot()
			}
		}()
	}
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				m.RecordSkipped()
				m.RecordSuccess()
			}
		}()
	}
	wg.Wait()
}
