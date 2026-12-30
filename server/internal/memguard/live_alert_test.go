package memguard

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncLogs struct {
	mu    sync.Mutex
	lines []string
}

func (l *syncLogs) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *syncLogs) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.lines))
	copy(out, l.lines)
	return out
}

func TestLiveHeapPolicyFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name           string
		env            env
		wantEnabled    bool
		wantAlertPct   int
		wantRecoverPct int
		wantSamples    int
		wantIgnored    bool
	}{
		{"defaults", env{}, true, 80, 70, 3, false},
		{"zero percent disables", env{EnvLiveHeapAlertPercent: "0"}, false, 0, 0, 0, false},
		{"custom percent and samples", env{EnvLiveHeapAlertPercent: "75", EnvLiveHeapAlertSamples: "5"}, true, 75, 65, 5, false},
		{"small percent keeps positive recover threshold", env{EnvLiveHeapAlertPercent: "8"}, true, 8, 7, 3, false},
		{"one percent recovers below one percent", env{EnvLiveHeapAlertPercent: "1"}, true, 1, 1, 3, false},
		{"invalid percent is ignored", env{EnvLiveHeapAlertPercent: "100"}, true, 80, 70, 3, true},
		{"zero samples is ignored", env{EnvLiveHeapAlertSamples: "0"}, true, 80, 70, 3, true},
		{"oversized samples is ignored", env{EnvLiveHeapAlertSamples: "61"}, true, 80, 70, 3, true},
		{"non-numeric samples is ignored", env{EnvLiveHeapAlertSamples: "abc"}, true, 80, 70, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var l logs
			got, _ := liveHeapPolicyFromEnv(tc.env.lookup, l.logf)
			if got.enabled() != tc.wantEnabled ||
				got.alertPercent != tc.wantAlertPct ||
				got.recoverPercent != tc.wantRecoverPct ||
				got.alertSamples != tc.wantSamples {
				t.Fatalf("got %+v, want enabled=%v alert=%d recover=%d samples=%d",
					got, tc.wantEnabled, tc.wantAlertPct, tc.wantRecoverPct, tc.wantSamples)
			}
			ignored := len(l) == 1 && strings.Contains(l[0], "ignoring")
			if ignored != tc.wantIgnored {
				t.Fatalf("logs %q, want ignored=%v", l, tc.wantIgnored)
			}
		})
	}
}

func TestAtOrAbovePercentOverflowSafe(t *testing.T) {
	const limit = uint64(1000 * mib)
	for _, tc := range []struct {
		name  string
		value uint64
		limit uint64
		pct   int
		want  bool
	}{
		{"exact 80 percent", 800 * mib, limit, 80, true},
		{"one byte below 80 percent", 800*mib - 1, limit, 80, false},
		{"above 80 percent", 850 * mib, limit, 80, true},
		{"zero limit returns false", 800 * mib, 0, 80, false},
		{"zero pct returns false", 800 * mib, limit, 0, false},
		{"large values do not overflow", math.MaxInt64 / 2, math.MaxInt64 / 2, 80, true},
		{"large values exact below", (math.MaxUint64 / 4) * 3, math.MaxUint64 - 3, 80, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := atOrAbovePercent(tc.value, tc.limit, tc.pct); got != tc.want {
				t.Fatalf("atOrAbovePercent(%d, %d, %d) = %v, want %v", tc.value, tc.limit, tc.pct, got, tc.want)
			}
		})
	}
}

func TestLiveHeapAlertSkipsWhenNoSoftLimit(t *testing.T) {
	var l logs
	m := newLiveHeapMonitor("assistant", defaultLiveHeapPolicy(), l.logf)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	high := usage{inUse: 2048 * mib, live: 1800 * mib, heapAlloc: 1850 * mib, goroutines: 120}

	for _, limit := range []int64{math.MaxInt64, 0, -1} {
		for range 5 {
			m.observe(now, limit, high, "")
			now = now.Add(time.Minute)
		}
	}
	if len(l) != 0 || m.isAlerting() {
		t.Fatalf("expected no alerts without a soft limit, got logs=%q alerting=%v", l, m.isAlerting())
	}

	// Build a partial streak under an active limit, then remove the limit: streak must reset safely.
	const activeLimit = int64(1000 * mib)
	m.observe(now, activeLimit, usage{live: 850 * mib}, "")
	now = now.Add(time.Minute)
	m.observe(now, activeLimit, usage{live: 860 * mib}, "")
	now = now.Add(time.Minute)
	m.observe(now, math.MaxInt64, usage{live: 870 * mib}, "")
	now = now.Add(time.Minute)
	m.observe(now, activeLimit, usage{live: 880 * mib}, "")
	if len(l) != 0 {
		t.Fatalf("removing soft limit should reset partial streak, got logs=%q", l)
	}
}

func TestLiveHeapAlertDebouncesTransientSpikes(t *testing.T) {
	const limit = int64(1000 * mib)
	var l logs
	m := newLiveHeapMonitor("assistant", defaultLiveHeapPolicy(), l.logf)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	// Single spike followed by normal reading.
	m.observe(now, limit, usage{live: 850 * mib}, "")
	now = now.Add(time.Minute)
	m.observe(now, limit, usage{live: 500 * mib}, "")
	now = now.Add(time.Minute)

	// Two consecutive spikes followed by a reading inside the hysteresis band (75%) must still reset the streak.
	m.observe(now, limit, usage{live: 820 * mib}, "")
	now = now.Add(time.Minute)
	m.observe(now, limit, usage{live: 840 * mib}, "")
	now = now.Add(time.Minute)
	m.observe(now, limit, usage{live: 750 * mib}, "")
	now = now.Add(time.Minute)

	// Just below 80% repeatedly must never alert.
	for range 5 {
		m.observe(now, limit, usage{live: 800*mib - 1}, "")
		now = now.Add(time.Minute)
	}

	if len(l) != 0 || m.isAlerting() {
		t.Fatalf("transient spikes or sub-threshold samples must not alert, got logs=%q alerting=%v", l, m.isAlerting())
	}
}

func TestLiveHeapAlertSustainedBreachAndSummaryFields(t *testing.T) {
	const limit = int64(1000 * mib)
	var l logs
	m := newLiveHeapMonitor("assistant", defaultLiveHeapPolicy(), l.logf)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	// Tick 1: 80% exact boundary.
	m.observe(now, limit, usage{
		inUse:           860 * mib,
		live:            800 * mib,
		heapAlloc:       820 * mib,
		nextGC:          900 * mib,
		totalAlloc:      1000 * mib,
		numGC:           100,
		gcCPUSeconds:    10,
		totalCPUSeconds: 100,
		goroutines:      90,
	}, "20261224T120000Z-assistant-42")
	if len(l) != 0 {
		t.Fatalf("tick 1 should not alert yet, got %q", l)
	}

	// Tick 2: 83%.
	now = now.Add(time.Minute)
	m.observe(now, limit, usage{
		inUse:           880 * mib,
		live:            830 * mib,
		heapAlloc:       850 * mib,
		nextGC:          920 * mib,
		totalAlloc:      1120 * mib,
		numGC:           112,
		gcCPUSeconds:    22,
		totalCPUSeconds: 160,
		goroutines:      95,
	}, "20261224T120000Z-assistant-42")
	if len(l) != 0 {
		t.Fatalf("tick 2 should not alert yet, got %q", l)
	}

	// Tick 3: 85% -> sustained breach triggers structured self-report.
	// Over the 60s window: +120 MiB allocated (2.00 MiB/s), +12 GC cycles (12.00/min), +15s GC CPU / +60s total CPU (25.00%).
	now = now.Add(time.Minute)
	m.observe(now, limit, usage{
		inUse:           910 * mib,
		live:            850 * mib,
		heapAlloc:       870 * mib,
		nextGC:          940 * mib,
		totalAlloc:      1240 * mib,
		numGC:           124,
		gcCPUSeconds:    37,
		totalCPUSeconds: 220,
		goroutines:      108,
	}, "20261224T120000Z-assistant-42")

	if len(l) != 1 || !m.isAlerting() {
		t.Fatalf("expected 1 alert and alerting=true, got logs=%q alerting=%v", l, m.isAlerting())
	}
	msg := l[0]
	for _, want := range []string{
		"memguard: WARN live_heap_soft_limit_high",
		"role=assistant",
		fmt.Sprintf("live_heap_bytes=%d", 850*mib),
		"live_heap_mib=850",
		fmt.Sprintf("heap_alloc_bytes=%d", 870*mib),
		"heap_alloc_mib=870",
		fmt.Sprintf("in_use_bytes=%d", 910*mib),
		"in_use_mib=910",
		fmt.Sprintf("soft_limit_bytes=%d", limit),
		"soft_limit_mib=1000",
		"ratio_pct=85.0",
		"threshold_pct=80",
		"consecutive=3",
		fmt.Sprintf("next_gc_bytes=%d", 940*mib),
		"next_gc_mib=940",
		"alloc_rate_mib_s=2.00",
		"gc_cycles_per_min=12.00",
		"gc_cpu_pct=25.00",
		"num_gc=124",
		"goroutines=108",
		"snapshot=20261224T120000Z-assistant-42.heap.pprof",
		`inspect="go tool pprof -top -sample_index=inuse_space 20261224T120000Z-assistant-42.heap.pprof"`,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("alert log missing %q in %q", want, msg)
		}
	}
}

func TestLiveHeapAlertFallsBackToHeapAllocBeforeFirstGC(t *testing.T) {
	const limit = int64(1000 * mib)
	var l logs
	policy := liveHeapPolicy{alertPercent: 80, recoverPercent: 70, alertSamples: 2, recoverSamples: 2, cooldown: 15 * time.Minute}
	m := newLiveHeapMonitor("", policy, l.logf)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	m.observe(now, limit, usage{heapAlloc: 820 * mib, goroutines: 20}, "")
	now = now.Add(time.Minute)
	m.observe(now, limit, usage{heapAlloc: 840 * mib, goroutines: 25}, "")

	if len(l) != 1 {
		t.Fatalf("expected 1 alert using heapAlloc fallback, got %q", l)
	}
	for _, want := range []string{"role=process", "live_heap_mib=840", "heap_alloc_mib=840", "snapshot=none"} {
		if !strings.Contains(l[0], want) {
			t.Errorf("alert log missing %q in %q", want, l[0])
		}
	}
}

func TestLiveHeapAlertCooldownThrottling(t *testing.T) {
	const limit = int64(1000 * mib)
	var l logs
	m := newLiveHeapMonitor("assistant", defaultLiveHeapPolicy(), l.logf)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	high := usage{inUse: 900 * mib, live: 860 * mib, heapAlloc: 870 * mib, goroutines: 50}

	// First 3 minutes trigger alert #1 at t+2m.
	for range 3 {
		m.observe(now, limit, high, "")
		now = now.Add(time.Minute)
	}
	if len(l) != 1 {
		t.Fatalf("expected 1 alert after 3 ticks, got %d", len(l))
	}

	// Next 14 minutes (t+3m through t+16m, all < 15m since t+2m) must be throttled.
	for range 14 {
		m.observe(now, limit, high, "")
		now = now.Add(time.Minute)
	}
	if len(l) != 1 {
		t.Fatalf("cooldown failed: expected 1 alert during 15m window, got %d: %q", len(l), l)
	}

	// At t+17m (exactly 15m after t+2m), alert #2 fires.
	m.observe(now, limit, high, "")
	if len(l) != 2 {
		t.Fatalf("expected second alert once cooldown elapsed, got %d: %q", len(l), l)
	}

	// Immediately after alert #2, next tick is throttled again.
	now = now.Add(time.Minute)
	m.observe(now, limit, high, "")
	if len(l) != 2 {
		t.Fatalf("expected throttle after second alert, got %d", len(l))
	}
}

func TestLiveHeapAlertHysteresisRecoveryAndReset(t *testing.T) {
	const limit = int64(1000 * mib)
	var l logs
	m := newLiveHeapMonitor("assistant", defaultLiveHeapPolicy(), l.logf)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	// Enter alerting state (alert #1 at t+2m).
	for range 3 {
		m.observe(now, limit, usage{live: 850 * mib, heapAlloc: 860 * mib, nextGC: 920 * mib, goroutines: 60}, "")
		now = now.Add(time.Minute)
	}
	if len(l) != 1 || !m.isAlerting() {
		t.Fatalf("expected alerting state, logs=%q alerting=%v", l, m.isAlerting())
	}

	// Readings in the hysteresis band [70%, 80%) must neither re-alert nor recover.
	for _, mibVal := range []uint64{790, 750, 700} {
		m.observe(now, limit, usage{live: mibVal * mib}, "")
		now = now.Add(time.Minute)
	}
	if len(l) != 1 || !m.isAlerting() {
		t.Fatalf("hysteresis band must keep alerting state without logging, logs=%q alerting=%v", l, m.isAlerting())
	}

	// A single dip below 70% followed by a bounce into 72% must not prematurely recover.
	m.observe(now, limit, usage{live: 650 * mib}, "")
	now = now.Add(time.Minute)
	m.observe(now, limit, usage{live: 720 * mib}, "")
	now = now.Add(time.Minute)
	if len(l) != 1 || !m.isAlerting() {
		t.Fatalf("single transient dip below 70%% must not recover, logs=%q alerting=%v", l, m.isAlerting())
	}

	// Two consecutive readings strictly below 70% emit recovery and reset throttle state.
	m.observe(now, limit, usage{live: 680 * mib}, "")
	now = now.Add(time.Minute)
	m.observe(now, limit, usage{live: 620 * mib, heapAlloc: 640 * mib, nextGC: 800 * mib, goroutines: 45}, "")
	now = now.Add(time.Minute)
	if len(l) != 2 || m.isAlerting() {
		t.Fatalf("expected recovery after 2 consecutive ticks <70%%, logs=%q alerting=%v", l, m.isAlerting())
	}
	rec := l[1]
	for _, want := range []string{
		"memguard: INFO live_heap_soft_limit_recovered",
		"role=assistant",
		"live_heap_mib=620",
		"soft_limit_mib=1000",
		"ratio_pct=62.0",
		"recover_pct=70",
		"consecutive_below=2",
	} {
		if !strings.Contains(rec, want) {
			t.Errorf("recovery log missing %q in %q", want, rec)
		}
	}

	// Continued normal readings must not emit duplicate recovery logs.
	m.observe(now, limit, usage{live: 500 * mib}, "")
	now = now.Add(time.Minute)
	if len(l) != 2 {
		t.Fatalf("unexpected duplicate recovery log: %q", l)
	}

	// A new sustained breach immediately after recovery (still within the original 15m cooldown window)
	// must alert promptly on its 3rd consecutive tick, proving throttle state was reset.
	for range 3 {
		m.observe(now, limit, usage{live: 840 * mib, heapAlloc: 860 * mib}, "")
		now = now.Add(time.Minute)
	}
	if len(l) != 3 || !m.isAlerting() || !strings.Contains(l[2], "memguard: WARN live_heap_soft_limit_high") {
		t.Fatalf("expected immediate alert after recovery reset, logs=%q alerting=%v", l, m.isAlerting())
	}
}

func TestWatcherIntegratesSnapshotsAndLiveHeapAlerts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "diagnostics")
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	const limit = int64(1000 * mib)
	use := usage{
		inUse:      880 * mib,
		live:       840 * mib,
		heapAlloc:  855 * mib,
		nextGC:     920 * mib,
		totalAlloc: 500 * mib,
		numGC:      40,
		goroutines: 77,
	}
	var l logs
	w := newWatcher("assistant", dir, 750*mib, defaultLiveHeapPolicy(), l.logf)
	w.pid = 19
	w.now = func() time.Time { return now }
	w.read = func() usage { return use }
	w.softLimit = func() int64 { return limit }
	w.write = writeSnapshot

	for range 3 {
		w.step()
		now = now.Add(time.Minute)
		use.totalAlloc += 60 * mib
		use.numGC += 6
	}

	// Expect 1 snapshot log (on tick 1) + 1 live-heap alert log (on tick 3) referencing the snapshot stem, never dir.
	if len(l) != 2 {
		t.Fatalf("expected 2 logs (snapshot + live-heap alert), got %d: %q", len(l), l)
	}
	if !strings.Contains(l[0], "wrote snapshot 20261224T120000Z-assistant-19") {
		t.Fatalf("unexpected snapshot log: %q", l[0])
	}
	if !strings.Contains(l[1], "memguard: WARN live_heap_soft_limit_high") ||
		!strings.Contains(l[1], "snapshot=20261224T120000Z-assistant-19.heap.pprof") ||
		strings.Contains(l[1], dir) {
		t.Fatalf("unexpected live-heap alert log: %q", l[1])
	}

	// Live-heap alert also works when snapshots are turned off (threshold=0, dir="").
	var l2 logs
	w2 := newWatcher("assistant", "", 0, defaultLiveHeapPolicy(), l2.logf)
	w2.now = func() time.Time { return now }
	w2.read = func() usage { return use }
	w2.softLimit = func() int64 { return limit }
	for range 3 {
		w2.step()
		now = now.Add(time.Minute)
	}
	if len(l2) != 1 || !strings.Contains(l2[0], "memguard: WARN live_heap_soft_limit_high") || !strings.Contains(l2[0], "snapshot=none") {
		t.Fatalf("expected live-heap alert without snapshots, got %q", l2)
	}
}

func TestLiveHeapAlertConcurrentSafety(t *testing.T) {
	const limit = int64(1000 * mib)
	var l syncLogs
	policy := liveHeapPolicy{
		alertPercent:   80,
		recoverPercent: 70,
		alertSamples:   3,
		recoverSamples: 2,
		cooldown:       2 * time.Minute,
	}
	m := newLiveHeapMonitor("assistant", policy, l.logf)
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 60 {
				ts := base.Add(time.Duration(i*30+worker) * time.Second)
				var u usage
				var lim int64 = limit
				switch (i + worker) % 5 {
				case 0, 1, 2:
					u = usage{inUse: 900 * mib, live: 850 * mib, heapAlloc: 870 * mib, nextGC: 930 * mib, totalAlloc: uint64(i+1) * 10 * mib, numGC: uint64(i + 1), goroutines: 50}
				case 3:
					u = usage{inUse: 650 * mib, live: 600 * mib, heapAlloc: 620 * mib, nextGC: 760 * mib, totalAlloc: uint64(i+1) * 10 * mib, numGC: uint64(i + 1), goroutines: 40}
				case 4:
					lim = math.MaxInt64
					u = usage{inUse: 900 * mib, live: 880 * mib, goroutines: 40}
				}
				m.observe(ts, lim, u, "")
				_ = m.isAlerting()
			}
		}(g)
	}
	wg.Wait()

	// Concurrent watcher.step calls must also be race-free.
	var wl syncLogs
	w := newWatcher("assistant", "", 0, policy, wl.logf)
	var clockMu sync.Mutex
	cur := base
	w.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		cur = cur.Add(time.Minute)
		return cur
	}
	w.read = func() usage {
		return usage{inUse: 900 * mib, live: 860 * mib, heapAlloc: 870 * mib, nextGC: 930 * mib, goroutines: 42}
	}
	w.softLimit = func() int64 { return limit }

	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				w.step()
			}
		}()
	}
	wg.Wait()

	lines := wl.snapshot()
	if len(lines) == 0 {
		t.Fatalf("expected at least one alert under sustained concurrent steps")
	}
	for _, line := range lines {
		if !strings.Contains(line, "memguard: WARN live_heap_soft_limit_high") {
			t.Errorf("unexpected concurrent log line: %q", line)
		}
	}
}

func TestLiveHeapMonitorNilReceiverAndBackwardClock(t *testing.T) {
	var nilMon *liveHeapMonitor
	if nilMon.isAlerting() {
		t.Fatal("nil liveHeapMonitor.isAlerting() = true, want false")
	}

	const limit = int64(1000 * mib)
	var l logs
	policy := defaultLiveHeapPolicy()
	m := newLiveHeapMonitor("assistant", policy, l.logf)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	high := usage{inUse: 900 * mib, live: 860 * mib, heapAlloc: 870 * mib, goroutines: 50}

	for range policy.alertSamples {
		m.observe(now, limit, high, "")
		now = now.Add(time.Minute)
	}
	if len(l) != 1 || !m.isAlerting() {
		t.Fatalf("expected 1 alert after initial breach, got %d", len(l))
	}

	// Backward wall-clock jump must not suppress repeat live-heap alerts for the entire jump.
	now = now.Add(-2 * time.Hour)
	m.observe(now, limit, high, "")
	if len(l) != 2 {
		t.Fatalf("expected repeat alert after backward wall-clock jump, got %d", len(l))
	}

	// Within cooldown of the reset timestamp, alerts stay throttled.
	now = now.Add(policy.cooldown - time.Second)
	m.observe(now, limit, high, "")
	if len(l) != 2 {
		t.Fatalf("expected throttle within cooldown after reset, got %d", len(l))
	}

	// At exact cooldown boundary after reset, alert fires again.
	now = now.Add(time.Second)
	m.observe(now, limit, high, "")
	if len(l) != 3 {
		t.Fatalf("expected alert at cooldown boundary after reset, got %d", len(l))
	}
}

func TestLiveHeapMonitorBackwardClockResumesRates(t *testing.T) {
	const limit = int64(1000 * mib)

	t.Run("one minute cooldown resumes exact rates on next tick", func(t *testing.T) {
		var l logs
		policy := liveHeapPolicy{
			alertPercent:   80,
			recoverPercent: 70,
			alertSamples:   1,
			recoverSamples: 2,
			cooldown:       time.Minute,
		}
		m := newLiveHeapMonitor("assistant", policy, l.logf)
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

		baseUsage := usage{
			inUse:           900 * mib,
			live:            860 * mib,
			heapAlloc:       870 * mib,
			nextGC:          940 * mib,
			totalAlloc:      1000 * mib,
			numGC:           100,
			gcCPUSeconds:    10,
			totalCPUSeconds: 100,
			goroutines:      50,
		}
		m.observe(now, limit, baseUsage, "")
		if len(l) != 1 || !m.isAlerting() {
			t.Fatalf("expected initial alert, got logs=%q alerting=%v", l, m.isAlerting())
		}

		// Jump wall-clock backward by 2h: alert fires safely with non-negative zero rates and resets baseline.
		now = now.Add(-2 * time.Hour)
		backUsage := baseUsage
		backUsage.totalAlloc += 60 * mib
		backUsage.numGC += 6
		m.observe(now, limit, backUsage, "")
		if len(l) != 2 {
			t.Fatalf("expected alert on backward clock jump, got %d: %q", len(l), l)
		}
		for _, want := range []string{"alloc_rate_mib_s=0.00", "gc_cycles_per_min=0.00"} {
			if !strings.Contains(l[1], want) {
				t.Errorf("backward-jump alert missing %q in %q", want, l[1])
			}
		}

		// Advance +1m after backward jump with +120 MiB allocated and +12 GC cycles -> 2.00 MiB/s and 12.00/min.
		now = now.Add(time.Minute)
		nextUsage := backUsage
		nextUsage.totalAlloc += 120 * mib
		nextUsage.numGC += 12
		nextUsage.gcCPUSeconds += 15
		nextUsage.totalCPUSeconds += 60
		m.observe(now, limit, nextUsage, "")
		if len(l) != 3 {
			t.Fatalf("expected resumed alert after +1m, got %d: %q", len(l), l)
		}
		for _, want := range []string{"alloc_rate_mib_s=2.00", "gc_cycles_per_min=12.00", "gc_cpu_pct=25.00"} {
			if !strings.Contains(l[2], want) {
				t.Errorf("resumed alert missing %q in %q", want, l[2])
			}
		}
	})

	t.Run("default policy resumes non-zero rates once cooldown elapses", func(t *testing.T) {
		var l logs
		policy := defaultLiveHeapPolicy()
		m := newLiveHeapMonitor("assistant", policy, l.logf)
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

		cur := usage{
			inUse:           900 * mib,
			live:            860 * mib,
			heapAlloc:       870 * mib,
			nextGC:          940 * mib,
			totalAlloc:      1000 * mib,
			numGC:           100,
			gcCPUSeconds:    10,
			totalCPUSeconds: 100,
			goroutines:      50,
		}
		for range policy.alertSamples {
			m.observe(now, limit, cur, "")
			now = now.Add(time.Minute)
			cur.totalAlloc += 60 * mib
			cur.numGC += 6
		}
		if len(l) != 1 || !m.isAlerting() {
			t.Fatalf("expected 1 alert after initial sustained breach, got %d", len(l))
		}

		// Jump wall-clock backward by 2h: alert fires safely and resets baseline to the jumped timestamp.
		now = now.Add(-2 * time.Hour)
		m.observe(now, limit, cur, "")
		if len(l) != 2 {
			t.Fatalf("expected alert on backward clock jump, got %d: %q", len(l), l)
		}
		for _, want := range []string{"alloc_rate_mib_s=0.00", "gc_cycles_per_min=0.00"} {
			if !strings.Contains(l[1], want) {
				t.Errorf("backward-jump alert missing %q in %q", want, l[1])
			}
		}

		// Advance by default cooldown (15m) with +1800 MiB (2.00 MiB/s) and +180 GC cycles (12.00/min).
		now = now.Add(policy.cooldown)
		cur.totalAlloc += 1800 * mib
		cur.numGC += 180
		cur.gcCPUSeconds += 90
		cur.totalCPUSeconds += 900
		m.observe(now, limit, cur, "")
		if len(l) != 3 {
			t.Fatalf("expected alert after default 15m cooldown, got %d: %q", len(l), l)
		}
		for _, want := range []string{"alloc_rate_mib_s=2.00", "gc_cycles_per_min=12.00", "gc_cpu_pct=10.00"} {
			if !strings.Contains(l[2], want) {
				t.Errorf("post-cooldown alert missing %q in %q", want, l[2])
			}
		}
	})
}

func BenchmarkLiveHeapMonitorObserve(b *testing.B) {
	const limit = int64(1000 * mib)
	m := newLiveHeapMonitor("assistant", defaultLiveHeapPolicy(), func(string, ...any) {})
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	u := usage{
		inUse:           900 * mib,
		live:            860 * mib,
		heapAlloc:       870 * mib,
		nextGC:          940 * mib,
		totalAlloc:      1000 * mib,
		numGC:           100,
		gcCPUSeconds:    10,
		totalCPUSeconds: 100,
		goroutines:      50,
	}
	b.ReportAllocs()
	for b.Loop() {
		now = now.Add(time.Minute)
		u.totalAlloc += 60 * mib
		u.numGC += 6
		u.gcCPUSeconds += 2
		u.totalCPUSeconds += 60
		m.observe(now, limit, u, "20261227T120000Z-assistant-1")
	}
}
