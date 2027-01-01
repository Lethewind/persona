package proc

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
)

func startLinkedRefreshTimeoutHarness(
	t *testing.T,
	specTimeout time.Duration,
	obs *linkedTimeoutObserver,
	handler func(ctx context.Context, method string, raw json.RawMessage) (any, error),
) (*host.Proc, *Conn) {
	t.Helper()

	sockDir, err := os.MkdirTemp("", "proc-refresh-to-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "ext.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	serveCtx, stopServe := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(nc net.Conn) {
				defer wg.Done()
				defer nc.Close()
				_ = pserve.Serve(serveCtx, nc, nc, pserve.Program{
					ID:      "refresh-timeout-ext",
					Version: "1.0.0",
					Namespaces: map[string]pserve.Handler{
						"connector": handler,
					},
				})
			}(conn)
		}
	}()
	t.Cleanup(func() {
		stopServe()
		_ = ln.Close()
		wg.Wait()
	})

	p := host.Start(serveCtx, host.Spec{
		ID:          "refresh-timeout-ext",
		Name:        "RefreshTimeout",
		RPC:         true,
		RPCSocket:   sock,
		Startup:     true,
		CallTimeout: specTimeout,
		Observe:     obs,
		Logf:        t.Logf,
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{
				Protocol:  extension.Protocol,
				Extension: extension.ExtensionInfo{ID: "refresh-timeout-ext", Version: "1.0.0"},
				Active:    map[string][]string{"connectors": {"example"}},
			}, nil
		},
	})
	t.Cleanup(p.Stop)

	wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Wait(wctx); err != nil {
		t.Fatalf("p.Wait: %v", err)
	}

	c := New(Config{
		ID:   "example",
		Name: "RefreshTimeout",
		Manifest: connector.Manifest{
			Capabilities: []connector.Capability{connector.CapStatus, connector.CapTools, connector.CapOptions},
		},
		Logf: t.Logf,
		Link: &Link{Proc: p, ID: "example"},
	})
	return p, c
}

// TestLinkedRefreshTimeoutTriggersHostStrikeAndStructuredError verifies that
// Conn.fetch does not stack an outer callTimeout deadline on top of host.Proc's
// own Spec.CallTimeout for linked plugins. Previously, an earlier RPC eating
// part of the shared outer deadline (or an equal outer deadline winning the
// race) caused host.Proc.call to see ctx.Err() != nil, skipping both
// extension.CodeTimeout attribution and p.strike(), so hung linked connectors
// were never restarted by the strike watchdog during periodic refreshes.
func TestLinkedRefreshTimeoutTriggersHostStrikeAndStructuredError(t *testing.T) {
	oldCallTimeout := callTimeout
	const bound = 150 * time.Millisecond
	callTimeout = bound
	t.Cleanup(func() { callTimeout = oldCallTimeout })
	oldRestartFirst := host.RestartFirst
	host.RestartFirst = 50 * time.Millisecond // only that it is restarted matters here, not how long that waits
	t.Cleanup(func() { host.RestartFirst = oldRestartFirst })

	var statusBlocked atomic.Bool
	statusBlocked.Store(true)
	obs := &linkedTimeoutObserver{}
	p, c := startLinkedRefreshTimeoutHarness(t, bound, obs, func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case serve.MOptionsGet:
			// Simulate realistic options.get latency before status hangs so a
			// stacked outer callTimeout expires deterministically before host.Proc.
			select {
			case <-time.After(35 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return serve.OptionsResult{Options: json.RawMessage(`{"mode":"sync"}`)}, nil
		case serve.MStatus:
			if statusBlocked.Load() {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return connector.Status{State: connector.StateOK, Account: "recovered"}, nil
		case serve.MTools:
			return serve.ToolsResult{}, nil
		}
		return map[string]any{}, nil
	})

	initialGen := p.Generation()
	for i := 0; i < host.StrikesToKill; i++ {
		if err := p.Wait(context.Background()); err != nil {
			t.Fatalf("wait before refresh %d: %v", i, err)
		}
		c.refresh(context.Background())
	}

	wantMethod := serve.InPlugin(serve.MStatus)
	timeoutObs := 0
	for _, rec := range obs.snapshot() {
		if rec.method == wantMethod && rec.code == extension.CodeTimeout {
			timeoutObs++
		}
	}
	if timeoutObs < host.StrikesToKill {
		t.Fatalf("host observer recorded %d %s timeout observations, want >= %d: %+v",
			timeoutObs, wantMethod, host.StrikesToKill, obs.snapshot())
	}

	// After StrikesToKill consecutive hung status refreshes, host.Proc must
	// have restarted the linked session to a fresh generation.
	statusBlocked.Store(false)
	waitUntil(t, "host watchdog restarts hung linked plugin", func() bool {
		return p.Generation() > initialGen
	})

	st := c.Status(context.Background())
	if st.State != connector.StateError || !strings.Contains(st.Error, "did not answer "+wantMethod) {
		t.Fatalf("status after hung refresh = %+v, want StateError with structured timeout text for %s", st, wantMethod)
	}
}

func TestLinkedRefreshRespectsParentCancelWithoutStrike(t *testing.T) {
	oldCallTimeout := callTimeout
	const bound = 2 * time.Second
	callTimeout = bound
	t.Cleanup(func() { callTimeout = oldCallTimeout })

	entered := make(chan struct{})
	var enterOnce sync.Once
	obs := &linkedTimeoutObserver{}
	_, c := startLinkedRefreshTimeoutHarness(t, bound, obs, func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case serve.MOptionsGet:
			return serve.OptionsResult{Options: json.RawMessage(`{}`)}, nil
		case serve.MStatus:
			enterOnce.Do(func() { close(entered) })
			<-ctx.Done()
			return nil, ctx.Err()
		case serve.MTools:
			return serve.ToolsResult{}, nil
		}
		return map[string]any{}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.refresh(ctx)
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("linked status call did not start")
	}
	c.mu.Lock()
	roundDone := c.refreshing.done
	c.mu.Unlock()
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("refresh did not return promptly after parent cancel")
	}

	select {
	case <-roundDone:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh round did not finish after parent cancel")
	}
	for _, rec := range obs.snapshot() {
		if rec.code == extension.CodeTimeout {
			t.Fatalf("parent cancel must not record a host timeout strike: %+v", obs.snapshot())
		}
	}
}

// TestLinkedRefreshPerCallTimeoutProperty checks with rapid that linked refresh
// rounds never stack a shared outer deadline across multi-RPC refreshes:
//   - When every RPC finishes below Spec.CallTimeout, even if cumulative latency
//     exceeds one callTimeout, refresh succeeds with zero timeout observations.
//   - When status hangs past Spec.CallTimeout (even after options.get delay),
//     host.Proc attributes extension.CodeTimeout rather than a bare outer cancel.
func TestLinkedRefreshPerCallTimeoutProperty(t *testing.T) {
	oldCallTimeout := callTimeout
	const bound = 90 * time.Millisecond
	callTimeout = bound
	t.Cleanup(func() { callTimeout = oldCallTimeout })

	var (
		cfgMu      sync.Mutex
		optDelay   time.Duration
		statDelay  time.Duration
		hangStatus bool
	)
	obs := &linkedTimeoutObserver{}
	p, c := startLinkedRefreshTimeoutHarness(t, bound, obs, func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		cfgMu.Lock()
		od, sd, hs := optDelay, statDelay, hangStatus
		cfgMu.Unlock()
		switch method {
		case serve.MOptionsGet:
			if od > 0 {
				select {
				case <-time.After(od):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return serve.OptionsResult{Options: json.RawMessage(`{"ok":true}`)}, nil
		case serve.MStatus:
			if hs {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if sd > 0 {
				select {
				case <-time.After(sd):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return connector.Status{State: connector.StateOK, Account: "ok"}, nil
		case serve.MTools:
			return serve.ToolsResult{}, nil
		}
		return map[string]any{}, nil
	})

	var checkedFast, checkedCumulOver, checkedHung int
	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.IntRange(0, 2).Draw(rt, "mode")
		odMS := rapid.IntRange(0, 15).Draw(rt, "optDelayMS")
		sdMS := rapid.IntRange(0, 15).Draw(rt, "statusDelayMS")

		cfgMu.Lock()
		switch mode {
		case 0:
			// Fast healthy round.
			optDelay = time.Duration(odMS) * time.Millisecond
			statDelay = time.Duration(sdMS) * time.Millisecond
			hangStatus = false
			checkedFast++
		case 1:
			// Each RPC stays safely under bound (55ms < 90ms), while their sum
			// (110ms) exceeds a single callTimeout (90ms).
			optDelay = 55 * time.Millisecond
			statDelay = 55 * time.Millisecond
			hangStatus = false
			checkedCumulOver++
		default:
			// options.get consumes part of bound, then status hangs.
			optDelay = time.Duration(10+odMS) * time.Millisecond
			statDelay = 0
			hangStatus = true
			checkedHung++
		}
		cfgMu.Unlock()

		// Reset sent so options.get runs on this refresh round.
		c.mu.Lock()
		c.sent, c.sentLinkGen = false, 0
		c.mu.Unlock()

		wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := p.Wait(wctx); err != nil {
			cancel()
			rt.Fatalf("p.Wait: %v", err)
		}
		cancel()

		beforeObs := len(obs.snapshot())
		c.refresh(context.Background())
		afterObs := obs.snapshot()[beforeObs:]

		wantMethod := serve.InPlugin(serve.MStatus)
		sawStatusTimeout := false
		for _, rec := range afterObs {
			if rec.method == wantMethod && rec.code == extension.CodeTimeout {
				sawStatusTimeout = true
			}
		}
		if mode == 2 {
			if !sawStatusTimeout {
				rt.Fatalf("hung linked status did not record %s: %+v", extension.CodeTimeout, afterObs)
			}
		} else {
			if sawStatusTimeout {
				rt.Fatalf("healthy linked refresh unexpectedly timed out: %+v", afterObs)
			}
			if st := c.Status(context.Background()); st.State != connector.StateOK {
				rt.Fatalf("healthy linked refresh produced status %+v, want StateOK", st)
			}
		}
	})
	if checkedFast == 0 || checkedCumulOver == 0 || checkedHung == 0 {
		t.Fatalf("anti-vacuity: expected all modes exercised (fast=%d cumul=%d hung=%d)",
			checkedFast, checkedCumulOver, checkedHung)
	}
}
