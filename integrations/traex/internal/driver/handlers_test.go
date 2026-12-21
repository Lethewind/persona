package driver

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/apprun"
	"github.com/nwverse/persona/integrations/traex/internal/fakenode"
	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

// newHandlerTestDriver builds a Driver wired to a temp home without a runtime
// client or app-server. Items/history handlers only touch store+identity.
func newHandlerTestDriver(t *testing.T) (*Driver, string) {
	t.Helper()
	home := t.TempDir()
	d := &Driver{
		home:     home,
		store:    traexstore.New(home),
		identity: loadIdentity(home),
		turns:    newTurnTracker(),
		sessions: map[string]*sessionState{},
		watches:  map[string]watchState{},
	}
	return d, home
}

func writeHandlerRollout(t *testing.T, home, id string, lines []string, mod time.Time) {
	t.Helper()
	day := filepath.Join(home, "sessions", "2026", "12", "18")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(day, "rollout-2026-12-18T09-00-00-"+id+".jsonl")
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		_ = os.Chtimes(path, mod, mod)
	}
}

func metaLine(id string) string {
	return `{"timestamp":"2026-12-18T09:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/work/x"}}`
}

func msgLine(role, text string) string {
	return `{"timestamp":"2026-12-18T09:00:06Z","type":"response_item","payload":{"type":"message","role":"` + role + `","content":[{"type":"output_text","text":"` + text + `"}]}}`
}

func callItems(t *testing.T, d *Driver, params map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(params)
	out, err := d.handleItems(context.Background(), "session.items", raw)
	if err != nil {
		t.Fatalf("handleItems: %v", err)
	}
	return out.(map[string]any)
}

func itemsOf(res map[string]any) []runtimesdk.SessionItem {
	return res["items"].([]runtimesdk.SessionItem)
}

func TestHandleItemsFullPagingContract(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	lines := []string{metaLine(id)}
	for i := 1; i <= 12; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		lines = append(lines, msgLine(role, "m"+itoaTest(i)))
	}
	writeHandlerRollout(t, home, id, lines, time.Time{})

	// Default backward window covers all 12 (under the 80 default).
	res := callItems(t, d, map[string]any{"session_id": id})
	items := itemsOf(res)
	if len(items) != 12 {
		t.Fatalf("default window = %d items (all 12 under cap 80)", len(items))
	}
	if res["has_more"].(bool) {
		t.Fatal("has_more must be false for a window covering all items")
	}
	if res["more_after"].(bool) {
		t.Fatal("more_after must be false at the tail")
	}
	if res["to_seq"].(int64) != 12 {
		t.Fatalf("to_seq = %v want 12", res["to_seq"])
	}
	if res["history"] == "" {
		t.Fatal("history token must be present")
	}

	// Range page returns the canonical "more" field and bounded window.
	res = callItems(t, d, map[string]any{"session_id": id, "from_seq": 3, "through_seq": 7})
	rangeItems := itemsOf(res)
	if len(rangeItems) != 5 {
		t.Fatalf("range items = %d want 5", len(rangeItems))
	}
	if res["more"].(bool) {
		t.Fatal("small complete range must report more=false")
	}
	if res["to_seq"].(int64) != 7 {
		t.Fatalf("range to_seq = %v want 7", res["to_seq"])
	}

	// after_seq catch-up.
	res = callItems(t, d, map[string]any{"session_id": id, "after_seq": 10})
	after := itemsOf(res)
	if len(after) != 2 {
		t.Fatalf("after items = %d want 2", len(after))
	}
	if res["has_more"].(bool) {
		t.Fatal("after page has_more must be false")
	}

	// before_seq window reports the actual last seq, not global end.
	res = callItems(t, d, map[string]any{"session_id": id, "before_seq": 6, "limit": 2})
	before := itemsOf(res)
	if len(before) != 2 {
		t.Fatalf("before items = %d", len(before))
	}
	if res["to_seq"].(int64) != 5 {
		t.Fatalf("before to_seq = %v want 5", res["to_seq"])
	}
	if !res["more_after"].(bool) {
		t.Fatal("before page must report more_after when newer items exist")
	}
}

func TestHandleItemsNodeAliasResolvesToRollout(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	canonical := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	writeHandlerRollout(t, home, canonical, []string{metaLine(canonical), msgLine("assistant", "aliased")}, time.Time{})
	d.identity.Bind("node-alias-1", canonical, true, ownedStarted)

	res := callItems(t, d, map[string]any{"session_id": "node-alias-1"})
	items := itemsOf(res)
	if len(items) != 1 {
		t.Fatalf("alias read items = %d want 1", len(items))
	}
}

func TestHandleItemsUnknownSession(t *testing.T) {
	d, _ := newHandlerTestDriver(t)
	_, err := d.handleItems(context.Background(), "session.items",
		mustJSON(map[string]any{"session_id": "does-not-exist"}))
	if err == nil {
		t.Fatal("expected not_found error for unknown session")
	}
}

func TestHandleHistoryOrderCursorAndComplete(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	base := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	ids := []string{
		"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
		"cccccccc-cccc-4ccc-8ccc-cccccccccccc",
	}
	mods := []time.Time{base, base.Add(time.Hour), base.Add(2 * time.Hour)}
	for i, id := range ids {
		writeHandlerRollout(t, home, id, []string{metaLine(id)}, mods[i])
	}

	since := base.Add(-time.Hour).Format(time.RFC3339Nano)
	until := base.Add(3 * time.Hour).Format(time.RFC3339Nano)

	first := callHistory(t, d, map[string]any{"since": since, "until": until, "limit": 2})
	firstRows := first["rows"].([]runtimesdk.SessionRow)
	if len(firstRows) != 2 {
		t.Fatalf("first page rows = %d want 2", len(firstRows))
	}
	if first["complete"].(bool) != true {
		t.Fatal("complete must be true for a successful enumeration")
	}
	cursor := first["next_cursor"].(string)
	if cursor == "" {
		t.Fatal("next_cursor must be non-empty when more rows remain")
	}

	second := callHistory(t, d, map[string]any{"since": since, "until": until, "limit": 2, "cursor": cursor})
	secondRows := second["rows"].([]runtimesdk.SessionRow)
	if len(secondRows) != 1 {
		t.Fatalf("second page rows = %d want 1", len(secondRows))
	}
	if second["next_cursor"].(string) != "" {
		t.Fatal("last page must have an empty next_cursor")
	}

	gotIDs := []string{firstRows[0].SessionID, firstRows[1].SessionID, secondRows[0].SessionID}
	want := []string{ids[2], ids[1], ids[0]}
	for i := range want {
		if gotIDs[i] != want[i] {
			t.Fatalf("history order = %v want %v", gotIDs, want)
		}
	}
}

func TestHandleHistoryTieOrdersByIDAsc(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	mod := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	a := "88888888-8888-4888-8888-888888888888"
	b := "99999999-9999-4999-8999-999999999999"
	writeHandlerRollout(t, home, b, []string{metaLine(b)}, mod)
	writeHandlerRollout(t, home, a, []string{metaLine(a)}, mod)

	res := callHistory(t, d, map[string]any{
		"since": mod.Add(-time.Hour).Format(time.RFC3339Nano),
		"until": mod.Add(time.Hour).Format(time.RFC3339Nano),
	})
	rows := res["rows"].([]runtimesdk.SessionRow)
	if rows[0].SessionID != a {
		t.Fatalf("tie order first = %q want %q (id ascending)", rows[0].SessionID, a)
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func callHistory(t *testing.T, d *Driver, params map[string]any) map[string]any {
	t.Helper()
	out, err := d.handleHistory(context.Background(), "sessions.history", mustJSON(params))
	if err != nil {
		t.Fatalf("handleHistory: %v", err)
	}
	return out.(map[string]any)
}

func TestIdleProbeSeesLiveTurnBeforeTranscript(t *testing.T) {
	d, _ := newHandlerTestDriver(t)
	probe := func(want bool) {
		t.Helper()
		got, err := d.handlers()[runtimesdk.MethodRuntimeCheckIdle](context.Background(), runtimesdk.MethodRuntimeCheckIdle, nil)
		idle, ok := got.(map[string]bool)
		if err != nil || !ok || idle["idle"] != want {
			t.Fatalf("idle=%v err=%v want=%t", got, err, want)
		}
	}
	d.turns.register("working")
	probe(false)
	d.turns.complete("working")
	probe(true)
}

func TestIdleProbeRejectsUnreadableOwner(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	dir := filepath.Join(home, "thread-writer-locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unknown.owner.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := d.handleIdle(context.Background(), "", nil)
	if err != nil || out.(map[string]bool)["idle"] {
		t.Fatal("incomplete native evidence accepted")
	}
}

func TestIdleRowsRequireKnownStoppedSessions(t *testing.T) {
	if idleRows(nil) || !idleRows([]runtimesdk.SessionRow{}) {
		t.Fatal("missing and empty inventory are different")
	}
	for _, status := range []string{"idle", "offline", "done", "interrupted", "working", "blocked", "unknown", "future", ""} {
		row := runtimesdk.SessionRow{SessionID: "s", Status: status}
		want := status == "idle" || status == "offline" || status == "done" || status == "interrupted"
		if idleRows([]runtimesdk.SessionRow{row}) != want {
			t.Errorf("status %q", status)
		}
		row.Starting = true
		if idleRows([]runtimesdk.SessionRow{row}) {
			t.Errorf("accepted a launch in state %q", status)
		}
		row.Starting = false
		row.SessionID = ""
		if idleRows([]runtimesdk.SessionRow{row}) {
			t.Errorf("accepted a missing identity in state %q", status)
		}
	}
}

func TestHandleCloseRemovesAliasKeyedSessionAndWatch(t *testing.T) {
	d, _ := newHandlerTestDriver(t)
	const nodeSID = "node-alias-close"
	const threadID = "thread-canonical-close"

	d.identity.Bind(nodeSID, threadID, true, ownedStarted)
	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.owned = true
	d.mu.Unlock()
	d.watchMu.Lock()
	d.watches[nodeSID] = watchState{SinceSeq: 1}
	d.watchMu.Unlock()

	if _, err := d.handleClose(context.Background(), runtimesdk.MethodSessionClose, mustJSON(map[string]any{
		"session_id": threadID,
	})); err != nil {
		t.Fatalf("handleClose: %v", err)
	}

	d.mu.Lock()
	_, stillSession := d.sessions[nodeSID]
	d.mu.Unlock()
	if stillSession {
		t.Fatalf("handleClose by canonical thread id leaked alias-keyed session %q", nodeSID)
	}
	d.watchMu.Lock()
	_, stillWatched := d.watches[nodeSID]
	d.watchMu.Unlock()
	if stillWatched {
		t.Fatalf("handleClose by canonical thread id leaked alias-keyed watch %q", nodeSID)
	}
	rows, err := d.snapshotRows()
	if err != nil {
		t.Fatalf("snapshotRows: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("closed session still reported in snapshotRows: %+v", rows)
	}
}

func TestHandleCloseConcurrentWithAppThreadUpdateHasNoRace(t *testing.T) {
	for i := 0; i < 64; i++ {
		d, _ := newHandlerTestDriver(t)
		const nodeSID = "node-race"
		const threadID = "thread-race"
		d.identity.Bind(nodeSID, threadID, true, ownedStarted)
		st := d.stateFor(nodeSID)

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			// Mirrors tailDisk/handleModes updating AppThread on a resolved
			// sessionState under d.mu while handleClose runs concurrently.
			d.mu.Lock()
			if st.AppThread == "" {
				st.AppThread = threadID
			}
			d.mu.Unlock()
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = d.handleClose(context.Background(), runtimesdk.MethodSessionClose, mustJSON(map[string]any{
				"session_id": nodeSID,
			}))
		}()
		close(start)
		wg.Wait()
	}
}

func TestHandleSendResumesAndAdoptsDiscoveredOnDiskSession(t *testing.T) {
	home := t.TempDir()
	auditPath := filepath.Join(t.TempDir(), "fake-audit.jsonl")
	const threadID = "12121212-1212-4121-8121-121212121212"
	writeHandlerRollout(t, home, threadID, []string{
		metaLine(threadID),
		msgLine("user", "native prompt"),
		msgLine("assistant", "native reply"),
	}, time.Time{})

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	d, err := New(Config{
		Home: home,
		NewAppServer: func(ctx context.Context, events appserver.EventHandler, approval appserver.ApprovalHandler) (*apprun.Server, error) {
			return apprun.Start(ctx, apprun.Config{
				Bin:          exe,
				Args:         []string{"-test.run=^TestAppBridgeFakeAppHelper$"},
				Home:         home,
				Env:          []string{driverFakeAppEnv + "=1", "TRAEX_FAKE_AUDIT=" + auditPath},
				Stderr:       io.Discard,
				StartTimeout: 10 * time.Second,
				NewClient: func(tr appserver.Transport) *appserver.Client {
					return appserver.NewClient(tr,
						appserver.WithEventHandler(events),
						appserver.WithApprovalHandler(approval))
				},
			})
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Simulate the periodic watcher discovering the native rollout on disk,
	// which populates d.sessions[threadID] with owned=false before any send.
	sessions, err := d.store.Scan()
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	d.tailDisk(ctx, sessions)
	if d.resolveState(threadID) == nil {
		t.Fatal("expected tailDisk to create sessionState for discovered rollout")
	}
	if d.identity.IsOwned(threadID) {
		t.Fatal("discovered native session must start unowned")
	}

	// Preserve pre-send mode configuration (e.g., set via session.modes) across takeover.
	d.mu.Lock()
	d.resolveStateLocked(threadID).Mode = modeString("plan")
	d.mu.Unlock()

	if _, err := d.handleSend(ctx, runtimesdk.SendRequest{
		SessionID: threadID,
		Text:      "first persona message on discovered session",
	}); err != nil {
		t.Fatalf("first handleSend: %v", err)
	}
	if _, err := d.handleSend(ctx, runtimesdk.SendRequest{
		SessionID: threadID,
		Text:      "second persona message",
	}); err != nil {
		t.Fatalf("second handleSend: %v", err)
	}

	// Verify ownership takeover persisted.
	if !d.identity.IsOwned(threadID) {
		t.Fatal("handleSend on discovered session did not mark session owned (started_by_persona)")
	}

	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	type auditRec struct {
		Dir    string          `json:"dir"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	var methods []string
	var resumeCount int
	var firstTurnSandbox string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var rec auditRec
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.Dir != "in" {
			continue
		}
		methods = append(methods, rec.Method)
		if rec.Method == "thread/resume" {
			resumeCount++
		}
		if rec.Method == "turn/start" && firstTurnSandbox == "" {
			var p struct {
				SandboxPolicy *struct {
					Type string `json:"type"`
				} `json:"sandboxPolicy"`
			}
			_ = json.Unmarshal(rec.Params, &p)
			if p.SandboxPolicy != nil {
				firstTurnSandbox = p.SandboxPolicy.Type
			}
		}
	}
	if resumeCount != 1 {
		t.Fatalf("thread/resume count = %d, want 1 (methods=%v)", resumeCount, methods)
	}
	resumeIdx, turnIdx := -1, -1
	for i, m := range methods {
		if m == "thread/resume" && resumeIdx < 0 {
			resumeIdx = i
		}
		if m == "turn/start" && turnIdx < 0 {
			turnIdx = i
		}
	}
	if resumeIdx < 0 || turnIdx < 0 || resumeIdx > turnIdx {
		t.Fatalf("expected thread/resume before first turn/start; methods=%v", methods)
	}
	if firstTurnSandbox != "readOnly" {
		t.Fatalf("first turn sandboxPolicy = %q, want readOnly (pre-send mode lost)", firstTurnSandbox)
	}
}

func TestHandleStartFreshThreadPushesFirstTurnRolloutItems(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-start-fresh-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	node := fakenode.Start(t, fakenode.Options{Dir: sockDir})

	const resumedID = "66666666-7777-4888-8999-aaaaaaaaaaaa"
	writeHandlerRollout(t, home, resumedID, []string{
		metaLine(resumedID),
		`{"timestamp":"2026-12-21T09:00:01Z","type":"response_item","payload":{"type":"message","id":"hist-1","role":"user","content":[{"type":"input_text","text":"old prompt"}]}}`,
	}, time.Time{})

	d, err := New(Config{
		Home:         home,
		SocketPath:   node.SocketPath,
		PollInterval: time.Hour,
		NewAppServer: func(ctx context.Context, events appserver.EventHandler, approval appserver.ApprovalHandler) (*apprun.Server, error) {
			return startTestFakeApp(t, ctx, home, events, approval)
		},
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

	// 1. Fresh session.start (no Resume): rollout does not exist on disk yet.
	const freshSID = "node-fresh-start"
	if _, err := d.handleStart(ctx, runtimesdk.MethodSessionStart, mustJSON(map[string]any{
		"session_id": freshSID,
		"cwd":        home,
	})); err != nil {
		t.Fatalf("handleStart fresh: %v", err)
	}
	freshState := d.resolveState(freshSID)
	if freshState == nil {
		t.Fatal("expected state for freshly started session")
	}

	// Simulate the CLI creating the new rollout on disk during the first turn.
	const freshUUID = "77777777-8888-4999-8aaa-bbbbbbbbbbbb"
	writeHandlerRollout(t, home, freshUUID, []string{
		metaLine(freshUUID),
		`{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":"first-user","role":"user","content":[{"type":"input_text","text":"first prompt"}]}}`,
		`{"timestamp":"2026-12-21T10:00:02Z","type":"response_item","payload":{"type":"message","id":"first-reply","role":"assistant","content":[{"type":"output_text","text":"first reply"}]}}`,
	}, time.Time{})

	// First syncDisk after rollout creation must push seq 1..2 live instead of
	// silently seeding past them and returning without pushing.
	d.syncDisk(freshState, freshSID, freshUUID)

	// 2. Resumed session.start must still seed the pre-existing rollout and
	// avoid re-pushing historical items.
	const resumedSID = "node-resumed-start"
	if _, err := d.handleStart(ctx, runtimesdk.MethodSessionStart, mustJSON(map[string]any{
		"session_id": resumedSID,
		"cwd":        home,
		"resume":     resumedID,
	})); err != nil {
		t.Fatalf("handleStart resume: %v", err)
	}
	resumedState := d.resolveState(resumedSID)
	d.syncDisk(resumedState, resumedSID, resumedID)

	flushCtx, flushCancel := context.WithTimeout(ctx, 5*time.Second)
	defer flushCancel()
	if err := node.Call(flushCtx, "session.list", map[string]any{}, nil); err != nil {
		t.Fatalf("flush RPC: %v", err)
	}

	var freshPushed []runtimesdk.SessionItem
	var resumedPushed []runtimesdk.SessionItem
	for _, ev := range node.EventsNamed("session.items") {
		var batch runtimesdk.SessionItemsEvent
		if json.Unmarshal(ev.Params, &batch) != nil {
			continue
		}
		switch batch.SessionID {
		case freshSID:
			freshPushed = append(freshPushed, batch.Items...)
		case resumedSID:
			resumedPushed = append(resumedPushed, batch.Items...)
		}
	}

	if len(freshPushed) != 2 || freshPushed[0].ID != "first-user" || freshPushed[0].Seq != 1 ||
		freshPushed[1].ID != "first-reply" || freshPushed[1].Seq != 2 {
		t.Fatalf("fresh session pushed = %+v, want [(first-user,1), (first-reply,2)]", freshPushed)
	}
	if len(resumedPushed) != 0 {
		t.Fatalf("resumed session unexpectedly re-pushed historical items: %+v", resumedPushed)
	}
}

func TestHandleSendResumesThreadAfterAppServerRestart(t *testing.T) {
	home := t.TempDir()
	auditDir := t.TempDir()
	audit1 := filepath.Join(auditDir, "app1.jsonl")
	audit2 := filepath.Join(auditDir, "app2.jsonl")

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	var (
		spawnMu    sync.Mutex
		spawnCount int
		firstApp   *apprun.Server
	)
	d, err := New(Config{
		Home: home,
		NewAppServer: func(ctx context.Context, events appserver.EventHandler, approval appserver.ApprovalHandler) (*apprun.Server, error) {
			spawnMu.Lock()
			spawnCount++
			n := spawnCount
			spawnMu.Unlock()

			audit := audit1
			if n >= 2 {
				audit = audit2
			}
			app, err := apprun.Start(ctx, apprun.Config{
				Bin:          exe,
				Args:         []string{"-test.run=^TestAppBridgeFakeAppHelper$"},
				Home:         home,
				Env:          []string{driverFakeAppEnv + "=1", "TRAEX_FAKE_AUDIT=" + audit},
				Stderr:       io.Discard,
				StartTimeout: 10 * time.Second,
				NewClient: func(tr appserver.Transport) *appserver.Client {
					return appserver.NewClient(tr,
						appserver.WithEventHandler(events),
						appserver.WithApprovalHandler(approval))
				},
			})
			if err == nil && n == 1 {
				spawnMu.Lock()
				firstApp = app
				spawnMu.Unlock()
			}
			return app, err
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const nodeSID = "node-restart-session"
	if _, err := d.handleStart(ctx, runtimesdk.MethodSessionStart, mustJSON(map[string]any{
		"session_id":      nodeSID,
		"cwd":             home,
		"permission_mode": "plan",
	})); err != nil {
		t.Fatalf("handleStart: %v", err)
	}

	st := d.resolveState(nodeSID)
	if st == nil || st.AppThread == "" {
		t.Fatalf("expected started session state with AppThread, got %+v", st)
	}
	threadID := st.AppThread

	if _, err := d.handleSend(ctx, runtimesdk.SendRequest{
		SessionID: nodeSID,
		Text:      "turn 1 on first app-server",
	}); err != nil {
		t.Fatalf("turn 1 handleSend: %v", err)
	}

	// Simulate app-server crash/exit before the next send.
	spawnMu.Lock()
	app1 := firstApp
	spawnMu.Unlock()
	if app1 == nil {
		t.Fatal("first app-server was not recorded")
	}
	if err := app1.Close(); err != nil {
		t.Fatalf("close first app-server: %v", err)
	}
	if err := app1.WaitExit(5 * time.Second); err != nil {
		t.Fatalf("first app-server did not exit: %v", err)
	}

	// Next two sends run on the replacement app-server subprocess.
	if _, err := d.handleSend(ctx, runtimesdk.SendRequest{
		SessionID: nodeSID,
		Text:      "turn 2 after restart",
	}); err != nil {
		t.Fatalf("turn 2 handleSend after restart: %v", err)
	}
	if _, err := d.handleSend(ctx, runtimesdk.SendRequest{
		SessionID: nodeSID,
		Text:      "turn 3 on same replacement app-server",
	}); err != nil {
		t.Fatalf("turn 3 handleSend after restart: %v", err)
	}

	spawnMu.Lock()
	gotSpawns := spawnCount
	spawnMu.Unlock()
	if gotSpawns != 2 {
		t.Fatalf("app-server spawn count = %d, want 2", gotSpawns)
	}

	raw, err := os.ReadFile(audit2)
	if err != nil {
		t.Fatalf("read second app-server audit: %v", err)
	}
	type auditRec struct {
		Dir    string          `json:"dir"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	var methods []string
	var resumeCount int
	var resumedThreadID string
	var firstTurnSandbox string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var rec auditRec
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.Dir != "in" {
			continue
		}
		methods = append(methods, rec.Method)
		if rec.Method == "thread/resume" {
			resumeCount++
			var p struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(rec.Params, &p)
			resumedThreadID = p.ThreadID
		}
		if rec.Method == "turn/start" && firstTurnSandbox == "" {
			var p struct {
				SandboxPolicy *struct {
					Type string `json:"type"`
				} `json:"sandboxPolicy"`
			}
			_ = json.Unmarshal(rec.Params, &p)
			if p.SandboxPolicy != nil {
				firstTurnSandbox = p.SandboxPolicy.Type
			}
		}
	}

	if resumeCount != 1 {
		t.Fatalf("replacement app-server thread/resume count = %d, want 1 (methods=%v)", resumeCount, methods)
	}
	if resumedThreadID != threadID {
		t.Fatalf("replacement app-server resumed threadId = %q, want %q", resumedThreadID, threadID)
	}
	resumeIdx, turnIdx := -1, -1
	for i, m := range methods {
		if m == "thread/resume" && resumeIdx < 0 {
			resumeIdx = i
		}
		if m == "turn/start" && turnIdx < 0 {
			turnIdx = i
		}
	}
	if resumeIdx < 0 || turnIdx < 0 || resumeIdx > turnIdx {
		t.Fatalf("expected thread/resume before first turn/start on replacement app-server; methods=%v", methods)
	}
	if firstTurnSandbox != "readOnly" {
		t.Fatalf("post-restart turn sandboxPolicy = %q, want readOnly", firstTurnSandbox)
	}
}

func TestHandleModesResumesUnloadedThreadAndInheritsSettingsOnSend(t *testing.T) {
	home := t.TempDir()
	auditDir := t.TempDir()
	audit1 := filepath.Join(auditDir, "app1.jsonl")
	audit2 := filepath.Join(auditDir, "app2.jsonl")

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	var (
		spawnMu    sync.Mutex
		spawnCount int
		firstApp   *apprun.Server
	)
	d, err := New(Config{
		Home: home,
		NewAppServer: func(ctx context.Context, events appserver.EventHandler, approval appserver.ApprovalHandler) (*apprun.Server, error) {
			spawnMu.Lock()
			spawnCount++
			n := spawnCount
			spawnMu.Unlock()

			audit := audit1
			if n >= 2 {
				audit = audit2
			}
			app, err := apprun.Start(ctx, apprun.Config{
				Bin:          exe,
				Args:         []string{"-test.run=^TestAppBridgeFakeAppHelper$"},
				Home:         home,
				Env:          []string{driverFakeAppEnv + "=1", "TRAEX_FAKE_AUDIT=" + audit},
				Stderr:       io.Discard,
				StartTimeout: 10 * time.Second,
				NewClient: func(tr appserver.Transport) *appserver.Client {
					return appserver.NewClient(tr,
						appserver.WithEventHandler(events),
						appserver.WithApprovalHandler(approval))
				},
			})
			if err == nil && n == 1 {
				spawnMu.Lock()
				firstApp = app
				spawnMu.Unlock()
			}
			return app, err
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const nodeSID = "node-modes-restart"
	if _, err := d.handleStart(ctx, runtimesdk.MethodSessionStart, mustJSON(map[string]any{
		"session_id":      nodeSID,
		"cwd":             home,
		"permission_mode": "plan",
	})); err != nil {
		t.Fatalf("handleStart: %v", err)
	}

	// Simulate app-server crash/exit before session.modes runs.
	spawnMu.Lock()
	app1 := firstApp
	spawnMu.Unlock()
	if app1 == nil {
		t.Fatal("first app-server not recorded")
	}
	if err := app1.Close(); err != nil {
		t.Fatalf("close first app-server: %v", err)
	}
	if err := app1.WaitExit(5 * time.Second); err != nil {
		t.Fatalf("first app-server did not exit: %v", err)
	}

	// Switching model/effort after restart must resume the thread on app2 before thread/settings/update.
	if _, err := d.handleModes(ctx, runtimesdk.MethodSessionModes, mustJSON(map[string]any{
		"session_id":      nodeSID,
		"permission_mode": "auto",
		"model":           "gpt-5-codex",
		"effort":          "high",
	})); err != nil {
		t.Fatalf("handleModes model+effort: %v", err)
	}

	// Switching only permission_mode must not emit another thread/settings/update.
	if _, err := d.handleModes(ctx, runtimesdk.MethodSessionModes, mustJSON(map[string]any{
		"session_id":      nodeSID,
		"permission_mode": "plan",
	})); err != nil {
		t.Fatalf("handleModes permission_mode only: %v", err)
	}

	// Subsequent send without explicit model/effort must inherit st.Model and st.Effort.
	if _, err := d.handleSend(ctx, runtimesdk.SendRequest{
		SessionID: nodeSID,
		Text:      "turn inheriting model and effort",
	}); err != nil {
		t.Fatalf("handleSend: %v", err)
	}

	raw, err := os.ReadFile(audit2)
	if err != nil {
		t.Fatalf("read audit2: %v", err)
	}
	type auditRec struct {
		Dir    string          `json:"dir"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	var methods []string
	var resumeIdx, settingsIdx, settingsCount int
	resumeIdx, settingsIdx = -1, -1
	var turnModel, turnEffort, turnSandbox string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var rec auditRec
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.Dir != "in" {
			continue
		}
		methods = append(methods, rec.Method)
		switch rec.Method {
		case "thread/resume":
			if resumeIdx < 0 {
				resumeIdx = len(methods) - 1
			}
		case "thread/settings/update":
			settingsCount++
			if settingsIdx < 0 {
				settingsIdx = len(methods) - 1
			}
		case "turn/start":
			var p struct {
				Model         string `json:"model"`
				Effort        string `json:"effort"`
				SandboxPolicy *struct {
					Type string `json:"type"`
				} `json:"sandboxPolicy"`
			}
			_ = json.Unmarshal(rec.Params, &p)
			turnModel = p.Model
			turnEffort = p.Effort
			if p.SandboxPolicy != nil {
				turnSandbox = p.SandboxPolicy.Type
			}
		}
	}

	if resumeIdx < 0 || settingsIdx < 0 || resumeIdx > settingsIdx {
		t.Fatalf("expected thread/resume before thread/settings/update on replacement app-server; methods=%v", methods)
	}
	if settingsCount != 1 {
		t.Fatalf("thread/settings/update count = %d, want 1 (permission_mode-only call should not emit settings update); methods=%v", settingsCount, methods)
	}
	if turnModel != "gpt-5-codex" || turnEffort != "high" || turnSandbox != "readOnly" {
		t.Fatalf("turn/start params = (model=%q effort=%q sandbox=%q), want (gpt-5-codex, high, readOnly)", turnModel, turnEffort, turnSandbox)
	}
}

func TestHandleModesDoesNotMutateOrLeakStateOnRPCFailure(t *testing.T) {
	home := t.TempDir()
	d, err := New(Config{
		Home: home,
		NewAppServer: func(context.Context, appserver.EventHandler, appserver.ApprovalHandler) (*apprun.Server, error) {
			return nil, io.ErrUnexpectedEOF
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	// 1. Failing handleModes for an unknown session must not leak a phantom sessionState.
	if _, err := d.handleModes(context.Background(), runtimesdk.MethodSessionModes, mustJSON(map[string]any{
		"session_id": "ghost-session",
		"model":      "gpt-5",
		"effort":     "high",
	})); err == nil {
		t.Fatal("expected handleModes error when app-server is unavailable")
	}
	if st := d.resolveState("ghost-session"); st != nil {
		t.Fatalf("failed handleModes leaked phantom sessionState: %+v", st)
	}

	// 2. Failing handleModes for an existing session must preserve previous Mode/Model/Effort.
	st := d.stateFor("existing-session")
	d.mu.Lock()
	st.AppThread = "thread-existing"
	st.Mode = "plan"
	st.Model = "old-model"
	st.Effort = "low"
	d.mu.Unlock()

	if _, err := d.handleModes(context.Background(), runtimesdk.MethodSessionModes, mustJSON(map[string]any{
		"session_id":      "existing-session",
		"permission_mode": "auto",
		"model":           "new-model",
		"effort":          "high",
	})); err == nil {
		t.Fatal("expected handleModes error when app-server is unavailable")
	}
	d.mu.Lock()
	gotMode, gotModel, gotEffort := st.Mode, st.Model, st.Effort
	d.mu.Unlock()
	if gotMode != "plan" || gotModel != "old-model" || gotEffort != "low" {
		t.Fatalf("failed handleModes mutated session state to (mode=%q model=%q effort=%q), want (plan, old-model, low)", gotMode, gotModel, gotEffort)
	}
}

func TestHandleWatchResetsOnHistoryChangeAndSkipsEmptyIdleBatch(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-watch-hist-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	node := fakenode.Start(t, fakenode.Options{Dir: sockDir})

	const (
		threadID = "12121212-3434-4567-89ab-cdef01234567"
		nodeSID  = "node-watch-history"
	)
	day := filepath.Join(home, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+threadID+".jsonl")
	origBody := metaLine(threadID) + "\n" +
		`{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":"orig-1","role":"user","content":[{"type":"input_text","text":"first"}]}}` + "\n" +
		`{"timestamp":"2026-12-21T10:00:02Z","type":"response_item","payload":{"type":"message","id":"orig-2","role":"assistant","content":[{"type":"output_text","text":"second"}]}}` + "\n"
	if err := os.WriteFile(rolloutPath, []byte(origBody), 0o644); err != nil {
		t.Fatal(err)
	}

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
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)

	collectEvents := func() []watchItemsEvent {
		t.Helper()
		flushCtx, flushCancel := context.WithTimeout(ctx, 5*time.Second)
		defer flushCancel()
		if err := node.Call(flushCtx, "session.list", map[string]any{}, nil); err != nil {
			t.Fatalf("session.list flush: %v", err)
		}
		var out []watchItemsEvent
		for _, ev := range node.EventsNamed(runtimesdk.EventSessionItems) {
			var parsed watchItemsEvent
			if json.Unmarshal(ev.Params, &parsed) == nil && parsed.SessionID == nodeSID {
				out = append(out, parsed)
			}
		}
		return out
	}

	h0 := traexstore.HistoryToken(rolloutPath)
	if h0 == "" {
		t.Fatal("initial history token is empty")
	}

	// 1. Unchanged idle watch (since_seq == to_seq == 2, same history) must emit no empty batch.
	callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
	defer callCancel()
	if err := node.Call(callCtx, runtimesdk.MethodSessionWatch, map[string]any{
		"session_id": nodeSID,
		"since_seq":  2,
		"history":    h0,
	}, nil); err != nil {
		t.Fatalf("idle session.watch: %v", err)
	}
	if evs := collectEvents(); len(evs) != 0 {
		t.Fatalf("idle watch emitted %d empty session.items batch(es), want 0: %+v", len(evs), evs)
	}

	// 2. Atomically rewrite the rollout to a same-length new generation (2 items).
	// Reconnecting watch with the old history token must reset from from_seq:0.
	rewrittenBody := metaLine(threadID) + "\n" +
		`{"timestamp":"2026-12-21T10:05:01Z","type":"response_item","payload":{"type":"message","id":"rewritten-1","role":"user","content":[{"type":"input_text","text":"fresh prompt"}]}}` + "\n" +
		`{"timestamp":"2026-12-21T10:05:02Z","type":"response_item","payload":{"type":"message","id":"rewritten-2","role":"assistant","content":[{"type":"output_text","text":"fresh reply"}]}}` + "\n"
	tmpPath := rolloutPath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(rewrittenBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpPath, rolloutPath); err != nil {
		t.Fatal(err)
	}

	if err := node.Call(callCtx, runtimesdk.MethodSessionWatch, map[string]any{
		"session_id": nodeSID,
		"since_seq":  2,
		"history":    h0,
	}, nil); err != nil {
		t.Fatalf("post-rewrite session.watch: %v", err)
	}
	evs := collectEvents()
	if len(evs) != 1 {
		t.Fatalf("post-rewrite watch emitted %d batches, want 1: %+v", len(evs), evs)
	}
	reset := evs[0]
	if reset.History == "" || reset.History == h0 {
		t.Fatalf("reset history = %q, want distinct from %q", reset.History, h0)
	}
	if reset.FromSeq == nil || *reset.FromSeq != 0 {
		t.Fatalf("reset from_seq = %v, want 0", reset.FromSeq)
	}
	if reset.ToSeq != 2 || len(reset.Items) != 2 ||
		reset.Items[0].ID != "rewritten-1" || reset.Items[0].Seq != 1 ||
		reset.Items[1].ID != "rewritten-2" || reset.Items[1].Seq != 2 {
		t.Fatalf("reset batch = %+v, want [(rewritten-1,1), (rewritten-2,2)] with ToSeq=2", reset)
	}

	// 3. Rewind with same history (since_seq=5 > to_seq=2) must still emit an
	// empty rewind notification keeping positive from_seq=5 and to_seq=2.
	h1 := reset.History
	if err := node.Call(callCtx, runtimesdk.MethodSessionWatch, map[string]any{
		"session_id": nodeSID,
		"since_seq":  5,
		"history":    h1,
	}, nil); err != nil {
		t.Fatalf("rewind session.watch: %v", err)
	}
	evs = collectEvents()
	if len(evs) != 2 {
		t.Fatalf("after rewind watch emitted %d total batches, want 2: %+v", len(evs), evs)
	}
	rewind := evs[1]
	if rewind.History != h1 || rewind.FromSeq == nil || *rewind.FromSeq != 5 || rewind.ToSeq != 2 || len(rewind.Items) != 0 {
		t.Fatalf("rewind batch = %+v, want empty items with history=%q from_seq=5 to_seq=2", rewind, h1)
	}
}

func TestHandleCloseSettlesActiveTurnAndForgetsAliasedThread(t *testing.T) {
	d, _ := newHandlerTestDriver(t)
	const (
		nodeSID  = "node-close-active"
		threadID = "thread-close-active"
		turnID   = "turn-close-active"
	)
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)
	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.turnID = turnID
	d.mu.Unlock()
	d.turns.register(turnID)

	idleBefore, err := d.handleIdle(context.Background(), runtimesdk.MethodRuntimeCheckIdle, nil)
	if err != nil {
		t.Fatalf("handleIdle before close: %v", err)
	}
	if idleBefore.(map[string]bool)["idle"] {
		t.Fatal("expected idle=false while turn is active")
	}

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer waitCancel()
	waitDone := make(chan bool, 1)
	go func() {
		waitDone <- d.turns.wait(waitCtx, turnID)
	}()

	if _, err := d.handleClose(context.Background(), runtimesdk.MethodSessionClose, mustJSON(map[string]any{
		"session_id": nodeSID,
	})); err != nil {
		t.Fatalf("handleClose: %v", err)
	}

	if settled := <-waitDone; !settled {
		t.Fatal("concurrent waiter on active turn did not settle on session.close")
	}
	idleAfter, err := d.handleIdle(context.Background(), runtimesdk.MethodRuntimeCheckIdle, nil)
	if err != nil {
		t.Fatalf("handleIdle after close: %v", err)
	}
	if !idleAfter.(map[string]bool)["idle"] {
		t.Fatalf("expected idle=true after closing the only active session, got %+v", idleAfter)
	}

	// Closing an aliased session without cached sessionState must still resolve
	// its canonical thread and forget it from turnTracker.
	const (
		aliasSID  = "node-close-alias"
		aliasTID  = "thread-close-alias"
		activeGen = uint64(7)
	)
	d.identity.Bind(aliasSID, aliasTID, true, ownedStarted)
	d.turns.markThreadLoaded(activeGen, aliasTID)
	if !d.turns.isThreadLoaded(activeGen, aliasTID) {
		t.Fatal("precondition: aliased thread should be marked loaded")
	}
	if _, err := d.handleClose(context.Background(), runtimesdk.MethodSessionClose, mustJSON(map[string]any{
		"session_id": aliasSID,
	})); err != nil {
		t.Fatalf("handleClose(alias): %v", err)
	}
	if d.turns.isThreadLoaded(activeGen, aliasTID) {
		t.Fatal("handleClose did not resolve and forget aliased thread when sessionState was absent")
	}
}
