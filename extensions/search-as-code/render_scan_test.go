package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

type renderTestReply struct {
	view *wire.View
	err  error
}

func renderTestAsync(a *app, ctx context.Context, p page) <-chan renderTestReply {
	done := make(chan renderTestReply, 1)
	go func() {
		v, err := a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(p), TZ: "UTC"}})
		done <- renderTestReply{view: v, err: err}
	}()
	return done
}

func awaitRenderTest(t *testing.T, done <-chan renderTestReply) *wire.View {
	t.Helper()
	select {
	case reply := <-done:
		if reply.err != nil {
			t.Fatalf("render: %v", reply.err)
		}
		if err := wire.CheckView(reply.view); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
		return reply.view
	case <-time.After(2 * time.Second):
		t.Fatal("render waited for the blocked background search")
		return nil
	}
}

func assertRenderPending(t *testing.T, v *wire.View, want bool) {
	t.Helper()
	if got := strings.Contains(viewText(v), "正在搜索"); got != want {
		t.Fatalf("pending = %v, want %v:\n%s", got, want, viewText(v))
	}
}

func TestRenderScanFirstPaintDedupAndCache(t *testing.T) {
	now := t0
	a := newApp(t.TempDir())
	a.now = func() time.Time { return now }
	started := make(chan struct{})
	release := make(chan struct{})
	searchContexts := make(chan context.Context, 1)
	var calls atomic.Int32
	a.executeScan = func(ctx context.Context, _ *State, prog SearchProgram, ranAt time.Time) *ExecutionResult {
		if calls.Add(1) == 1 {
			searchContexts <- ctx
			close(started)
			<-release
		}
		return &ExecutionResult{Program: prog, ScannedSessions: 1, Hits: []*SearchHit{}, RanAt: ranAt}
	}
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		a.scans.Wait()
	})

	requestCtx, cancelRequest := context.WithCancel(context.Background())
	first := renderTestAsync(a, requestCtx, page{})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background search did not start")
	}
	assertRenderPending(t, awaitRenderTest(t, first), true)

	// Cancelling the hub's render request must not cancel the detached search. It still has its own deadline.
	cancelRequest()
	searchCtx := <-searchContexts
	select {
	case <-searchCtx.Done():
		t.Fatal("render request cancellation propagated to the background search")
	default:
	}
	if _, ok := searchCtx.Deadline(); !ok {
		t.Fatal("background search has no independent timeout")
	}

	// Concurrent redraws and tab switches share the same blocked execution rather than amplifying the scan.
	var redraws []<-chan renderTestReply
	for i := 0; i < 12; i++ {
		p := page{}
		if i%2 == 1 {
			p.Tab = "code"
		}
		redraws = append(redraws, renderTestAsync(a, context.Background(), p))
	}
	for _, done := range redraws {
		assertRenderPending(t, awaitRenderTest(t, done), true)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("in-flight duplicate searches = %d, want 1", got)
	}

	close(release)
	a.scans.Wait()
	final := renderTestView(t, a, page{})
	assertRenderPending(t, final, false)
	if !hasStats(final) {
		t.Fatalf("settled render did not show final results:\n%s", viewText(final))
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("fresh cached result started another search: %d", got)
	}
	_ = a.db().read(func(st *State) {
		if st.LastRun != nil || len(st.History) != 0 {
			t.Errorf("implicit render changed explicit history: %+v", st.LastRun)
		}
	})

	// Once the short TTL expires, exactly one replacement search runs and its result becomes visible.
	now = now.Add(backgroundScanTTL + time.Second)
	assertRenderPending(t, renderTestView(t, a, page{}), true)
	a.scans.Wait()
	assertRenderPending(t, renderTestView(t, a, page{}), false)
	if got := calls.Load(); got != 2 {
		t.Fatalf("searches after cache expiry = %d, want 2", got)
	}
}

// renderTestView renders one page and fails the test on error. Its name keeps the focused tests concise without
// hiding the direct first-paint call behind renderSettled.
func renderTestView(t *testing.T, a *app, p page) *wire.View {
	t.Helper()
	v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(p), TZ: "UTC"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	return v
}

type controlledRenderCall struct {
	ctx     context.Context
	release chan struct{}
}

func TestRenderScanCancellationAndStaleResults(t *testing.T) {
	a := newApp(t.TempDir())
	a.now = func() time.Time { return t0 }
	calls := make(chan *controlledRenderCall, 8)
	a.executeScan = func(ctx context.Context, _ *State, prog SearchProgram, ranAt time.Time) *ExecutionResult {
		call := &controlledRenderCall{ctx: ctx, release: make(chan struct{})}
		calls <- call
		select {
		case <-call.release:
		case <-ctx.Done():
		}
		return &ExecutionResult{Program: prog, ScannedSessions: 1, Hits: []*SearchHit{}, RanAt: ranAt}
	}

	assertRenderPending(t, renderTestView(t, a, page{Query: "old"}), true)
	oldCall := <-calls
	assertRenderPending(t, renderTestView(t, a, page{Query: "new"}), true)
	newCall := <-calls
	select {
	case <-oldCall.ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("superseded search was not cancelled")
	}
	select {
	case <-newCall.ctx.Done():
		t.Fatal("new search was cancelled with the old one")
	default:
	}
	close(newCall.release)
	a.scans.Wait()
	settled := renderTestView(t, a, page{Query: "new"})
	assertRenderPending(t, settled, false)
	a.scanMu.Lock()
	current := a.background
	if current == nil {
		a.scanMu.Unlock()
		t.Fatal("completed search has no cache entry")
	}
	cached := current.result
	a.scanMu.Unlock()
	if cached == nil || cached.Program.Query != "new" {
		t.Fatalf("stale result won the cache: %+v", cached)
	}

	// An explicit search cancels an implicit one and records its own result. A late implicit completion cannot
	// overwrite LastRun or trigger a visible implicit result.
	assertRenderPending(t, renderTestView(t, a, page{Query: "stale"}), true)
	staleCall := <-calls
	res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		State: ext.EncodeState(page{}), Action: "search", Values: map[string]string{"q": "explicit"},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("explicit search: %+v, %v", res, err)
	}
	select {
	case <-staleCall.ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("explicit search did not cancel the implicit search")
	}
	a.scans.Wait()
	_ = a.db().read(func(st *State) {
		if st.LastRun == nil || st.LastRun.Program.Query != "explicit" {
			t.Errorf("LastRun was overwritten: %+v", st.LastRun)
		}
	})
	a.scanMu.Lock()
	background := a.background
	a.scanMu.Unlock()
	if background != nil {
		t.Fatalf("cancelled implicit search returned to the cache: %+v", background.result)
	}
}

func TestRenderScanPreservesSemanticExecution(t *testing.T) {
	dir := t.TempDir()
	writeSession(t, dir, "sess-ws", "/w/chat", "the websocket keeps reconnecting after deploys", "added jittered backoff", t0.Add(-time.Hour))
	writeSession(t, dir, "sess-other", "/w/bake", "bread recipe", "more flour", t0.Add(-time.Hour))
	a := newApp(t.TempDir())
	a.now = func() time.Time { return t0 }
	a.vec.configure(a.store.dir, semanticHash, "", "")
	if err := a.db().update(func(st *State, _ time.Time) error {
		st.SessionDirs = []string{dir}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	p := page{Query: "websockets reconnects"}
	assertRenderPending(t, renderTestView(t, a, p), true)
	a.scans.Wait()
	a.scanMu.Lock()
	current := a.background
	if current == nil {
		a.scanMu.Unlock()
		t.Fatal("semantic search has no cache entry")
	}
	res := current.result
	a.scanMu.Unlock()
	if res == nil || !res.Semantic || len(res.Hits) != 1 || res.Hits[0].SessionID != "sess-ws" || !semanticSnippet(res.Hits[0]) {
		t.Fatalf("implicit render lost vector semantics: %+v", res)
	}
	if len(res.StepTraces) < 2 || res.StepTraces[0].Op != "vector_search" || res.StepTraces[1].Op != "scan_sessions" {
		t.Fatalf("implicit render lost the vector/BM25 pipeline: %+v", res.StepTraces)
	}
	assertRenderPending(t, renderTestView(t, a, p), false)
}

func TestRenderScanCompletionInvalidatesMainPage(t *testing.T) {
	a := newApp(t.TempDir())
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	releaseScan := func() { releaseOnce.Do(func() { close(release) }) }
	a.executeScan = func(_ context.Context, _ *State, prog SearchProgram, ranAt time.Time) *ExecutionResult {
		startOnce.Do(func() { close(started) })
		<-release
		return &ExecutionResult{Program: prog, ScannedSessions: 1, Hits: []*SearchHit{}, RanAt: ranAt}
	}
	host := exttest.Start(t, manifest, exttest.Serve(t, program(a)))
	t.Cleanup(func() {
		releaseScan()
		a.scans.Wait()
	})
	params := wire.UIParams{
		Contribution: pageUI, Placement: wire.PlacementNavPage, Size: wire.SizeFull, UIVersion: 6, TZ: "UTC",
		State: ext.EncodeState(page{Query: "refresh"}),
	}
	var first wire.View
	if err := host.Call("ui.render", params, &first); err != nil {
		t.Fatal(err)
	}
	assertRenderPending(t, &first, true)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background search did not start")
	}
	releaseScan()
	a.scans.Wait()

	deadline := time.Now().Add(2 * time.Second)
	for {
		found := false
		for _, event := range host.Events() {
			if event.Name != "ui.invalidate" {
				continue
			}
			var p map[string]string
			_ = json.Unmarshal(event.Params, &p)
			if p["contribution"] == pageUI {
				found = true
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no main-page invalidation after completion: %+v", host.Events())
		}
		time.Sleep(5 * time.Millisecond)
	}
	var settled wire.View
	if err := host.Call("ui.render", params, &settled); err != nil {
		t.Fatal(err)
	}
	assertRenderPending(t, &settled, false)
	if !hasStats(&settled) {
		t.Fatalf("refresh did not expose final results:\n%s", viewText(&settled))
	}
}

// Concurrent distinct pages continually cancel and replace one another. The race detector exercises the cache,
// cancellation, execution and wait-group boundaries rather than only the single-query fast path.
func TestRenderScanConcurrentSupersession(t *testing.T) {
	a := newApp(t.TempDir())
	a.executeScan = func(ctx context.Context, _ *State, prog SearchProgram, ranAt time.Time) *ExecutionResult {
		select {
		case <-ctx.Done():
		case <-time.After(time.Millisecond):
		}
		return &ExecutionResult{Program: prog, ScannedSessions: 1, Hits: []*SearchHit{}, RanAt: ranAt}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < cap(errs); i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				State: ext.EncodeState(page{Query: fmt.Sprintf("query-%d", id)}), TZ: "UTC",
			}})
			if err == nil {
				err = wire.CheckView(v)
			}
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	a.scans.Wait()
}
