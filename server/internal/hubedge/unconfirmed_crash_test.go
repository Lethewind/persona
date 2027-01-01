//go:build unix

package hubedge

import (
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnconfirmedUpdateCrashKeepsConfirmWatchdog(t *testing.T) {
	t.Parallel()
	restored := make(chan int64, 2)
	var te *testEdge
	te = startEdge(t, "v1", func(o *Options) {
		o.ConfirmWait = 2500 * time.Millisecond
		o.RestoreUpdate = func(build int64, cause error) (string, bool, error) {
			if cause != nil {
				t.Errorf("RestoreUpdate cause = %v, want nil", cause)
			}
			restored <- build
			return te.binary("v1"), true, nil
		}
	})

	q := url.Values{"to": {te.binary("v2")}, "expect": {"2"}, "kind": {KindUpdate}}
	go func() { _, _ = te.get("/switch?" + q.Encode()) }()
	te.waitFor("v2")

	// Crash the unconfirmed v2 slot (exit code 1, not RespawnCode).
	_, _ = te.get("/crash")

	if b := receiveWithin(t, restored, 10*time.Second, "confirmation watchdog was disarmed after unconfirmed slot crashed"); b != 2 {
		t.Fatalf("restored build %d, want 2", b)
	}
	te.waitFor("v1")
}

func TestUnconfirmedDuringRetryBackoffClearsRetryAndStartsRestored(t *testing.T) {
	te, o := edgeFixture(t, "v1")
	requireNoError(t, os.MkdirAll(o.RunDir, 0o700))
	o.ConfirmWait = time.Second
	o.RestoreUpdate = func(build int64, cause error) (string, bool, error) {
		if build != 2 || cause != nil {
			t.Errorf("RestoreUpdate(%d, %v), want (2, nil)", build, cause)
		}
		return o.Binary, true, nil
	}
	staleRetry := make(chan time.Time, 1)
	staleRetry <- time.Now()

	ctx, cancel := context.WithCancel(context.Background())
	e := &edge{
		ctx:           ctx,
		gate:          make(chan struct{}),
		held:          true,
		confirmBuild:  2,
		restoreBuild:  2,
		previousBuild: 1,
		confirmBy:     time.NewTimer(time.Hour),
		failures:      3,
		retry:         staleRetry,
		retryBinary:   filepath.Join(te.dir, "v2"),
		o:             o,
	}
	t.Cleanup(func() {
		cancel()
		requireNoError(t, e.stop())
		requireReaped(t, e.current())
	})

	if err := e.unconfirmed(); err != nil {
		t.Fatalf("unconfirmed() returned %v, want nil", err)
	}
	if e.retry != nil || e.retryBinary != "" {
		t.Fatalf("stale retry state remained after rollback: retry=%v retryBinary=%q", e.retry != nil, e.retryBinary)
	}
	if e.failures != 0 {
		t.Fatalf("failures = %d after rollback, want 0", e.failures)
	}
	cur := e.current()
	if cur == nil || cur.binary != o.Binary || cur.hello.Build != 1 {
		t.Fatalf("active slot after rollback = %+v, want v1 build 1", cur)
	}
}

func TestUnconfirmedMaxFailedStartsTriggersRestore(t *testing.T) {
	te, o := edgeFixture(t, "v1")
	requireNoError(t, os.MkdirAll(o.RunDir, 0o700))
	restored := make(chan int64, 1)
	o.ConfirmWait = time.Hour
	o.RestoreUpdate = func(build int64, cause error) (string, bool, error) {
		restored <- build
		return o.Binary, true, nil
	}
	crashed := &proc{
		name:     "b",
		binary:   te.binary("v2"),
		msgs:     make(chan Msg),
		exited:   make(chan struct{}),
		exitCode: 1,
		started:  time.Now(),
	}
	close(crashed.exited)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gate := make(chan struct{})
	close(gate)
	e := &edge{
		ctx:          ctx,
		active:       crashed,
		gate:         gate,
		served:       "b",
		confirmBuild: 2,
		restoreBuild: 2,
		confirmBy:    time.NewTimer(time.Hour),
		failures:     maxFailedStarts - 1,
		reqs:         make(chan switchReq),
		o:            o,
	}

	done := make(chan error, 1)
	go func() { done <- errors.Join(e.supervise(), e.stop()) }()

	select {
	case b := <-restored:
		if b != 2 {
			t.Fatalf("restored build %d, want 2", b)
		}
	case err := <-done:
		t.Fatalf("supervise exited (%v) without calling RestoreUpdate on maxFailedStarts", err)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for RestoreUpdate on maxFailedStarts")
	}

	// Wait until the restored v1 slot becomes active, then shut down cleanly.
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if cur := e.current(); cur != nil && strings.HasSuffix(cur.binary, "v1") {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("supervise exited early after restore: %v", err)
		case <-deadline.C:
			t.Fatal("restored v1 slot never became active")
		case <-tick.C:
		}
	}

	cancel()
	if err := receiveWithin(t, done, 10*time.Second, "supervise did not exit after cancel"); err != nil {
		t.Fatalf("supervise shutdown error = %v, want nil", err)
	}
	requireReaped(t, e.current())
}

func requireReaped(t *testing.T, p *proc) {
	t.Helper()
	if p == nil {
		t.Fatal("missing restored process")
	}
	select {
	case <-p.exited:
		if p.cmd.ProcessState == nil {
			t.Fatal("restored process was not reaped")
		}
	default:
		t.Fatal("restored process cleanup is unfinished")
	}
}

func TestRestoredBuildPreflightKeepsRouteAndPrecedesColdActivation(t *testing.T) {
	te, o := edgeFixture(t, "v1")
	requireNoError(t, os.MkdirAll(o.RunDir, 0o700))
	ctx, cancel := context.WithCancel(t.Context())
	e := &edge{ctx: ctx, o: o}
	t.Cleanup(func() {
		cancel()
		requireNoError(t, e.stop())
		e.workers.Wait()
	})
	requireNoError(t, e.startServing(o.Binary))
	_, port, err := net.SplitHostPort(o.Listeners[0].Addr().String())
	requireNoError(t, err)
	e.serve(o.Listeners[0], func(c net.Conn) { e.relay(ctx, c, port) })
	target := slotScript(t, te.dir, "restored", `
printf '%s\n' '{"t":"hello","proto":1,"build":9}' '{"t":"standby"}' >&4
if [ "$PERSONA_HUB_SLOT_ROLE" = standby ]; then IFS= read -r frame <&3 || exit 1; fi
: > "$0.activated"
printf '%s\n' '{"t":"ready"}' >&4
IFS= read -r frame <&3
`)
	e.setRollback(target, 1)
	for range maxFailedStarts + 1 {
		requireNoError(t, e.restart(target))
		body, err := te.get("/")
		if err != nil || !strings.HasPrefix(body, "v1 a ") {
			t.Fatalf("serving route after preflight: %q, %v", body, err)
		}
	}
	requireNoError(t, e.release(e.current()))
	e.setActive(nil)
	if err := e.startServing(o.Binary); err == nil || !strings.Contains(err.Error(), "build 9, not 1") {
		t.Fatalf("cold restore accepted the wrong executable: %v", err)
	}
	if _, err := os.Stat(target + ".activated"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("wrong build entered active startup", err)
	}
}
