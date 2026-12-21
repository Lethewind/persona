package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

type supersededBuf struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *supersededBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *supersededBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func writeTestManagerConfig(t *testing.T, dir string, cfg managerconf.ManagerConfig) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, managerconf.File), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunBoundManagerSupersededEntersSilentStandby(t *testing.T) {
	isolate(t)
	dir := filepath.Join(t.TempDir(), "mgr")
	writeTestManagerConfig(t, dir, managerconf.ManagerConfig{ID: "m-sup1", Hub: "http://127.0.0.1:1", Token: "tok-old"})

	origRun, origRestart, origPoll, origProbe := runManagerWith, restart, revokedPoll, probeToken
	t.Cleanup(func() {
		runManagerWith, restart, revokedPoll, probeToken = origRun, origRestart, origPoll, origProbe
	})
	revokedPoll = 15 * time.Millisecond
	restart = nil
	probeToken = func(context.Context, *managerconf.ManagerConfig) error {
		t.Error("probeToken must never be called during superseded standby")
		return nil
	}

	var runs atomic.Int32
	firstDone := make(chan struct{})
	secondStarted := make(chan struct{})
	runManagerWith = func(ctx context.Context, _ update.Build, _ string, _ assistant.MainHooks) error {
		n := runs.Add(1)
		if n == 1 {
			close(firstDone)
			return fmt.Errorf("%w: replaced:epoch=2;prev=1;by=other", bus.ErrSuperseded)
		}
		close(secondStarted)
		<-ctx.Done()
		return ctx.Err()
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out supersededBuf
	e := newEnv(&out)
	done := make(chan error, 1)
	go func() {
		done <- e.runBoundManager(ctx, update.Build{Version: "test"}, dir, t.TempDir(), nil, &out)
	}()

	<-firstDone
	// Must remain parked in standby without returning or restarting while token is unchanged.
	select {
	case err := <-done:
		t.Fatalf("runBoundManager exited prematurely on ErrSuperseded: %v", err)
	case <-secondStarted:
		t.Fatal("runBoundManager restarted without a new token")
	case <-time.After(100 * time.Millisecond):
	}
	if !strings.Contains(out.String(), "superseded by a newer bus connection") {
		t.Fatalf("missing standby notice in output: %q", out.String())
	}

	// Writing a new token to manager.json wakes it from standby.
	writeTestManagerConfig(t, dir, managerconf.ManagerConfig{ID: "m-sup1", Hub: "http://127.0.0.1:1", Token: "tok-new"})
	select {
	case <-secondStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("runBoundManager did not resume after new token was written")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runBoundManager returned %v after cancel, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runBoundManager did not stop on cancel")
	}
}

func TestRunBuiltinBoundSupersededEntersSilentStandby(t *testing.T) {
	home := isolate(t)
	data := filepath.Join(home, ".persona")
	dir := managerconf.DefaultDir(data)
	if err := managerconf.WriteBinding(data, managerconf.Binding{Hub: "http://127.0.0.1:1", Token: "tok-old"}); err != nil {
		t.Fatal(err)
	}

	origAssist, origRestart, origPoll, origProbe := runAssistant, restart, revokedPoll, probeToken
	t.Cleanup(func() {
		runAssistant, restart, revokedPoll, probeToken = origAssist, origRestart, origPoll, origProbe
	})
	revokedPoll = 15 * time.Millisecond
	restart = nil
	probeToken = func(context.Context, *managerconf.ManagerConfig) error {
		t.Error("probeToken must never be called during superseded standby")
		return nil
	}

	var runs atomic.Int32
	firstDone := make(chan struct{})
	runAssistant = func(ctx context.Context, _ update.Build, _ io.Reader, _ assistant.MainHooks) error {
		if runs.Add(1) == 1 {
			close(firstDone)
			return fmt.Errorf("%w: replaced:epoch=5;prev=4;by=other", bus.ErrSuperseded)
		}
		<-ctx.Done()
		return ctx.Err()
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out supersededBuf
	done := make(chan error, 1)
	go func() {
		done <- runBuiltinBound(ctx, update.Build{Version: "test"}, &out, data, dir, nil, nil)
	}()

	<-firstDone
	select {
	case err := <-done:
		t.Fatalf("runBuiltinBound exited prematurely on ErrSuperseded: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1 while standing by", runs.Load())
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runBuiltinBound returned %v after cancel, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runBuiltinBound did not stop on cancel")
	}
}

func TestBusHubRunSupersededDoesNotDeadlock(t *testing.T) {
	t.Setenv(bus.EnvEpochMode, "enforce")
	for _, tc := range []struct {
		name     string
		preHello bool
	}{
		{name: "post_hello_4001", preHello: false},
		{name: "pre_hello_4001", preHello: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srvCtx, srvCancel := context.WithCancel(t.Context())
			defer srvCancel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != bus.Path {
					http.NotFound(w, r)
					return
				}
				ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
				if err != nil {
					return
				}
				defer ws.CloseNow()
				conn := bus.NewConn(srvCtx, ws)
				p := rpc.New("h", conn)
				helloed := make(chan struct{}, 1)
				p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
					if method != assistantwire.MethodHello {
						return map[string]any{}, nil
					}
					if tc.preHello {
						reason := bus.FormatReplacedReason(2, 1, "otherinst", false)
						go func() { _ = ws.Close(bus.CloseReplaced, reason) }()
						return nil, &rpc.Error{Code: bus.CodeStaleConnection, Message: reason}
					}
					select {
					case helloed <- struct{}{}:
					default:
					}
					return map[string]any{"name": "助手", "role": bus.RoleManager, "bus_epoch": 1}, nil
				}
				done := make(chan error, 1)
				go func() { done <- p.Serve(srvCtx, conn) }()
				if !tc.preHello {
					select {
					case <-helloed:
						// Wait briefly for BusHub.Run's Wait goroutine to start svc.Run, then kick with 4001.
						select {
						case <-time.After(50 * time.Millisecond):
						case <-srvCtx.Done():
							return
						}
						_ = ws.Close(bus.CloseReplaced, bus.FormatReplacedReason(2, 1, "otherinst", false))
					case <-srvCtx.Done():
					}
				}
				<-done
			}))
			defer srv.Close()

			bh := assistant.NewBusHub(assistant.BusOptions{
				ID:      assistantwire.AssistantID,
				Hub:     srv.URL,
				Token:   "jb_test_superseded",
				Backoff: 10 * time.Millisecond,
				Logf:    func(string, ...any) {},
			})
			st := &platformtest.MemStore{}
			svc := assistant.New(assistant.Options{
				ID:      assistantwire.AssistantID,
				Hub:     bh,
				Store:   func() assistant.Store { return st },
				Modules: []modapi.Module{},
				Logf:    func(string, ...any) {},
			})

			// Outer ctx is NEVER cancelled during the test: BusHub.Run must cancel its own
			// internal runCtx on bus.ErrSuperseded and return promptly instead of deadlocking.
			outerCtx, outerCancel := context.WithCancel(t.Context())
			defer outerCancel()
			runDone := make(chan error, 1)
			go func() { runDone <- bh.Run(outerCtx, svc) }()

			select {
			case err := <-runDone:
				if !errors.Is(err, bus.ErrSuperseded) {
					t.Fatalf("BusHub.Run returned %v, want bus.ErrSuperseded", err)
				}
			case <-time.After(5 * time.Second):
				outerCancel()
				t.Fatal("BusHub.Run deadlocked after bus.ErrSuperseded")
			}
		})
	}
}
