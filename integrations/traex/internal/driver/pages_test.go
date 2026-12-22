package driver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/fakenode"
	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

func TestReadSessionPageMergesLiveTailWhenRolloutHasOnlySessionMeta(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	const (
		threadID = "11111111-aaaa-4bbb-8ccc-222222222222"
		nodeSID  = "node-meta-only"
	)
	writeHandlerRollout(t, home, threadID, []string{metaLine(threadID)}, time.Time{})
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)

	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.log = []runtimesdk.SessionItem{
		{ID: "asst-1", Seq: 1, Kind: "text", Role: "assistant", Text: "live reply before flush"},
		{ID: "turn:t1", Seq: 2, Kind: "turn_end", Role: "system"},
	}
	d.mu.Unlock()

	page, history, committedToSeq, err := d.readSessionPage(nodeSID, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("readSessionPage: %v", err)
	}
	if history == "" {
		t.Fatal("expected rollout history token to be preserved")
	}
	if committedToSeq == nil || *committedToSeq != 0 {
		t.Fatalf("committedToSeq = %v, want 0", committedToSeq)
	}
	if len(page.Items) != 2 || page.ToSeq != 2 {
		t.Fatalf("page = %d items ToSeq=%d, want 2 items ToSeq=2 (%+v)", len(page.Items), page.ToSeq, page.Items)
	}
	if page.Items[0].ID != "asst-1" || page.Items[1].ID != "turn:t1" {
		t.Fatalf("unexpected items: %+v", page.Items)
	}
	resp := itemsResponse(page, history, committedToSeq, itemsParams{SessionID: nodeSID})
	if got, ok := resp["committed_to_seq"]; !ok || got != int64(0) {
		t.Fatalf("itemsResponse committed_to_seq = %v (present=%v), want 0", got, ok)
	}
}

func TestReadSessionPageMergesUnflushedLiveTailBeyondDiskRollout(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	const (
		threadID = "33333333-aaaa-4bbb-8ccc-444444444444"
		nodeSID  = "node-disk-lag"
	)
	day := filepath.Join(home, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+threadID+".jsonl")
	userLine := `{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":"user-1","role":"user","content":[{"type":"input_text","text":"hello"}]}}` + "\n"
	if err := os.WriteFile(rolloutPath, []byte(metaLine(threadID)+"\n"+userLine), 0o644); err != nil {
		t.Fatal(err)
	}
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)

	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.log = []runtimesdk.SessionItem{
		{ID: "asst-2", Seq: 2, Kind: "text", Role: "assistant", Text: "live reply"},
		{ID: "turn:t1", Seq: 3, Kind: "turn_end", Role: "system"},
	}
	d.mu.Unlock()

	// Default backward read must include disk seq 1 plus live seq 2..3 and committed_to_seq=1.
	page, history, committed, err := d.readSessionPage(nodeSID, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("readSessionPage default: %v", err)
	}
	if history == "" {
		t.Fatal("expected rollout history token")
	}
	if committed == nil || *committed != 1 {
		t.Fatalf("default committed = %v, want 1", committed)
	}
	if len(page.Items) != 3 || page.ToSeq != 3 {
		t.Fatalf("default page = %d items ToSeq=%d, want 3 items ToSeq=3 (%+v)", len(page.Items), page.ToSeq, page.Items)
	}
	if page.Items[0].ID != "user-1" || page.Items[1].ID != "asst-2" || page.Items[2].ID != "turn:t1" {
		t.Fatalf("default items = %+v", page.Items)
	}

	// Forward catch-up (after_seq=1, as used by session.watch backfill) must see seq 2..3 and committed=1.
	after := int64(1)
	catchUp, _, catchUpCommitted, err := d.readSessionPage(nodeSID, traexstore.PageParams{AfterSeq: &after})
	if err != nil {
		t.Fatalf("readSessionPage after_seq=1: %v", err)
	}
	if catchUpCommitted == nil || *catchUpCommitted != 1 {
		t.Fatalf("after_seq=1 committed = %v, want 1", catchUpCommitted)
	}
	if len(catchUp.Items) != 2 || catchUp.ToSeq != 3 {
		t.Fatalf("after_seq=1 page = %d items ToSeq=%d, want 2 items ToSeq=3 (%+v)", len(catchUp.Items), catchUp.ToSeq, catchUp.Items)
	}
	if catchUp.Items[0].ID != "asst-2" || catchUp.Items[1].ID != "turn:t1" {
		t.Fatalf("after_seq=1 items = %+v", catchUp.Items)
	}

	// Ranged reads (before_seq / through_seq) omit committed_to_seq.
	_, _, rangedCommitted, err := d.readSessionPage(nodeSID, traexstore.PageParams{BeforeSeq: 3})
	if err != nil {
		t.Fatalf("readSessionPage before_seq=3: %v", err)
	}
	if rangedCommitted != nil {
		t.Fatalf("before_seq committed = %v, want nil", *rangedCommitted)
	}

	// Once asst-2 flushes to disk, merging must not duplicate it while still
	// appending the not-yet-flushed turn:t1 marker and advancing committed_to_seq to 2.
	asstLine := `{"timestamp":"2026-12-21T10:00:02Z","type":"response_item","payload":{"type":"message","id":"asst-2","role":"assistant","content":[{"type":"output_text","text":"live reply"}]}}` + "\n"
	f, err := os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(asstLine); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	flushed, _, flushedCommitted, err := d.readSessionPage(nodeSID, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("readSessionPage after partial flush: %v", err)
	}
	if flushedCommitted == nil || *flushedCommitted != 2 {
		t.Fatalf("after partial flush committed = %v, want 2", flushedCommitted)
	}
	if len(flushed.Items) != 3 || flushed.ToSeq != 3 {
		t.Fatalf("flushed page = %d items ToSeq=%d, want 3 items ToSeq=3 (%+v)", len(flushed.Items), flushed.ToSeq, flushed.Items)
	}
	if flushed.Items[0].ID != "user-1" || flushed.Items[1].ID != "asst-2" || flushed.Items[2].ID != "turn:t1" {
		t.Fatalf("flushed items = %+v", flushed.Items)
	}

	// Once turn:t1 also flushes, committed_to_seq clears (nil / omitted).
	turnLine := `{"timestamp":"2026-12-21T10:00:03Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}` + "\n"
	f, err = os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(turnLine); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	graduated, gradHistory, gradCommitted, err := d.readSessionPage(nodeSID, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("readSessionPage after full flush: %v", err)
	}
	if gradCommitted != nil {
		t.Fatalf("after full flush committed = %v, want nil", *gradCommitted)
	}
	resp := itemsResponse(graduated, gradHistory, gradCommitted, itemsParams{SessionID: nodeSID})
	if _, exists := resp["committed_to_seq"]; exists {
		t.Fatalf("graduated itemsResponse must omit committed_to_seq: %+v", resp)
	}
}

func TestReadSessionPageRebasesLiveItemsWhenDelayedDiskFlushClaimsLowSeq(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	const (
		threadID = "55555555-aaaa-4bbb-8ccc-666666666666"
		nodeSID  = "node-delayed-user-flush"
	)
	day := filepath.Join(home, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+threadID+".jsonl")
	// Rollout starts with only session_meta; live assistant reply gets seq 1 first.
	if err := os.WriteFile(rolloutPath, []byte(metaLine(threadID)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)

	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.log = []runtimesdk.SessionItem{
		{ID: "asst-1", Seq: 1, Kind: "text", Role: "assistant", Text: "live reply allocated seq 1"},
		{ID: "turn:t1", Seq: 2, Kind: "turn_end", Role: "system"},
	}
	d.mu.Unlock()

	// Delayed user prompt + tool call flush to disk at canonical seq 1 and 2
	// while asst-1 (live seq 1) and turn:t1 (live seq 2) are still un-flushed.
	userLine := `{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":"user-1","role":"user","content":[{"type":"input_text","text":"delayed prompt"}]}}` + "\n"
	toolLine := `{"timestamp":"2026-12-21T10:00:02Z","type":"response_item","payload":{"type":"function_call","id":"tool-1","name":"shell","call_id":"call-1","arguments":"{}"}}` + "\n"
	f, err := os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(userLine + toolLine); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	page, history, committed, err := d.readSessionPage(nodeSID, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("readSessionPage: %v", err)
	}
	if history == "" {
		t.Fatal("expected history token")
	}
	if committed == nil || *committed != 2 {
		t.Fatalf("committed = %v, want 2", committed)
	}
	if len(page.Items) != 4 || page.ToSeq != 4 {
		t.Fatalf("page = %d items ToSeq=%d, want 4 items ToSeq=4 (%+v)", len(page.Items), page.ToSeq, page.Items)
	}
	want := []struct {
		id  string
		seq int64
	}{
		{"user-1", 1},
		{"tool-1", 2},
		{"asst-1", 3},
		{"turn:t1", 4},
	}
	for i, w := range want {
		if page.Items[i].ID != w.id || page.Items[i].Seq != w.seq {
			t.Fatalf("items[%d] = (%q, seq %d), want (%q, seq %d); all=%+v",
				i, page.Items[i].ID, page.Items[i].Seq, w.id, w.seq, page.Items)
		}
	}
}

func TestBackfillWatchReportsCommittedToSeqForLiveTail(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-pages-watch-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	node := fakenode.Start(t, fakenode.Options{Dir: sockDir})

	const (
		threadID = "77777777-aaaa-4bbb-8ccc-888888888888"
		nodeSID  = "node-watch-committed"
	)
	day := filepath.Join(home, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+threadID+".jsonl")
	userLine := `{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":"user-1","role":"user","content":[{"type":"input_text","text":"hi"}]}}` + "\n"
	if err := os.WriteFile(rolloutPath, []byte(metaLine(threadID)+"\n"+userLine), 0o644); err != nil {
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
	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.log = []runtimesdk.SessionItem{
		{ID: "asst-live", Seq: 1, Kind: "text", Role: "assistant", Text: "streaming reply"},
	}
	d.mu.Unlock()

	callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
	defer callCancel()
	if err := node.Call(callCtx, runtimesdk.MethodSessionWatch, map[string]any{
		"session_id": nodeSID,
		"since_seq":  1,
	}, nil); err != nil {
		t.Fatalf("session.watch: %v", err)
	}
	// Flush ordered stream so session.items notification is observed.
	if err := node.Call(callCtx, "session.list", map[string]any{}, nil); err != nil {
		t.Fatalf("session.list flush: %v", err)
	}

	var got *watchItemsEvent
	for _, ev := range node.EventsNamed(runtimesdk.EventSessionItems) {
		var parsed watchItemsEvent
		if json.Unmarshal(ev.Params, &parsed) == nil && parsed.SessionID == nodeSID {
			got = &parsed
		}
	}
	if got == nil {
		t.Fatal("expected watch backfill session.items event")
	}
	if got.CommittedToSeq == nil || *got.CommittedToSeq != 1 {
		t.Fatalf("watch backfill committed_to_seq = %v, want 1", got.CommittedToSeq)
	}
	if got.ToSeq != 2 || len(got.Items) != 1 || got.Items[0].ID != "asst-live" || got.Items[0].Seq != 2 {
		t.Fatalf("watch backfill event = %+v, want ToSeq=2 with [asst-live seq 2]", got)
	}
}

func TestReadSessionPageDiscardsStaleLiveTailAfterRolloutRewrite(t *testing.T) {
	cases := []struct {
		name    string
		rewrite func(t *testing.T, path, content string)
	}{
		{
			name: "truncation",
			rewrite: func(t *testing.T, path, content string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "in-place prefix rewrite",
			rewrite: func(t *testing.T, path, content string) {
				t.Helper()
				// Write same-or-larger content with altered prefix in place (same inode).
				f, err := os.OpenFile(path, os.O_WRONLY, 0o644)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.WriteAt([]byte(content), 0); err != nil {
					_ = f.Close()
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "atomic replacement",
			rewrite: func(t *testing.T, path, content string) {
				t.Helper()
				tmp := path + ".tmp"
				if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(tmp, path); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			d, err := New(Config{Home: home, PollInterval: time.Hour})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			threadID := "99999999-aaaa-4bbb-8ccc-00000000000" + string(rune('1'+i))
			nodeSID := "node-rewrite-" + tc.name

			day := filepath.Join(home, "sessions", "2026", "12", "21")
			if err := os.MkdirAll(day, 0o755); err != nil {
				t.Fatal(err)
			}
			rolloutPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+threadID+".jsonl")
			origUser := `{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":"orig-1","role":"user","content":[{"type":"input_text","text":"original long prompt that will be replaced when rewritten"}]}}` + "\n"
			if err := os.WriteFile(rolloutPath, []byte(metaLine(threadID)+"\n"+origUser), 0o644); err != nil {
				t.Fatal(err)
			}
			d.identity.Bind(nodeSID, threadID, true, ownedStarted)

			st := d.stateFor(nodeSID)
			d.mu.Lock()
			st.AppThread = threadID
			d.mu.Unlock()
			// Record live item against initial rollout generation (without any
			// prior readSessionPage call) so st.logHistory captures h0 directly.
			h0 := traexstore.HistoryToken(rolloutPath)
			d.emitLiveItem(nodeSID, runtimesdk.SessionItem{
				ID: "stale-live-reply", Kind: "text", Role: "assistant", Text: "pre-rewrite live reply",
			})

			// Rewrite the rollout into a new source generation before reading.
			rewrittenUser := `{"timestamp":"2026-12-21T10:05:00Z","type":"response_item","payload":{"type":"message","id":"rewritten-1","role":"user","content":[{"type":"input_text","text":"fresh rewritten prompt"}]}}` + "\n"
			rewrittenContent := metaLine(threadID) + "\n" + rewrittenUser
			if tc.name == "in-place prefix rewrite" {
				// Ensure the in-place write covers the full prior length so no trailing bytes remain.
				rewrittenUser = `{"timestamp":"2026-12-21T10:05:00Z","type":"response_item","payload":{"type":"message","id":"rewritten-1","role":"user","content":[{"type":"input_text","text":"fresh rewritten prompt that is even longer than the original prompt on disk"}]}}` + "\n"
				rewrittenContent = metaLine(threadID) + "\n" + rewrittenUser
			}
			tc.rewrite(t, rolloutPath, rewrittenContent)

			afterPage, h1, afterCommitted, err := d.readSessionPage(nodeSID, traexstore.PageParams{})
			if err != nil {
				t.Fatalf("readSessionPage after rewrite: %v", err)
			}
			if h1 == "" || h1 == h0 {
				t.Fatalf("history token did not advance: h0=%q h1=%q", h0, h1)
			}
			if afterCommitted != nil {
				t.Fatalf("after rewrite committed = %v, want nil", *afterCommitted)
			}
			if len(afterPage.Items) != 1 || afterPage.Items[0].ID != "rewritten-1" || afterPage.ToSeq != 1 {
				t.Fatalf("stale pre-rewrite live item survived rewrite: %+v", afterPage.Items)
			}
		})
	}
}
