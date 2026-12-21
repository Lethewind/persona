//go:build !node_shard || node_host

package node

import (
	"context"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// scriptHerdrPaneNotFoundStart builds a herdrNode whose first pane.send_input on the start path answers
// pane_not_found (the #19711 degraded-server symptom) and every later send succeeds. The fake herdr socket keeps
// listening across the recorded server.stop (the fake does not close its listener), so startHerdr's probe sees the
// server alive and returns without spawning a real process — exactly the "stale layout but live socket" state.
func scriptHerdrPaneNotFoundStart(t *testing.T, concurrent ...bool) (*Node, *fakeHerdr, *atomic.Int32) {
	t.Helper()
	n, f, home := herdrNode(t, concurrent...)
	withPaneShell(t, "/bin/zsh")
	cwd := mkdir(t, home+"/proj")
	_ = cwd
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj"}}})
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	var sends atomic.Int32
	f.handle("pane.send_input", func(map[string]any) any {
		if sends.Add(1) == 1 {
			return herdrFail{Code: "pane_not_found", Message: "pane w1:p2 not found"}
		}
		return map[string]any{}
	})
	return n, f, &sends
}

// The #19711 happy recovery: the first start's typed command hits pane_not_found; the wrapper runs the strict
// refresh, recycles the classic herdr server once (server.stop recorded; the probe then finds the live fake), and
// retries the whole start into a fresh tab. The second send is allowed to cancel the wait-for-agent so the test
// asserts the recovery sequence without scripting a full agent appearance.
func TestStartRecoversHerdrPaneNotFoundWithResyncAndRecycle(t *testing.T) {
	n, f, sends := scriptHerdrPaneNotFoundStart(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var secondSend atomic.Bool
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" {
			return
		}
		if sends.Load() >= 2 && secondSend.CompareAndSwap(false, true) {
			cancel() // the retry typed successfully; stop the post-type agent wait
		}
	})

	_, err := n.start(ctx, n.home, "claude", "", "", "w1", "", "", "", startID, "")
	if err != nil && herdrPaneNotFound(err) {
		t.Fatalf("the retried start must not surface pane_not_found: %v", err)
	}
	if rpcCode(err) == engineMissing {
		t.Fatalf("a successful recycle must not produce the degraded refusal: %v", err)
	}

	if got := len(f.trace("tab.create")); got != 2 {
		t.Errorf("tab.create count = %d, want 2 (failed attempt + retry): %v", got, f.trace("tab.create"))
	}
	if got := len(f.trace("server.stop")); got != 1 {
		t.Errorf("server.stop count = %d, want exactly 1 recycle: %v", got, f.trace("server.stop"))
	}
	if got := len(f.trace("pane.send_input")); got != 2 {
		t.Errorf("pane.send_input count = %d, want 2 (one per attempt)", got)
	}
	// The strict resync runs before the recycle.
	if got := len(f.trace("session.snapshot")); got < 1 {
		t.Errorf("expected a fresh inventory snapshot during recovery, trace=%v", f.calls())
	}
}

// When the recycle itself fails (server.stop refused), the wrapper does not retry and returns the localized
// engine_missing/herdr_degraded refusal naming herdr and the owner action.
func TestStartHerdrPaneNotFoundRecoveryFailureRefusesActionably(t *testing.T) {
	n, f, _ := scriptHerdrPaneNotFoundStart(t)
	f.handle("server.stop", func(map[string]any) any {
		return herdrFail{Code: "unavailable", Message: "server is busy"}
	})

	_, err := n.start(context.Background(), n.home, "claude", "", "", "w1", "", "", "", startID, "")
	if err == nil {
		t.Fatal("expected the degraded herdr refusal when the recycle fails")
	}
	code, data := refusalOf(t, err)
	if code != engineMissing {
		t.Fatalf("code = %q, want %q (err=%v)", code, engineMissing, err)
	}
	if data["reason"] != "herdr_degraded" || data["engine"] != host.Herdr {
		t.Fatalf("refusal data = %v, want reason=herdr_degraded engine=herdr", data)
	}
	msg, _ := data["detail"].(string)
	if !strings.Contains(msg, "pane_not_found") || !strings.Contains(msg, "stop the degraded herdr server") {
		t.Fatalf("detail should carry the cause and recovery error: %q", msg)
	}
	// The default test language is zh-Hans; the rendered message must name herdr and the restart action.
	if !strings.Contains(err.Error(), "herdr") {
		t.Fatalf("owner-facing message should name herdr: %v", err)
	}
	if got := len(f.trace("tab.create")); got != 1 {
		t.Errorf("a failed recovery must not retry the start: tab.create=%d", got)
	}
	if got := len(f.trace("server.stop")); got != 1 {
		t.Errorf("server.stop count = %d, want 1", got)
	}
}

// A recycle inside the cooldown window (a concurrent start already recycled, or a repeat burst) skips a second
// server.stop but still retries the start against the recovered server.
func TestStartHerdrPaneNotFoundCooldownSharesRecycle(t *testing.T) {
	n, f, sends := scriptHerdrPaneNotFoundStart(t)
	n.hstart.Lock()
	n.hstart.MarkRecycle(time.Now().UTC())
	n.hstart.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var secondSend atomic.Bool
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && sends.Load() >= 2 && secondSend.CompareAndSwap(false, true) {
			cancel()
		}
	})

	_, err := n.start(ctx, n.home, "claude", "", "", "w1", "", "", "", startID, "")
	if err != nil && herdrPaneNotFound(err) {
		t.Fatalf("cooldown retry must not surface pane_not_found: %v", err)
	}
	if got := len(f.trace("server.stop")); got != 0 {
		t.Errorf("cooldown must suppress a second recycle, server.stop=%d", got)
	}
	if got := len(f.trace("tab.create")); got != 2 {
		t.Errorf("tab.create count = %d, want 2 (original + retry)", got)
	}
}

// ARK r1 P2 regression: with herdr_autostart off the owner manages herdr's lifecycle; the recovery must not
// ServerStop/restart their server or retry, and must return the actionable degraded refusal instead.
func TestStartHerdrPaneNotFoundAutostartOffDoesNotRecycle(t *testing.T) {
	n, f, _ := scriptHerdrPaneNotFoundStart(t)
	n.setHerdrAutostart(false) // sets hstart.off and closes the said channel

	_, err := n.start(context.Background(), n.home, "claude", "", "", "w1", "", "", "", startID, "")
	if err == nil {
		t.Fatal("expected the degraded refusal when autostart is off")
	}
	code, data := refusalOf(t, err)
	if code != engineMissing || data["reason"] != "herdr_degraded" {
		t.Fatalf("code=%q data=%v, want engine_missing/herdr_degraded", code, data)
	}
	if got := len(f.trace("server.stop")); got != 0 {
		t.Errorf("autostart-off recovery must not stop the owner's herdr: server.stop=%d", got)
	}
	if got := len(f.trace("tab.create")); got != 1 {
		t.Errorf("autostart-off must not retry the start: tab.create=%d, want 1", got)
	}
	if got := len(f.trace("pane.send_input")); got != 1 {
		t.Errorf("only the original attempt should type: pane.send_input=%d", got)
	}
}

// pane_not_found from a non-classic host is not recycled: the wrapper only owns the classic herdr server. The
// herdr-core host has its own client type, so here we assert the classifier and the host gate directly with a
// herdrHost-less node (testNode has no hosts registry entries).
func TestHerdrPaneRecoveryGateRequiresClassicHerdrHost(t *testing.T) {
	n, _ := testNode(t)
	if h, ok := n.herdrClassicStartHost(context.Background()); ok || h != nil {
		t.Fatalf("a node without a classic herdr host must not resolve one, got %+v ok=%v", h, ok)
	}
	if !herdrPaneNotFound(&herdr.Error{Code: "pane_not_found", Message: "pane w1:pW not found"}) {
		t.Fatal("herdrPaneNotFound must unwrap the herdr error code")
	}
	if herdrPaneNotFound(startRunError(&herdr.Error{Code: "pane_send_failed", Message: "too long"})) {
		t.Fatal("pane_send_failed is not the stale-pane condition")
	}
}

type logNotifyWriter func(string)

func (fn logNotifyWriter) Write(p []byte) (int, error) {
	fn(string(p))
	return len(p), nil
}

// A failed server.stop must not stamp lastRecycle and poison the cooldown window: a subsequent pane_not_found start
// within herdrRecycleCooldown must still recycle the degraded server instead of skipping server.stop and retrying
// straight into the un-recycled server (#29048).
func TestStartHerdrPaneNotFoundFailedRecycleDoesNotPoisonCooldown(t *testing.T) {
	n, f, _ := scriptHerdrPaneNotFoundStart(t)
	var stopCalls atomic.Int32
	var recycled atomic.Bool
	f.handle("server.stop", func(map[string]any) any {
		if stopCalls.Add(1) == 1 {
			return herdrFail{Code: "unavailable", Message: "server is busy"}
		}
		recycled.Store(true)
		return map[string]any{}
	})
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	f.handle("pane.send_input", func(map[string]any) any {
		if !recycled.Load() {
			return herdrFail{Code: "pane_not_found", Message: "pane w1:p2 not found"}
		}
		cancel2()
		return map[string]any{}
	})

	// First start fails recovery when server.stop returns an error.
	_, err1 := n.start(context.Background(), n.home, "claude", "", "", "w1", "", "", "", startID, "")
	code, data := refusalOf(t, err1)
	if code != engineMissing || data["reason"] != "herdr_degraded" {
		t.Fatalf("first start: code=%q data=%v, want engine_missing/herdr_degraded", code, data)
	}

	// Second start immediately afterwards must still attempt server.stop and recover cleanly.
	_, err2 := n.start(ctx2, n.home, "claude", "", "", "w1", "", "", "", "s-second", "")
	if err2 != nil && herdrPaneNotFound(err2) {
		t.Fatalf("second start must not bypass recycle and surface pane_not_found: %v", err2)
	}
	if rpcCode(err2) == engineMissing {
		t.Fatalf("second start should recover once server.stop succeeds: %v", err2)
	}
	if got := stopCalls.Load(); got != 2 {
		t.Fatalf("server.stop count = %d, want 2 (failed first recycle must not poison cooldown)", got)
	}
}

// Concurrent pane_not_found starts must wait on the in-flight recycle flight instead of probing the still-dying
// degraded server socket and retrying early, and must share the leader's error when the recycle fails (#29048).
func TestStartHerdrPaneNotFoundConcurrentWaitsForInFlightRecycle(t *testing.T) {
	t.Run("waits_until_in_flight_recycle_finishes", func(t *testing.T) {
		n, f, _ := scriptHerdrPaneNotFoundStart(t, true)
		stopEntered := make(chan struct{})
		releaseStop := make(chan struct{})
		waiterLogged := make(chan struct{})
		var stopOnce, waiterOnce sync.Once
		var stopDone atomic.Bool
		var retryBeforeStop atomic.Bool

		n.logger = log.New(logNotifyWriter(func(line string) {
			if strings.Contains(line, "herdr pane recovery:") && strings.Contains(line, "waiting for") {
				waiterOnce.Do(func() { close(waiterLogged) })
			}
		}), "", 0)

		f.handle("server.stop", func(map[string]any) any {
			stopOnce.Do(func() { close(stopEntered) })
			<-releaseStop
			stopDone.Store(true)
			return map[string]any{}
		})

		ctxA, cancelA := context.WithCancel(context.Background())
		defer cancelA()
		ctxB, cancelB := context.WithCancel(context.Background())
		defer cancelB()
		cwdA := mkdir(t, n.home+"/projA")
		cwdB := mkdir(t, n.home+"/projB")
		f.handle("tab.create", func(params map[string]any) any {
			cwd, _ := params["cwd"].(string)
			if strings.HasSuffix(cwd, "projA") {
				return map[string]any{"tab": map[string]any{"tab_id": "w1:tA"}, "root_pane": map[string]any{"pane_id": "w1:pA"}}
			}
			return map[string]any{"tab": map[string]any{"tab_id": "w1:tB"}, "root_pane": map[string]any{"pane_id": "w1:pB"}}
		})
		var retriedA, retriedB atomic.Bool
		var sendsTotal atomic.Int32
		f.handle("pane.send_input", func(params map[string]any) any {
			count := sendsTotal.Add(1)
			paneID, _ := params["pane_id"].(string)
			if !stopDone.Load() {
				if count > 2 {
					retryBeforeStop.Store(true)
				}
				return herdrFail{Code: "pane_not_found", Message: "pane " + paneID + " not found"}
			}
			switch paneID {
			case "w1:pA":
				retriedA.Store(true)
				cancelA()
			case "w1:pB":
				retriedB.Store(true)
				cancelB()
			}
			return map[string]any{}
		})

		errACh := make(chan error, 1)
		go func() {
			_, err := n.start(ctxA, cwdA, "claude", "", "", "w1", "", "", "", "s-a", "")
			errACh <- err
		}()
		<-stopEntered

		errBCh := make(chan error, 1)
		go func() {
			_, err := n.start(ctxB, cwdB, "claude", "", "", "w1", "", "", "", "s-b", "")
			errBCh <- err
		}()
		<-waiterLogged
		close(releaseStop)

		errA, errB := <-errACh, <-errBCh
		if retryBeforeStop.Load() {
			t.Fatal("concurrent start retried before the in-flight server.stop completed")
		}
		if !retriedA.Load() || !retriedB.Load() {
			t.Fatalf("both concurrent starts must retry after recycle completes: retriedA=%v retriedB=%v errA=%v errB=%v", retriedA.Load(), retriedB.Load(), errA, errB)
		}
		if errA != nil && herdrPaneNotFound(errA) {
			t.Fatalf("start A surfaced pane_not_found: %v", errA)
		}
		if errB != nil && herdrPaneNotFound(errB) {
			t.Fatalf("start B surfaced pane_not_found (bypassed in-flight recycle): %v", errB)
		}
		if got := len(f.trace("server.stop")); got != 1 {
			t.Fatalf("server.stop count = %d, want 1 shared recycle", got)
		}
	})

	t.Run("shares_in_flight_recycle_failure", func(t *testing.T) {
		n, f, _ := scriptHerdrPaneNotFoundStart(t, true)
		stopEntered := make(chan struct{})
		releaseStop := make(chan struct{})
		waiterLogged := make(chan struct{})
		var stopOnce, waiterOnce sync.Once

		n.logger = log.New(logNotifyWriter(func(line string) {
			if strings.Contains(line, "herdr pane recovery:") && strings.Contains(line, "waiting for") {
				waiterOnce.Do(func() { close(waiterLogged) })
			}
		}), "", 0)

		f.handle("server.stop", func(map[string]any) any {
			stopOnce.Do(func() { close(stopEntered) })
			<-releaseStop
			return herdrFail{Code: "unavailable", Message: "server is busy"}
		})
		f.handle("pane.send_input", func(map[string]any) any {
			return herdrFail{Code: "pane_not_found", Message: "pane w1:p2 not found"}
		})

		errACh := make(chan error, 1)
		go func() {
			_, err := n.start(context.Background(), n.home, "claude", "", "", "w1", "", "", "", "s-a", "")
			errACh <- err
		}()
		<-stopEntered

		errBCh := make(chan error, 1)
		go func() {
			_, err := n.start(context.Background(), n.home, "claude", "", "", "w1", "", "", "", "s-b", "")
			errBCh <- err
		}()
		<-waiterLogged
		close(releaseStop)

		for name, err := range map[string]error{"start A": <-errACh, "start B": <-errBCh} {
			code, data := refusalOf(t, err)
			if code != engineMissing || data["reason"] != "herdr_degraded" {
				t.Fatalf("%s: code=%q data=%v (err=%v), want engine_missing/herdr_degraded", name, code, data, err)
			}
		}
		if got := len(f.trace("server.stop")); got != 1 {
			t.Fatalf("server.stop count = %d, want 1 shared attempt", got)
		}
		if got := len(f.trace("tab.create")); got != 2 {
			t.Fatalf("tab.create count = %d, want 2 (no retries after shared failure)", got)
		}
	})
}
