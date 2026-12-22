package driver

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/apprun"
	"github.com/nwverse/persona/integrations/traex/internal/fakeapp"
	"github.com/nwverse/persona/integrations/traex/internal/fakenode"
)

const driverFakeAppEnv = "TRAEX_DRIVER_FAKE_APP"

// TestAppBridgeFakeAppHelper serves the in-repo fake app-server when re-execed
// by TestEnsureAppRejectsAndClosesOnConcurrentOrPostClose.
func TestAppBridgeFakeAppHelper(t *testing.T) {
	if os.Getenv(driverFakeAppEnv) != "1" {
		return
	}
	os.Exit(fakeapp.ServeProcess([]string{"app-server", "--stdio"}, os.Stdin, os.Stdout, os.Stderr))
}

func startTestFakeApp(t *testing.T, ctx context.Context, home string, events appserver.EventHandler, approval appserver.ApprovalHandler) (*apprun.Server, error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return apprun.Start(ctx, apprun.Config{
		Bin:          exe,
		Args:         []string{"-test.run=^TestAppBridgeFakeAppHelper$"},
		Home:         home,
		Env:          []string{driverFakeAppEnv + "=1"},
		Stderr:       io.Discard,
		StartTimeout: 10 * time.Second,
		NewClient: func(tr appserver.Transport) *appserver.Client {
			return appserver.NewClient(tr,
				appserver.WithEventHandler(events),
				appserver.WithApprovalHandler(approval))
		},
	})
}

func TestEnsureAppRejectsAndClosesOnConcurrentOrPostClose(t *testing.T) {
	home := t.TempDir()
	inFactory := make(chan struct{})
	releaseFactory := make(chan struct{})

	var spawned *apprun.Server
	var factoryCalls int

	d, err := New(Config{
		Home: home,
		NewAppServer: func(ctx context.Context, events appserver.EventHandler, approval appserver.ApprovalHandler) (*apprun.Server, error) {
			factoryCalls++
			app, err := startTestFakeApp(t, ctx, home, events, approval)
			if err != nil {
				return nil, err
			}
			spawned = app
			close(inFactory)
			<-releaseFactory
			return app, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if spawned != nil {
			_ = spawned.Close()
		}
	})

	type ensureResult struct {
		app *apprun.Server
		err error
	}
	done := make(chan ensureResult, 1)
	go func() {
		app, err := d.ensureApp(context.Background())
		done <- ensureResult{app: app, err: err}
	}()

	<-inFactory
	// Close completes while ensureApp is still inside NewAppServer.
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	close(releaseFactory)

	res := <-done
	if res.err == nil {
		t.Fatalf("ensureApp returned nil error after concurrent Close (app=%v)", res.app)
	}
	if d.currentApp() != nil {
		t.Fatal("closed driver retained app handle after concurrent ensureApp")
	}
	if spawned == nil || !spawned.Exited() {
		t.Fatal("app-server subprocess spawned during Close was leaked instead of closed")
	}

	// Calling ensureApp after Close must fail without invoking the factory again.
	before := factoryCalls
	if app, err := d.ensureApp(context.Background()); err == nil || app != nil {
		t.Fatalf("post-Close ensureApp succeeded: app=%v err=%v", app, err)
	}
	if factoryCalls != before {
		t.Fatalf("post-Close ensureApp invoked factory (%d -> %d)", before, factoryCalls)
	}
}

func startAppBridgeTestDriver(t *testing.T) *Driver {
	t.Helper()
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-appbridge-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	node := fakenode.Start(t, fakenode.Options{Dir: sockDir})
	d, err := New(Config{
		Home:         home,
		SocketPath:   node.SocketPath,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = d.Close()
	})
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if _, err := d.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	return d
}

func TestHandleAppEventIgnoresEmptyThreadAndUnhandledNotifications(t *testing.T) {
	d := startAppBridgeTestDriver(t)

	// Global notification without threadId must not insert d.sessions[""].
	d.handleAppEvent(appserver.NotifyServerRequestResolved, &appserver.EventParams{})
	// Lifecycle notification for a closed thread must not resurrect it in d.sessions.
	d.handleAppEvent(appserver.NotifyThreadClosed, &appserver.EventParams{ThreadID: "closed-thread-1"})

	d.mu.Lock()
	_, hasEmpty := d.sessions[""]
	_, hasClosed := d.sessions["closed-thread-1"]
	d.mu.Unlock()
	if hasEmpty {
		t.Fatal("empty threadId notification created phantom d.sessions[\"\"] entry")
	}
	if hasClosed {
		t.Fatal("unhandled thread/closed notification resurrected session in d.sessions")
	}

	rows, err := d.snapshotRows()
	if err != nil {
		t.Fatalf("snapshotRows: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("snapshotRows = %+v, want empty", rows)
	}
	idleRes, err := d.handleIdle(context.Background(), runtimesdk.MethodRuntimeCheckIdle, nil)
	if err != nil {
		t.Fatalf("handleIdle: %v", err)
	}
	if !idleRes.(map[string]bool)["idle"] {
		t.Fatal("runtime.check_idle returned idle=false after empty/unhandled notifications")
	}
}

func TestHandleAppEventTurnCompletedUsesNestedTurnIDAndInterruptedKind(t *testing.T) {
	d := startAppBridgeTestDriver(t)
	const (
		threadID = "thread-nested-turn"
		turnID   = "turn-nested-1"
	)

	d.turns.register(turnID)
	// Real app-server turn/completed puts the turn ID inside params.turn.id
	// without duplicating top-level params.turnId.
	d.handleAppEvent(appserver.NotifyTurnCompleted, &appserver.EventParams{
		ThreadID: threadID,
		Turn:     &appserver.Turn{ID: turnID, Status: "interrupted"},
	})

	if !d.turns.quiet() {
		t.Fatal("turnTracker remained non-quiet after turn/completed with nested turn.id")
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if !d.turns.wait(waitCtx, turnID) {
		t.Fatal("turnTracker.wait did not settle after turn/completed with nested turn.id")
	}

	st := d.resolveState(threadID)
	if st == nil {
		t.Fatal("expected state for thread")
	}
	d.mu.Lock()
	log := append([]runtimesdk.SessionItem(nil), st.log...)
	d.mu.Unlock()
	if len(log) != 1 {
		t.Fatalf("st.log len = %d, want 1 (%+v)", len(log), log)
	}
	if log[0].ID != "turn:"+turnID {
		t.Fatalf("marker ID = %q, want %q", log[0].ID, "turn:"+turnID)
	}
	if log[0].Kind != "turn_aborted" {
		t.Fatalf("marker Kind = %q, want %q", log[0].Kind, "turn_aborted")
	}
}

func TestHandleAppEventItemCompletedFiltersNonAssistantItems(t *testing.T) {
	d := startAppBridgeTestDriver(t)
	const threadID = "thread-item-filter"

	d.handleAppEvent(appserver.NotifyItemCompleted, &appserver.EventParams{
		ThreadID: threadID,
		Item:     &appserver.EventItem{Type: "userMessage", ID: "user-1", Text: "prompt text"},
	})
	d.handleAppEvent(appserver.NotifyItemCompleted, &appserver.EventParams{
		ThreadID: threadID,
		Item:     &appserver.EventItem{Type: "reasoning", ID: "reason-1", Text: "private thought"},
	})
	d.handleAppEvent(appserver.NotifyItemCompleted, &appserver.EventParams{
		ThreadID: threadID,
		Item:     &appserver.EventItem{Type: "agentMessage", ID: "asst-1", Text: "visible reply"},
	})

	st := d.resolveState(threadID)
	if st == nil {
		t.Fatal("expected state for thread")
	}
	d.mu.Lock()
	log := append([]runtimesdk.SessionItem(nil), st.log...)
	d.mu.Unlock()
	if len(log) != 1 {
		t.Fatalf("st.log len = %d, want 1 (%+v)", len(log), log)
	}
	if log[0].ID != "asst-1" || log[0].Kind != "text" || log[0].Role != "assistant" || log[0].Text != "visible reply" {
		t.Fatalf("unexpected live item: %+v", log[0])
	}

	// Non-assistant item IDs must not have been claimed in seqBook, so disk
	// projection can still emit the real typed thinking/user items.
	if _, dup := st.book.assignItem(runtimesdk.SessionItem{ID: "reason-1", Kind: "thinking", Role: "assistant", Text: "private thought"}); dup {
		t.Fatal("reasoning item ID was erroneously claimed in seqBook")
	}
}

func TestAppCrashSettlesOrphanedTurnsAndRestoresQuiet(t *testing.T) {
	home := t.TempDir()
	d, err := New(Config{
		Home: home,
		NewAppServer: func(ctx context.Context, events appserver.EventHandler, approval appserver.ApprovalHandler) (*apprun.Server, error) {
			return startTestFakeApp(t, ctx, home, events, approval)
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	app1, err := d.ensureApp(context.Background())
	if err != nil {
		t.Fatalf("ensureApp 1: %v", err)
	}

	// Simulate an in-flight turn registered by startTurn before app-server exits
	// without emitting turn/completed.
	d.turns.register("turn-mid-crash")
	if d.turns.quiet() {
		t.Fatal("expected turnTracker to be non-quiet while turn is active")
	}

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer waitCancel()
	settled := make(chan bool, 1)
	go func() {
		settled <- d.turns.wait(waitCtx, "turn-mid-crash")
	}()

	// Subprocess dies without sending turn/completed.
	if err := app1.Close(); err != nil {
		t.Fatalf("app1.Close: %v", err)
	}

	if !<-settled {
		t.Fatal("in-flight turn waiter timed out instead of settling on app-server exit")
	}
	if !d.turns.quiet() {
		t.Fatal("turnTracker remained non-quiet after app-server exited")
	}

	// Restarting a fresh replacement app-server must track new turns normally.
	app2, err := d.ensureApp(context.Background())
	if err != nil {
		t.Fatalf("ensureApp 2: %v", err)
	}
	if app2 == app1 {
		t.Fatal("expected a new replacement app-server after crash")
	}
	d.turns.register("turn-after-restart")
	if d.turns.quiet() {
		t.Fatal("new turn on replacement app-server was unexpectedly marked quiet")
	}
	d.turns.complete("turn-after-restart")
	if !d.turns.quiet() {
		t.Fatal("turnTracker should be quiet after replacement turn completes")
	}
}

func TestLateTurnRegistrationAfterAppCrashSettlesImmediately(t *testing.T) {
	home := t.TempDir()
	d, err := New(Config{
		Home: home,
		NewAppServer: func(ctx context.Context, events appserver.EventHandler, approval appserver.ApprovalHandler) (*apprun.Server, error) {
			return startTestFakeApp(t, ctx, home, events, approval)
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	app1, err := d.ensureApp(context.Background())
	if err != nil {
		t.Fatalf("ensureApp 1: %v", err)
	}

	// Register a sentinel turn so waiting on it establishes happens-before
	// completion of watchAppExit's crash flush without sleeping.
	d.turns.register("turn-before-crash")
	if err := app1.Close(); err != nil {
		t.Fatalf("app1.Close: %v", err)
	}
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer waitCancel()
	if !d.turns.wait(waitCtx, "turn-before-crash") {
		t.Fatal("sentinel turn did not settle on app-server exit")
	}

	// Simulate startTurn finishing its StartTurn RPC and calling register
	// after the crash flush already ran for app1.
	d.turns.register("turn-late-after-crash")
	if !d.turns.quiet() {
		t.Fatal("late turn registration for exited app-server wedged turnTracker.quiet() at false")
	}
	if !d.turns.wait(waitCtx, "turn-late-after-crash") {
		t.Fatal("late turn registration for exited app-server did not settle immediately")
	}

	// Installing a replacement app-server starts a new generation; a delayed
	// crash settlement from app1's generation must not disturb app2's turns.
	app2, gen2, err := d.ensureAppGen(context.Background())
	if err != nil {
		t.Fatalf("ensureAppGen 2: %v", err)
	}
	if app2 == app1 || gen2 <= 1 {
		t.Fatalf("expected fresh replacement app and generation > 1, got same=%v gen2=%d", app2 == app1, gen2)
	}
	d.turns.registerGen(gen2, "turn-on-app2")
	d.turns.closeGeneration(1)
	if d.turns.quiet() {
		t.Fatal("delayed closeGeneration(1) prematurely settled turn on replacement app2")
	}
	// Late registration captured from dead gen 1 after app2 is installed still settles.
	d.turns.registerGen(1, "turn-late-after-replace")
	d.turns.complete("turn-on-app2")
	if !d.turns.quiet() {
		t.Fatal("turnTracker remained non-quiet after app2 turn completed")
	}
}
