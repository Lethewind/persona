package runtimeextras_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/supervise/liveness"
)

type stepClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newStepClock() *stepClock {
	return &stepClock{
		wall: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC),
		mono: time.Second,
	}
}

func (c *stepClock) now() liveness.ClockSample {
	c.mu.Lock()
	defer c.mu.Unlock()
	return liveness.NewClockSample(c.wall, c.mono)
}

func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wall = c.wall.Add(d)
	c.mono += d
}

func (c *stepClock) advanceSplit(wallDelta, monoDelta time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wall = c.wall.Add(wallDelta)
	c.mono += monoDelta
}

func newPipedRuntimePeers(t *testing.T, handler rpc.Handler) (nodePeer *rpc.Peer, closeAll func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2rR, n2rW := io.Pipe()
	r2nR, r2nW := io.Pipe()
	nodePeer = rpc.New("r", n2rW)
	runtimePeer := rpc.New("c", r2nW)
	runtimePeer.OnRequest = handler

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = nodePeer.Serve(ctx, r2nR)
	}()
	go func() {
		defer wg.Done()
		_ = runtimePeer.Serve(ctx, n2rR)
	}()

	closeFn := func() {
		cancel()
		nodePeer.Close(rpc.ErrClosed)
		runtimePeer.Close(rpc.ErrClosed)
		_ = n2rW.Close()
		_ = r2nW.Close()
		_ = n2rR.Close()
		_ = r2nR.Close()
		wg.Wait()
	}
	t.Cleanup(closeFn)
	return nodePeer, closeFn
}

func TestLivenessConfigFromEnv(t *testing.T) {
	cfg := runtimeextras.LivenessConfigFromLookup(func(string) string { return "" })
	if cfg.Mode() != liveness.ModeObserve || cfg.Interval() != 15*time.Second || cfg.Timeout() != 5*time.Second || cfg.Strikes() != 3 {
		t.Fatalf("default config = %+v", cfg)
	}

	env := map[string]string{
		runtimeextras.EnvRuntimeLivenessMode: "enforce",
		runtimeextras.EnvRuntimePingInterval: "7s",
		runtimeextras.EnvRuntimePingTimeout:  "2s",
		runtimeextras.EnvRuntimeStrikes:      "4",
	}
	cfg = runtimeextras.LivenessConfigFromLookup(func(k string) string { return env[k] })
	if cfg.Mode() != liveness.ModeEnforce || cfg.Interval() != 7*time.Second || cfg.Timeout() != 2*time.Second || cfg.Strikes() != 4 {
		t.Fatalf("parsed env config = %+v", cfg)
	}

	// Invalid values safely fall back to observe & defaults.
	bad := map[string]string{
		runtimeextras.EnvRuntimeLivenessMode: "aggressive",
		runtimeextras.EnvRuntimePingInterval: "-5s",
		runtimeextras.EnvRuntimePingTimeout:  "not-a-dur",
		runtimeextras.EnvRuntimeStrikes:      "0",
	}
	cfg = runtimeextras.LivenessConfigFromLookup(func(k string) string { return bad[k] })
	if cfg.Mode() != liveness.ModeObserve || cfg.Interval() != 15*time.Second || cfg.Timeout() != 5*time.Second || cfg.Strikes() != 3 {
		t.Fatalf("invalid env fallback = %+v", cfg)
	}
}

func TestErrRuntimeQuarantinedMatchesBusyAndUnavailable(t *testing.T) {
	err := runtimeextras.ErrRuntimeQuarantined("Antigravity")
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("expected *rpc.Error, got %T", err)
	}
	if re.Code != "runtime_away" {
		t.Fatalf("code = %q, want runtime_away", re.Code)
	}
	if !apierr.IsNodeBusyRefusal(re.Code) {
		t.Fatalf("apierr.IsNodeBusyRefusal(%q) = false", re.Code)
	}
	var data map[string]string
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatalf("unmarshal Data: %v", err)
	}
	if data["delivered"] != "none" || data["reason"] != "runtime_quarantined" {
		t.Fatalf("data = %+v", data)
	}
}

func TestRuntimeProbeCompatUnsupportedCountsAlive(t *testing.T) {
	clk := newStepClock()
	peer, _ := newPipedRuntimePeers(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "runtime.ping" {
			// Exact N / N-1 runtime.js reply on the single-threaded JS event loop.
			return nil, &rpc.Error{Code: "unsupported", Message: "unknown method runtime.ping"}
		}
		return nil, &rpc.Error{Code: "method_not_found", Message: method}
	})

	runner := runtimeextras.NewRuntimeProbeRunner(
		"agy", 1, peer,
		runtimeextras.DefaultLivenessConfig().WithMode(liveness.ModeEnforce).WithTimeout(50*time.Millisecond).WithClock(clk.now),
		nil, nil,
	)
	for range 5 {
		clk.advance(15 * time.Second)
		if !runner.ProbeOnce(context.Background()) {
			t.Fatal("ProbeOnce unexpectedly signaled stop")
		}
		if runner.Quarantined() || runner.Snapshot().State() != liveness.StateHealthy {
			t.Fatalf("unsupported reply should count as alive: %+v", runner.Snapshot())
		}
	}
}

func TestRuntimeProbeObserveVsEnforceAndRecovery(t *testing.T) {
	t.Run("observe mode logs would_quarantine and false_alive_duration without quarantining", func(t *testing.T) {
		clk := newStepClock()
		var wedged atomic.Bool
		wedged.Store(true)
		unblock := make(chan struct{})
		defer close(unblock)

		peer, _ := newPipedRuntimePeers(t, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			if wedged.Load() {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-unblock:
				}
			}
			return nil, &rpc.Error{Code: "unsupported", Message: "unknown method runtime.ping"}
		})

		var logsMu sync.Mutex
		var logs []string
		var quarantinedCalled atomic.Int32
		runner := runtimeextras.NewRuntimeProbeRunner(
			"agy", 7, peer,
			runtimeextras.DefaultLivenessConfig().
				WithMode(liveness.ModeObserve).
				WithInterval(15*time.Second).
				WithTimeout(15*time.Millisecond).
				WithStrikes(3).
				WithClock(clk.now),
			func(format string, args ...any) {
				logsMu.Lock()
				logs = append(logs, fmt.Sprintf(format, args...))
				logsMu.Unlock()
			},
			func() { quarantinedCalled.Add(1) },
		)

		for range 3 {
			clk.advance(15 * time.Second)
			if !runner.ProbeOnce(context.Background()) {
				t.Fatal("ProbeOnce stopped early")
			}
		}
		if runner.Quarantined() {
			t.Fatal("observe mode must never quarantine")
		}
		if quarantinedCalled.Load() != 0 {
			t.Fatalf("onQuarantine called %d times in observe mode", quarantinedCalled.Load())
		}
		if snap := runner.Snapshot(); snap.WouldQuarantineCount() != 1 || snap.State() != liveness.StateSuspect {
			t.Fatalf("observe snapshot = %+v", snap)
		}

		// Unwedge event loop and verify recovery logs exact false_alive_duration.
		wedged.Store(false)
		clk.advance(15 * time.Second)
		if !runner.ProbeOnce(context.Background()) {
			t.Fatal("ProbeOnce stopped on recovery")
		}
		if snap := runner.Snapshot(); snap.State() != liveness.StateHealthy || snap.TotalFalseAliveDuration() != 45*time.Second {
			t.Fatalf("recovered snapshot = %+v", snap)
		}

		logsMu.Lock()
		joined := strings.Join(logs, "\n")
		logsMu.Unlock()
		if !strings.Contains(joined, "event=would_quarantine") || !strings.Contains(joined, "event=recovered") || !strings.Contains(joined, "false_alive_duration=45s") {
			t.Fatalf("missing expected structured log fields:\n%s", joined)
		}
	})

	t.Run("enforce mode quarantines via tick loop and fires onQuarantine once", func(t *testing.T) {
		clk := newStepClock()
		var wedged atomic.Bool
		wedged.Store(true)
		peer, _ := newPipedRuntimePeers(t, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			if wedged.Load() {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return map[string]any{"ok": true}, nil
		})

		ticks := make(chan time.Time)
		transitionCh := make(chan string, 8)
		quarantinedCh := make(chan struct{}, 4)
		runner := runtimeextras.NewRuntimeProbeRunner(
			"agy", 2, peer,
			runtimeextras.DefaultLivenessConfig().
				WithMode(liveness.ModeEnforce).
				WithInterval(15*time.Second).
				WithTimeout(15*time.Millisecond).
				WithStrikes(2).
				WithRecoverSuccesses(2).
				WithClock(clk.now),
			func(format string, args ...any) {
				transitionCh <- fmt.Sprintf(format, args...)
			},
			func() { quarantinedCh <- struct{}{} },
		).WithTicks(ticks)

		runner.Start(context.Background())
		defer runner.Stop()

		waitLog := func(substr string) {
			t.Helper()
			for {
				select {
				case line := <-transitionCh:
					if strings.Contains(line, substr) {
						return
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("timed out waiting for log containing %q", substr)
				}
			}
		}

		// Strike 1 -> Suspect.
		clk.advance(15 * time.Second)
		ticks <- time.Now()
		waitLog("to=suspect")

		// Strike 2 -> Quarantined + onQuarantine callback.
		clk.advance(15 * time.Second)
		ticks <- time.Now()
		select {
		case <-quarantinedCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for onQuarantine callback")
		}
		if !runner.Quarantined() {
			t.Fatal("expected runner.Quarantined() == true in enforce mode")
		}

		// Recovery requires 2 consecutive successes (Quarantined -> Recovering -> Healthy).
		wedged.Store(false)
		clk.advance(15 * time.Second)
		ticks <- time.Now()
		waitLog("to=recovering")

		clk.advance(15 * time.Second)
		ticks <- time.Now()
		waitLog("event=recovered")

		runner.Stop()
		if runner.Quarantined() || runner.Snapshot().State() != liveness.StateHealthy {
			t.Fatalf("expected healthy after recovery, got %+v", runner.Snapshot())
		}
	})
}

func TestRuntimeProbeSkipsWhenSuspendedAndForgivesSleepGap(t *testing.T) {
	clk := newStepClock()
	peer, _ := newPipedRuntimePeers(t, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	runner := runtimeextras.NewRuntimeProbeRunner(
		"agy", 3, peer,
		runtimeextras.DefaultLivenessConfig().
			WithMode(liveness.ModeEnforce).
			WithTimeout(15*time.Millisecond).
			WithStrikes(2).
			WithClock(clk.now),
		nil, nil,
	)

	// Suspended peer skips probe with 0 strikes.
	peer.SuspendCalls()
	clk.advance(15 * time.Second)
	if !runner.ProbeOnce(context.Background()) {
		t.Fatal("suspended probe must keep runner alive")
	}
	if runner.Snapshot().Strikes() != 0 {
		t.Fatalf("suspended probe recorded strike: %+v", runner.Snapshot())
	}
	peer.ResumeCalls()

	// 8h laptop sleep forgives timed-out probe with 0 strikes.
	clk.advanceSplit(8*time.Hour, 15*time.Second)
	if !runner.ProbeOnce(context.Background()) {
		t.Fatal("sleep-gap probe must keep runner alive")
	}
	if runner.Quarantined() || runner.Snapshot().Strikes() != 0 || runner.Snapshot().SleepGapCount() != 1 {
		t.Fatalf("sleep-gap probe was not forgiven: %+v", runner.Snapshot())
	}
}

func TestSunkRuntimeHelpers(t *testing.T) {
	got := runtimeextras.MergeUniqueStrings([]string{"a", "", "b", "a"}, []string{"b", "c", ""})
	if strings.Join(got, ",") != "a,b,c" {
		t.Fatalf("MergeUniqueStrings = %v, want [a b c]", got)
	}
	if !runtimeextras.IsOutdatedExternalAgy("old", "new") || runtimeextras.IsOutdatedExternalAgy("same", "same") || runtimeextras.IsOutdatedExternalAgy("old", "") {
		t.Fatal("IsOutdatedExternalAgy mismatch")
	}
	if !runtimeextras.CanSelfUpdateExternalAgy("persona-antigravity-runtime", "old", "new", "persona-antigravity-runtime") {
		t.Fatal("CanSelfUpdateExternalAgy should allow differing hash for target package")
	}
	if runtimeextras.CanSelfUpdateExternalAgy("persona-antigravity-runtime", "same", "same", "persona-antigravity-runtime") {
		t.Fatal("CanSelfUpdateExternalAgy must reject identical hash")
	}
	res := runtimeextras.RuntimeModesResult(json.RawMessage(`{"model":"m1"}`), "auto", "bypassPermissions")
	if res["ok"] != true || res["model"] != "m1" || res["permission_mode"] != "bypassPermissions" || res["applied"] != "now" || res["changed"] != true {
		t.Fatalf("RuntimeModesResult = %+v", res)
	}
	if !runtimeextras.IsAgyAutoModeUnavailableErr(errors.New("auto mode is not available in this sandbox")) {
		t.Fatal("IsAgyAutoModeUnavailableErr should match sandbox auto mode refusal")
	}
	if !runtimeextras.IsRuntimeAutoModeUnavailableErr("cursor", "cursor", errors.New("unsupported permission mode: auto")) {
		t.Fatal("IsRuntimeAutoModeUnavailableErr should match cursor auto mode refusal")
	}
	deadlineCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if ms := runtimeextras.RuntimeStartTimeoutMS(deadlineCtx); ms < 1 {
		t.Fatalf("RuntimeStartTimeoutMS = %d, want >= 1", ms)
	}
}

type blockingWriter struct {
	unblock <-chan struct{}
}

func (w blockingWriter) Write(p []byte) (int, error) {
	<-w.unblock
	return 0, io.ErrClosedPipe
}

func TestRuntimeProbeGoBridgeSessionGoneCountsAlive(t *testing.T) {
	// P0-1 regression: built-in Go runtime bridges (cindy/t3code/orca) reply to
	// unknown methods like runtime.ping with rpc.Error{Code:"session_gone"}.
	for _, code := range []string{"session_gone", "unsupported", "method_not_found", "unknown_method", "invalid_params", ""} {
		if !runtimeextras.IsRuntimePingAlive(&rpc.Error{Code: code, Message: "bridge reply"}) {
			t.Fatalf("remote rpc.Error{Code:%q} must count as alive", code)
		}
	}
	for _, code := range []string{"timeout", "closed", "runtime_away", "node_gone", "unavailable"} {
		if runtimeextras.IsRuntimePingAlive(&rpc.Error{Code: code, Message: "proxy failure"}) {
			t.Fatalf("transport/proxy rpc.Error{Code:%q} must not count as alive", code)
		}
	}
	if runtimeextras.IsRuntimePingAlive(rpc.NotSent(context.DeadlineExceeded)) {
		t.Fatal("NotSent(DeadlineExceeded) must not count as alive")
	}

	clk := newStepClock()
	peer, _ := newPipedRuntimePeers(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: "session_gone", Message: "unknown session"}
	})
	runner := runtimeextras.NewRuntimeProbeRunner(
		"cindy", 4, peer,
		runtimeextras.DefaultLivenessConfig().
			WithMode(liveness.ModeEnforce).
			WithTimeout(50*time.Millisecond).
			WithStrikes(2).
			WithClock(clk.now),
		nil, nil,
	)
	for range 5 {
		clk.advance(15 * time.Second)
		if !runner.ProbeOnce(context.Background()) {
			t.Fatal("ProbeOnce unexpectedly stopped on Go bridge reply")
		}
		if runner.Quarantined() || runner.Snapshot().State() != liveness.StateHealthy {
			t.Fatalf("Go bridge returning session_gone must stay healthy: %+v", runner.Snapshot())
		}
	}
}

func TestRuntimeProbeBlockedSocketWriteAccumulatesStrikesAndQuarantines(t *testing.T) {
	// P0-2 regression: when a frozen JS runtime stops draining runtime.sock, the
	// socket send buffer fills and peer.Call returns rpc.NotSent(context.DeadlineExceeded).
	// ProbeOnce must keep running, count strikes, and trigger quarantine.
	unblock := make(chan struct{})
	r, w := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	peer := rpc.New("r", blockingWriter{unblock: unblock})
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = peer.Serve(ctx, r)
	}()
	t.Cleanup(func() {
		cancel()
		close(unblock)
		peer.Close(rpc.ErrClosed)
		_ = w.Close()
		_ = r.Close()
		<-served
	})

	clk := newStepClock()
	var quarantined atomic.Int32
	runner := runtimeextras.NewRuntimeProbeRunner(
		"agy", 9, peer,
		runtimeextras.DefaultLivenessConfig().
			WithMode(liveness.ModeEnforce).
			WithInterval(15*time.Second).
			WithTimeout(15*time.Millisecond).
			WithStrikes(3).
			WithClock(clk.now),
		nil,
		func() { quarantined.Add(1) },
	)

	// Probe 1 blocks in writeCallLine; probes 2 & 3 hit p.wsem timeout -> rpc.NotSent(DeadlineExceeded).
	for i := 1; i <= 3; i++ {
		clk.advance(15 * time.Second)
		if !runner.ProbeOnce(context.Background()) {
			t.Fatalf("ProbeOnce #%d exited on send-buffer saturation (NotSent)", i)
		}
	}
	if !runner.Quarantined() || quarantined.Load() != 1 {
		t.Fatalf("expected quarantine after 3 blocked-write probes: quarantined=%v calls=%d snap=%+v",
			runner.Quarantined(), quarantined.Load(), runner.Snapshot())
	}
}

func TestRuntimeProbeDecoupledSleepGapAndRecoveredLogs(t *testing.T) {
	// P2-3 regression: recovering immediately after a VM pause must log BOTH
	// event=sleep_gap and event=recovered, and cap false_alive_duration at the pre-pause stall.
	clk := newStepClock()
	var wedged atomic.Bool
	wedged.Store(true)
	peer, _ := newPipedRuntimePeers(t, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		if wedged.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, &rpc.Error{Code: "unsupported", Message: "unknown method runtime.ping"}
	})

	var mu sync.Mutex
	var logs []string
	runner := runtimeextras.NewRuntimeProbeRunner(
		"agy", 11, peer,
		runtimeextras.DefaultLivenessConfig().
			WithMode(liveness.ModeObserve).
			WithInterval(15*time.Second).
			WithTimeout(15*time.Millisecond).
			WithStrikes(2).
			WithClock(clk.now),
		func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
		nil,
	)

	clk.advance(15 * time.Second)
	runner.ProbeOnce(context.Background())
	clk.advance(15 * time.Second)
	runner.ProbeOnce(context.Background()) // would_quarantine (15s stall so far)

	// VM pauses 1 hour, then event loop responds immediately on wake.
	wedged.Store(false)
	clk.advance(time.Hour)
	runner.ProbeOnce(context.Background())

	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "event=sleep_gap") || !strings.Contains(joined, "event=recovered") || !strings.Contains(joined, "false_alive_duration=15s") {
		t.Fatalf("expected both sleep_gap and recovered (15s) logs, got:\n%s", joined)
	}
}
