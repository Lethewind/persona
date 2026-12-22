package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func installSessionParseHook(t *testing.T, a *app, hook func(context.Context) error, release func()) {
	t.Helper()
	old := sessionParseHook
	sessionParseHook = hook
	t.Cleanup(func() {
		if release != nil {
			release()
		}
		a.scans.Wait()
		sessionParseHook = old
	})
}

func newRealRenderApp(t *testing.T, explicit bool) (*app, page) {
	t.Helper()
	dir := t.TempDir()
	writeSession(t, dir, "sess-real", "/work/real", "quota in a real session", "the real answer", t0.Add(-time.Hour))
	a := newApp(t.TempDir())
	a.now = func() time.Time { return t0 }
	p := page{Query: "quota"}
	if err := a.db().update(func(st *State, _ time.Time) error {
		st.SessionDirs = []string{dir}
		if explicit {
			prog, _ := CompileProgram(CompileInput{Query: p.Query, Scope: "conversation"})
			st.LastRun = ExecuteProgram(&State{SessionDirs: []string{dir}}, prog, t0)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return a, p
}

// These tests block the real per-file parser boundary, not executeScan. The synthetic transcript is genuinely
// parsed and supplies the final results, source statistics and detail turns after the first pending response.
func TestRenderScanRealSessionLoadFirstPaint(t *testing.T) {
	for _, tc := range []struct {
		name     string
		explicit bool
		page     func(page) page
		want     string
	}{
		{name: "results", page: func(p page) page { return p }, want: "找到的聊天"},
		{name: "sources from persisted LastRun", explicit: true, page: func(p page) page { p.Tab = "sources"; return p }, want: "这台电脑上的聊天记录"},
		{name: "local detail from persisted LastRun", explicit: true, page: func(p page) page {
			p.Mode, p.HitID = modeHit, "session:sess-real"
			return p
		}, want: "聊天经过"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, base := newRealRenderApp(t, tc.explicit)
			p := tc.page(base)
			started, release, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			releaseScan := func() { releaseOnce.Do(func() { close(release) }) }
			var calls atomic.Int32
			installSessionParseHook(t, a, func(ctx context.Context) error {
				if calls.Add(1) == 1 {
					close(started)
					defer close(exited)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			}, releaseScan)

			first := renderTestAsync(a, context.Background(), p)
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("real session parser did not start")
			}
			assertRenderPending(t, awaitRenderTest(t, first), true)
			releaseScan()
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
				t.Fatal("real session parser did not return")
			}
			a.scans.Wait()
			settled := renderTestView(t, a, p)
			assertRenderPending(t, settled, false)
			if text := viewText(settled); !strings.Contains(text, tc.want) {
				t.Fatalf("settled page lacks %q:\n%s", tc.want, text)
			}
			a.scanMu.Lock()
			defer a.scanMu.Unlock()
			if a.background == nil || a.background.result == nil || a.background.result.renderSessions == nil {
				t.Fatalf("settled page has no real session snapshot: %+v", a.background)
			}
		})
	}
}

func TestRenderScanRealSessionDeadlineReleasesWorker(t *testing.T) {
	a, p := newRealRenderApp(t, false)
	a.scanTimeout = 15 * time.Millisecond
	started := make(chan struct{})
	hookErr := make(chan error, 1)
	var calls atomic.Int32
	installSessionParseHook(t, a, func(ctx context.Context) error {
		if calls.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			hookErr <- ctx.Err()
			return ctx.Err()
		}
		return nil
	}, nil)

	assertRenderPending(t, renderTestView(t, a, p), true)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("real parser did not start")
	}
	select {
	case err := <-hookErr:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("parser cancellation = %v, want deadline exceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("real parser did not observe the short deadline")
	}
	a.scans.Wait()
	failed := renderTestView(t, a, p)
	assertRenderPending(t, failed, false)
	if !strings.Contains(viewText(failed), "后台搜索超时") {
		t.Fatalf("deadline did not publish failure:\n%s", viewText(failed))
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("failure redraw restarted parser %d times", got)
	}
	a.scanMu.Lock()
	running, cached := a.running, a.background.result
	a.scanMu.Unlock()
	if running != nil || cached == nil || !cached.failed {
		t.Fatalf("worker/cache not released correctly: running=%p result=%+v", running, cached)
	}
}

func TestRenderScanRealSessionCancellationStartsOnlyNewest(t *testing.T) {
	a, p := newRealRenderApp(t, false)
	oldStarted, newStarted := make(chan struct{}), make(chan struct{})
	oldErr := make(chan error, 1)
	var calls atomic.Int32
	installSessionParseHook(t, a, func(ctx context.Context) error {
		switch calls.Add(1) {
		case 1:
			close(oldStarted)
			<-ctx.Done()
			oldErr <- ctx.Err()
			return ctx.Err()
		case 2:
			close(newStarted)
		}
		return nil
	}, nil)

	assertRenderPending(t, renderTestView(t, a, page{Query: "old"}), true)
	select {
	case <-oldStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("old real parser did not start")
	}
	p.Query = "new"
	assertRenderPending(t, renderTestView(t, a, p), true)
	select {
	case err := <-oldErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("old parser = %v, want canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("old real parser was not canceled")
	}
	select {
	case <-newStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("newest real parser did not start after old resource release")
	}
	a.scans.Wait()
	settled := renderTestView(t, a, p)
	assertRenderPending(t, settled, false)
	if !hasStats(settled) {
		t.Fatalf("new real search did not finish:\n%s", viewText(settled))
	}
}

func TestRenderScanUncooperativeTimeoutPublishesBeforeLateReturn(t *testing.T) {
	a := newApp(t.TempDir())
	a.scanTimeout = 15 * time.Millisecond
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseScan := func() { releaseOnce.Do(func() { close(release) }) }
	a.executeScan = func(_ context.Context, _ *State, prog SearchProgram, ranAt time.Time) *ExecutionResult {
		close(started)
		<-release // deliberately ignores cancellation and deadline
		return &ExecutionResult{Program: prog, ScannedSessions: 1, Hits: []*SearchHit{}, RanAt: ranAt}
	}
	t.Cleanup(func() { releaseScan(); a.scans.Wait() })
	p := page{Query: "slow"}
	assertRenderPending(t, renderTestView(t, a, p), true)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("uncooperative worker did not start")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		v := renderTestView(t, a, p)
		if strings.Contains(viewText(v), "后台搜索超时") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout failure waited for the worker:\n%s", viewText(v))
		}
		time.Sleep(2 * time.Millisecond)
	}
	a.scanMu.Lock()
	running := a.running
	a.scanMu.Unlock()
	if running == nil {
		t.Fatal("physical slot was released before the uncooperative worker returned")
	}
	releaseScan()
	a.scans.Wait()
	late := renderTestView(t, a, p)
	if !strings.Contains(viewText(late), "后台搜索超时") || hasStats(late) {
		t.Fatalf("late success replaced timeout failure:\n%s", viewText(late))
	}
}

type lateRenderCall struct {
	query   string
	release chan struct{}
}

func TestRenderScanUncooperativeQueueHasOnePhysicalWorker(t *testing.T) {
	a := newApp(t.TempDir())
	oldRelease, nextRelease := make(chan struct{}), make(chan struct{})
	var oldOnce, nextOnce sync.Once
	releaseAll := func() {
		oldOnce.Do(func() { close(oldRelease) })
		nextOnce.Do(func() { close(nextRelease) })
	}
	calls := make(chan lateRenderCall, 4)
	var total, active, maximum atomic.Int32
	a.executeScan = func(_ context.Context, _ *State, prog SearchProgram, ranAt time.Time) *ExecutionResult {
		n := total.Add(1)
		cur := active.Add(1)
		defer active.Add(-1)
		for {
			old := maximum.Load()
			if cur <= old || maximum.CompareAndSwap(old, cur) {
				break
			}
		}
		release := oldRelease
		if n > 1 {
			release = nextRelease
		}
		calls <- lateRenderCall{query: prog.Query, release: release}
		<-release // deliberately uncooperative
		return &ExecutionResult{Program: prog, ScannedSessions: 1, Hits: []*SearchHit{}, RanAt: ranAt}
	}
	t.Cleanup(func() { releaseAll(); a.scans.Wait() })

	assertRenderPending(t, renderTestView(t, a, page{Query: "old"}), true)
	old := <-calls
	if old.query != "old" {
		t.Fatalf("first query = %q", old.query)
	}
	assertRenderPending(t, renderTestView(t, a, page{Query: "discard-me"}), true)
	assertRenderPending(t, renderTestView(t, a, page{Query: "newest"}), true)
	if got := total.Load(); got != 1 || len(calls) != 0 {
		t.Fatalf("queued requests accumulated workers: total=%d pending calls=%d", got, len(calls))
	}
	oldOnce.Do(func() { close(oldRelease) })
	var next lateRenderCall
	select {
	case next = <-calls:
	case <-time.After(2 * time.Second):
		t.Fatal("newest request did not start after old worker returned")
	}
	if next.query != "newest" {
		t.Fatalf("queued query = %q, want newest", next.query)
	}
	nextOnce.Do(func() { close(nextRelease) })
	a.scans.Wait()
	if total.Load() != 2 || maximum.Load() != 1 {
		t.Fatalf("workers total=%d max concurrent=%d, want 2 and 1", total.Load(), maximum.Load())
	}
	assertRenderPending(t, renderTestView(t, a, page{Query: "newest"}), false)
}

func countMainPageInvalidations(events []exttest.Event) int {
	n := 0
	for _, event := range events {
		if event.Name == "ui.invalidate" && strings.Contains(string(event.Params), `"contribution":"`+pageUI+`"`) {
			n++
		}
	}
	return n
}

func TestRenderScanUncooperativeLateResultAfterExplicitDoesNotRefresh(t *testing.T) {
	a := newApp(t.TempDir())
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseScan := func() { once.Do(func() { close(release) }) }
	a.executeScan = func(_ context.Context, _ *State, prog SearchProgram, ranAt time.Time) *ExecutionResult {
		close(started)
		<-release
		return &ExecutionResult{Program: prog, ScannedSessions: 1, Hits: []*SearchHit{}, RanAt: ranAt}
	}
	host := exttest.Start(t, manifest, exttest.Serve(t, program(a)))
	t.Cleanup(func() { releaseScan(); a.scans.Wait() })
	params := wire.UIParams{Contribution: pageUI, Placement: wire.PlacementNavPage, Size: wire.SizeFull, UIVersion: 6, TZ: "UTC", State: ext.EncodeState(page{Query: "stale"})}
	var first wire.View
	if err := host.Call("ui.render", params, &first); err != nil {
		t.Fatal(err)
	}
	assertRenderPending(t, &first, true)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("stale worker did not start")
	}
	explicit, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(page{}), Action: "search", Values: map[string]string{"q": "explicit"}}})
	if err != nil || explicit.View == nil {
		t.Fatalf("explicit search: %+v, %v", explicit, err)
	}
	before := countMainPageInvalidations(host.Events())
	releaseScan()
	a.scans.Wait()
	if after := countMainPageInvalidations(host.Events()); after != before {
		t.Fatalf("late stale result emitted invalidation: before=%d after=%d", before, after)
	}
	_ = a.db().read(func(st *State) {
		if st.LastRun == nil || st.LastRun.Program.Query != "explicit" {
			t.Errorf("late result overwrote LastRun: %+v", st.LastRun)
		}
	})
	assertRenderPending(t, renderTestView(t, a, page{Query: "explicit"}), false)
}

// This fixes the exact remaining invalidation window: the generation was checked, then an explicit search wins,
// then the already-authorized redundant event is sent. It must be only a redraw; explicit LastRun remains visible.
func TestRenderScanInvalidationWindowIsOnlyRedraw(t *testing.T) {
	a := newApp(t.TempDir())
	paused, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseNotify := func() { once.Do(func() { close(release) }) }
	a.executeScan = func(_ context.Context, _ *State, prog SearchProgram, ranAt time.Time) *ExecutionResult {
		return &ExecutionResult{Program: prog, ScannedSessions: 1, Hits: []*SearchHit{}, RanAt: ranAt}
	}
	a.beforeInvalidate = func() {
		close(paused)
		<-release
	}
	host := exttest.Start(t, manifest, exttest.Serve(t, program(a)))
	t.Cleanup(func() {
		releaseNotify()
		a.scans.Wait()
		a.mu.Lock()
		a.beforeInvalidate = nil
		a.mu.Unlock()
	})
	params := wire.UIParams{Contribution: pageUI, Placement: wire.PlacementNavPage, Size: wire.SizeFull, UIVersion: 6, TZ: "UTC", State: ext.EncodeState(page{Query: "implicit"})}
	var first wire.View
	if err := host.Call("ui.render", params, &first); err != nil {
		t.Fatal(err)
	}
	assertRenderPending(t, &first, true)
	select {
	case <-paused:
	case <-time.After(2 * time.Second):
		t.Fatal("invalidation did not reach the controlled window")
	}
	explicit, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(page{}), Action: "search", Values: map[string]string{"q": "explicit"}}})
	if err != nil {
		t.Fatal(err)
	}
	releaseNotify()
	a.scans.Wait()
	if got := countMainPageInvalidations(host.Events()); got != 1 {
		t.Fatalf("controlled redundant invalidation count = %d, want 1", got)
	}
	_ = a.db().read(func(st *State) {
		if st.LastRun == nil || st.LastRun.Program.Query != "explicit" {
			t.Errorf("redraw changed LastRun: %+v", st.LastRun)
		}
	})
	final := renderTestView(t, a, page{Query: "explicit"})
	assertRenderPending(t, final, false)
	if viewText(final) != viewText(explicit.View) {
		t.Fatalf("redundant event changed explicit view:\nexplicit:\n%s\nfinal:\n%s", viewText(explicit.View), viewText(final))
	}
}

func TestRenderScanCancelledParseDoesNotPoisonCache(t *testing.T) {
	fe := fileEntry{path: t.TempDir() + "/cancelled.jsonl", mod: t0, size: 1}
	t.Cleanup(func() {
		parseCache.Lock()
		delete(parseCache.m, fe.path)
		parseCache.Unlock()
	})
	ctx, cancel := context.WithCancel(context.Background())
	if rec := cachedParseWhen(fe, func(string, time.Time) *SessionRecord {
		cancel()
		return nil
	}, func() bool { return ctx.Err() == nil }); rec != nil {
		t.Fatalf("cancelled parse returned %+v", rec)
	}
	rec := cachedParseWith(fe, func(string, time.Time) *SessionRecord {
		return &SessionRecord{SessionID: "valid-after-retry"}
	})
	if rec == nil || rec.SessionID != "valid-after-retry" {
		t.Fatalf("cancelled parse poisoned the retry cache: %+v", rec)
	}
}

func TestRenderScanSelectedRemoteKeepsLocalSemanticAndZeroSearchCalls(t *testing.T) {
	localDir, remoteDir := t.TempDir(), t.TempDir()
	writeSession(t, localDir, "sess-local-semantic", "/work/local", "the websocket keeps reconnecting after deploys", "added jittered backoff", t0.Add(-time.Hour))
	writeSession(t, localDir, "sess-local-other", "/work/other", "bread recipe", "more flour", t0.Add(-time.Hour))
	writeSession(t, remoteDir, "sess-remote", "/work/remote", "remote quota", "remote answer", t0)
	nodes := &fakeNodes{workers: map[string]*nodeWorker{"m-remote": newNodeWorker(t.TempDir(), configSpec{SessionDirs: remoteDir})}, down: map[string]bool{}}
	f := newFleet(nodes, &fakeLister{machines: []hubMachine{{ID: "m-remote", Name: "Remote", Online: true}}}, t.TempDir(), []string{"m-remote"})
	f.now = func() time.Time { return t0 }
	a := newApp(t.TempDir())
	a.now = func() time.Time { return t0 }
	a.fleet = f
	a.vec.configure(a.store.dir, semanticHash, "", "")
	if err := a.db().update(func(st *State, _ time.Time) error {
		st.SessionDirs = []string{localDir}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !f.hasRemote() {
		t.Fatal("fixture must have a selected remote computer")
	}
	p := page{Query: "websockets reconnects"}
	assertRenderPending(t, renderTestView(t, a, p), true)
	a.scans.Wait()
	a.scanMu.Lock()
	res := a.background.result
	a.scanMu.Unlock()
	if res == nil || !res.Semantic || len(res.Hits) != 1 || res.Hits[0].SessionID != "sess-local-semantic" || !semanticSnippet(res.Hits[0]) {
		t.Fatalf("selected remote bypassed local vector execution: %+v", res)
	}
	if res.renderSessions == nil || len(res.renderSessions.sessions) != 2 {
		t.Fatalf("local semantic result lacks its real session snapshot: %+v", res.renderSessions)
	}
	nodes.mu.Lock()
	calls := append([]string(nil), nodes.calls...)
	nodes.mu.Unlock()
	if len(calls) != 0 {
		t.Fatalf("implicit local/vector render made remote calls: %v", calls)
	}
	assertRenderPending(t, renderTestView(t, a, p), false)
}
