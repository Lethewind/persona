package hubhealth_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hubhealth"
)

func TestFourThresholdHysteresisAndCooldown(t *testing.T) {
	if hubhealth.AutoRestartEnabled() {
		t.Fatalf("expected %s to default to false", hubhealth.EnvSelfHealAutoRestart)
	}
	var (
		dumpCount    atomic.Int32
		restartCount atomic.Int32
		autoOn       atomic.Bool
		logMu        sync.Mutex
		logs         []string
	)
	c := hubhealth.NewCircuit(
		"assistant",
		hubhealth.DefaultConfig(),
		func() bool { return autoOn.Load() },
		func() hubhealth.DumpResult {
			dumpCount.Add(1)
			return hubhealth.DumpOK("goroutine 42 [select]:\nassistantTargetMarker()", 42, false)
		},
		func() bool {
			restartCount.Add(1)
			return true
		},
		func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
	)

	t0 := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	evalAt := func(offset time.Duration, sat bool) hubhealth.State {
		return c.Evaluate(hubhealth.NewSample(t0.Add(offset), true, sat, "manager_fg_pool_saturated"))
	}

	evalAt(0, true)
	st1 := evalAt(10*time.Second, true)
	if !st1.Ready() || st1.Stage() != "warn" {
		t.Fatalf("t+10s: ready=%t stage=%q, want true/warn", st1.Ready(), st1.Stage())
	}
	st2 := evalAt(20*time.Second, true)
	if st2.Ready() || st2.Stage() != "not_ready" {
		t.Fatalf("t+20s: ready=%t stage=%q, want false/not_ready", st2.Ready(), st2.Stage())
	}
	st3 := evalAt(40*time.Second, true)
	if st3.Stage() != "stack_dump" || dumpCount.Load() != 1 || st3.StackDumps() != 1 || st3.LastDumpFailure() != "" {
		t.Fatalf("t+40s: stage=%q dumps=%d/%d fail=%q", st3.Stage(), dumpCount.Load(), st3.StackDumps(), st3.LastDumpFailure())
	}
	if !strings.Contains(c.LastStackDump(), "assistantTargetMarker") {
		t.Fatalf("unexpected last stack dump: %q", c.LastStackDump())
	}

	// Threshold-4 with auto-restart OFF suppresses restart.
	st4Off := evalAt(60*time.Second, true)
	if st4Off.Stage() != "self_heal" || restartCount.Load() != 0 || st4Off.RestartsSuppressed() == 0 {
		t.Fatalf("t+60s off: stage=%q restarts=%d suppressed=%d", st4Off.Stage(), restartCount.Load(), st4Off.RestartsSuppressed())
	}

	// Enable auto-restart: triggers once, then cooldown blocks another within 5m.
	autoOn.Store(true)
	st4On := evalAt(65*time.Second, true)
	if restartCount.Load() != 1 || st4On.Restarts() != 1 {
		t.Fatalf("t+65s on: restarts=%d/%d", restartCount.Load(), st4On.Restarts())
	}
	evalAt(70*time.Second, true)
	evalAt(140*time.Second, true)
	if restartCount.Load() != 1 {
		t.Fatalf("cooldown violated: restarts=%d, want 1", restartCount.Load())
	}

	// Sliding window cap: max 3 restarts in 30m.
	for _, base := range []time.Duration{7 * time.Minute, 14 * time.Minute, 21 * time.Minute} {
		evalAt(base, true)
		evalAt(base+65*time.Second, true)
	}
	if restartCount.Load() != 3 {
		t.Fatalf("sliding window cap violated: restarts=%d, want 3", restartCount.Load())
	}

	// Hysteresis recovery requires RecoverSamples=2 consecutive healthy samples.
	rec1 := evalAt(23*time.Minute, false)
	if rec1.Ready() {
		t.Fatalf("recovered after 1 healthy sample: ready=%t", rec1.Ready())
	}
	rec2 := evalAt(23*time.Minute+5*time.Second, false)
	if !rec2.Ready() || rec2.Stage() != "healthy" {
		t.Fatalf("expected recovery after 2 healthy samples: ready=%t stage=%q", rec2.Ready(), rec2.Stage())
	}

	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "[assistant]") {
		t.Fatalf("expected manager attribution in logs, got:\n%s", joined)
	}
}

func TestPostgresOutageResetsCircuitAndNeverDumpsOrRestarts(t *testing.T) {
	t.Setenv(hubhealth.EnvSelfHealAutoRestart, "1")
	var dumps, restarts atomic.Int32
	c := hubhealth.NewCircuit(
		"assistant",
		hubhealth.DefaultConfig(),
		hubhealth.AutoRestartEnabled,
		func() hubhealth.DumpResult { dumps.Add(1); return hubhealth.DumpOK("stack", 1, false) },
		func() bool { restarts.Add(1); return true },
		func(string, ...any) {},
	)
	t0 := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	for step := range 121 {
		st := c.Evaluate(hubhealth.NewSample(t0.Add(time.Duration(step)*5*time.Second), false, true, "postgres_unreachable"))
		if st.Ready() || st.Stage() != "postgres_unreachable" {
			t.Fatalf("step %d: ready=%t stage=%q", step, st.Ready(), st.Stage())
		}
	}
	if dumps.Load() != 0 || restarts.Load() != 0 {
		t.Fatalf("PG outage triggered dumps=%d restarts=%d, want 0/0", dumps.Load(), restarts.Load())
	}
}

func TestRemoteDumpFailureAndExternalManagerNeverRestarts(t *testing.T) {
	var (
		dumps atomic.Int32
		logs  []string
	)
	c := hubhealth.NewCircuit(
		"m-ext",
		hubhealth.DefaultConfig(),
		func() bool { return true }, // even with auto-restart enabled
		func() hubhealth.DumpResult {
			dumps.Add(1)
			return hubhealth.DumpFailed("unsupported_legacy_manager")
		},
		nil, // external manager: hub cannot restart it
		func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	)
	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	c.Evaluate(hubhealth.NewSample(t0, true, true, "manager_fg_pool_saturated"))
	st3 := c.Evaluate(hubhealth.NewSample(t0.Add(40*time.Second), true, true, "manager_fg_pool_saturated"))
	if dumps.Load() != 1 || st3.StackDumps() != 1 || st3.LastDumpFailure() != "unsupported_legacy_manager" {
		t.Fatalf("dump failure state: dumps=%d/%d failure=%q", dumps.Load(), st3.StackDumps(), st3.LastDumpFailure())
	}
	if c.LastStackDump() != "" {
		t.Fatalf("failed dump must not populate LastStackDump: %q", c.LastStackDump())
	}
	st4 := c.Evaluate(hubhealth.NewSample(t0.Add(65*time.Second), true, true, "manager_fg_pool_saturated"))
	if st4.Restarts() != 0 || st4.RestartsSuppressed() == 0 {
		t.Fatalf("external manager threshold-4: restarts=%d suppressed=%d", st4.Restarts(), st4.RestartsSuppressed())
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "[m-ext]") || !strings.Contains(joined, "unsupported_legacy_manager") || !strings.Contains(joined, "external manager") {
		t.Fatalf("missing attribution/reason in logs:\n%s", joined)
	}

	// Verify State JSON round-trip preserves last_stack_dump_error and timestamps.
	raw, err := json.Marshal(st4)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	var decoded hubhealth.State
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	if decoded.Stage() != "self_heal" || decoded.LastDumpFailure() != "unsupported_legacy_manager" || decoded.StackDumps() != 1 || decoded.RestartsSuppressed() == 0 {
		t.Fatalf("decoded state mismatch: stage=%q fail=%q dumps=%d suppressed=%d",
			decoded.Stage(), decoded.LastDumpFailure(), decoded.StackDumps(), decoded.RestartsSuppressed())
	}

	// Verify ReportSaturated and Registry pruning.
	sat, reason := hubhealth.ReportSaturated(assistantwire.HealthDeepReport{
		DBReachable: true,
		Pools:       []assistantwire.PoolStatView{{Role: assistantwire.PoolRoleForeground, MaxConns: 4, Acquired: 4, Waiting: 1}},
	})
	if !sat || reason != "manager_fg_pool_saturated" {
		t.Fatalf("ReportSaturated = (%t, %q)", sat, reason)
	}
	var reg hubhealth.Registry
	c1 := reg.Get("m-ext", func() *hubhealth.Circuit { return c })
	reg.PruneExcept("assistant", map[string]bool{})
	c2 := reg.Get("m-ext", func() *hubhealth.Circuit {
		return hubhealth.NewCircuit("m-ext", hubhealth.DefaultConfig(), nil, nil, nil, nil)
	})
	if c1 == c2 {
		t.Fatal("expected PruneExcept to drop disconnected external circuit")
	}

	// Verify WorstStage ordering and concurrent threshold-4 single-restart guard.
	if hubhealth.WorstStage("healthy", "not_ready") != "not_ready" ||
		hubhealth.WorstStage("not_ready", "self_heal") != "self_heal" ||
		hubhealth.WorstStage("self_heal", "postgres_unreachable") != "postgres_unreachable" {
		t.Fatal("WorstStage ordering violated")
	}
	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	var concurrentRestarts atomic.Int32
	rc := hubhealth.NewCircuit("assistant", hubhealth.DefaultConfig(), func() bool { return true },
		func() hubhealth.DumpResult { return hubhealth.DumpOK("stack", 1, false) },
		func() bool {
			concurrentRestarts.Add(1)
			select {
			case entered <- struct{}{}:
			default:
			}
			<-gate
			return true
		}, nil)
	rc.Evaluate(hubhealth.NewSample(t0, true, true, "manager_fg_pool_saturated"))
	var wg sync.WaitGroup
	wg.Go(func() {
		rc.Evaluate(hubhealth.NewSample(t0.Add(65*time.Second), true, true, "manager_fg_pool_saturated"))
	})
	<-entered
	wg.Go(func() {
		rc.Evaluate(hubhealth.NewSample(t0.Add(66*time.Second), true, true, "manager_fg_pool_saturated"))
	})
	close(gate)
	wg.Wait()
	if concurrentRestarts.Load() != 1 {
		t.Fatalf("concurrent threshold-4 triggered %d restarts, want 1", concurrentRestarts.Load())
	}
}
