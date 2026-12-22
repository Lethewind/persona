package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// writeH2Fixture creates a small synthetic English KB fixture with one allowed-source chat
// (two days, one already Done-covered) and one disallowed-source chat.
func writeH2Fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mkChat := func(id, source, lastAt string, days map[string]string) {
		dir := filepath.Join(root, "chats", id)
		if err := os.MkdirAll(filepath.Join(dir, "messages"), 0o700); err != nil {
			t.Fatal(err)
		}
		messageCounts := map[string]int{"h2-open-dm": 3, "h2-lark-dm": 1}
		meta := `{"source":"` + source + `","kind":"dm","name":"Synthetic ` + id + `","messages":` +
			strconv.Itoa(messageCounts[id]) + `,"last_at":"` + lastAt + `"}`
		if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o600); err != nil {
			t.Fatal(err)
		}
		for day, content := range days {
			if err := os.WriteFile(filepath.Join(dir, "messages", day+".md"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	mkChat("h2-open-dm", "openwechat", "2025-06-15T10:00:00Z", map[string]string{
		"2025-06-14": "- 09:00 SynthPol: Older imported message\n",
		"2025-06-15": "- 09:00 SynthPol: Newer imported message\n- 09:01 Rho: Reply\n",
	})
	mkChat("h2-lark-dm", "lark", "2025-06-10T09:00:00Z", map[string]string{
		"2025-06-10": "- 10:00 Comet: Out-of-scope source day\n",
	})
	return root
}

// newH2TestApp builds an app backed by the synthetic fixture and a temp store, with the
// History Lane config block set according to the arguments (budgets unlimited for tests).
func newH2TestApp(t *testing.T, enabled bool, sources []string) (*app, *store.Store) {
	t.Helper()
	fx, err := kbsrc.LoadFixture(writeH2Fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.Mode = "shadow"
	cfg.HistoryLane.Enabled = enabled
	cfg.HistoryLane.Shadow = true
	cfg.HistoryLane.Sources = sources
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"
	cfg.HistoryLane.MaxBytesPerNight = 0
	cfg.HistoryLane.MaxDaysPerNight = 0
	now := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }}
	a.openLedger(st.Dir)
	t.Cleanup(a.Close)
	return a, st
}

func h2EventRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHistoryKBChangedDirtyWiringAndDiscoverLoop(t *testing.T) {
	a, st := newH2TestApp(t, true, []string{"openwechat"})
	ctx := t.Context()

	// A completed daily Done record covers h2-open-dm's older day (Unit.Ref prefix form).
	st.PutDone(&store.Done{Key: "h2-done-0614", Step: "daily", Chat: "chats/h2-open-dm", Day: "2025-06-14", At: "2026-11-01T00:00:00Z", Prompt: "test"})

	// Source-less chat events are recorded conservatively (discovery re-filters via meta).
	if _, err := a.event(ctx, "kb.changed", h2EventRaw(t, wire.KBChangedEvent{Kind: "chats", ID: "h2-open-dm", What: "messages"})); err != nil {
		t.Fatal(err)
	}
	if _, err := a.event(ctx, "kb.changed", h2EventRaw(t, wire.KBChangedEvent{Kind: "chats", ID: "h2-lark-dm", What: "messages"})); err != nil {
		t.Fatal(err)
	}
	// An event carrying a disallowed source is filtered at event time.
	if _, err := a.event(ctx, "kb.changed", h2EventRaw(t, map[string]any{
		"kind": "chats", "id": "h2-mail-dm", "what": "messages", "source": "mail",
	})); err != nil {
		t.Fatal(err)
	}

	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := hs.DirtySet().Merged()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := merged["h2-open-dm"]; !ok {
		t.Errorf("dirty set missing h2-open-dm: %+v", merged)
	}
	if _, ok := merged["h2-lark-dm"]; !ok {
		t.Errorf("source-less event must be recorded for meta re-filter: %+v", merged)
	}
	if _, ok := merged["h2-mail-dm"]; ok {
		t.Errorf("event-time source filter must drop disallowed source: %+v", merged)
	}

	rep, err := a.RunHistoryDiscover(ctx)
	if err != nil {
		t.Fatalf("RunHistoryDiscover: %v", err)
	}
	if rep.ListedChats != 2 {
		t.Errorf("ListedChats = %d, want 2", rep.ListedChats)
	}
	if rep.DirtyIDs != 2 || rep.SourceSkipped != 1 {
		t.Errorf("dirty=%d sourceSkipped=%d", rep.DirtyIDs, rep.SourceSkipped)
	}
	if rep.ChatsLocated != 1 || rep.NewDays != 2 || rep.BootstrapSkipped != 1 || rep.Enqueued != 1 {
		t.Errorf("discover counts: located=%d new=%d bootstrap=%d enqueued=%d",
			rep.ChatsLocated, rep.NewDays, rep.BootstrapSkipped, rep.Enqueued)
	}
	if rep.QueuePending != 1 || rep.BudgetTruncated {
		t.Errorf("pending=%d truncated=%v", rep.QueuePending, rep.BudgetTruncated)
	}

	q := history.NewTypedQueue(hs.QueueLog())
	pending, err := q.DequeueBatch(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("queue pending = %d, want 1", len(pending))
	}
	item := pending[0]
	if item.Chat != "h2-open-dm" || item.Day != "2025-06-15" || item.Era != history.EraHistory || item.Source != "openwechat" {
		t.Fatalf("unexpected queue item: %+v", item)
	}

	wms, err := hs.Watermarks().Load()
	if err != nil {
		t.Fatal(err)
	}
	if wm, ok := wms["h2-open-dm"]; !ok || wm.Messages != 3 {
		t.Fatalf("watermark for h2-open-dm wrong: %+v ok=%v", wm, ok)
	}
	if wm, ok := wms["h2-lark-dm"]; !ok || wm.Source != "lark" || wm.Scanned || wm.Messages != 0 {
		t.Fatalf("source-skipped chat must get a lightweight Scanned=false marker: %+v ok=%v", wm, ok)
	}
	mergedAfter, _ := hs.DirtySet().Merged()
	if len(mergedAfter) != 0 {
		t.Fatalf("dirty set should be compacted empty: %+v", mergedAfter)
	}

	// The existing recordings dirty path is untouched by the new branch.
	recEv := h2EventRaw(t, wire.KBChangedEvent{Kind: "recordings", ID: "rec-h2-1", What: "minutes_updated"})
	if _, err := a.event(ctx, "kb.changed", recEv); err != nil {
		t.Fatal(err)
	}
	reloaded, err := readState(filepath.Join(st.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.DirtyRecordings["rec-h2-1"] != "kb.changed:minutes_updated" {
		t.Fatalf("recordings dirty path regressed: %+v", reloaded.DirtyRecordings)
	}
}

func TestHistoryDirtyGatesAndDisabledZeroWrite(t *testing.T) {
	// Enabled app with a restricted source list: exercise the event-shape and source gates.
	a, st := newH2TestApp(t, true, []string{"openwechat"})
	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	ev := func(kind, what string) wire.KBChangedEvent {
		return wire.KBChangedEvent{Kind: kind, ID: "gate-chat", What: what}
	}
	a.noteHistoryDirty(ev("chats", "metadata"), "")     // not a message change
	a.noteHistoryDirty(ev("chats", "summary"), "")      // not a message change
	a.noteHistoryDirty(ev("docs", "messages"), "")      // wrong kind
	a.noteHistoryDirty(ev("chats", "messages"), "mail") // explicit source outside allow-list
	a.noteHistoryDirty(ev("chats", ""), "")             // empty what: accepted conservatively
	a.noteHistoryDirty(ev("chats", "messages"), "")     // normal message hint

	merged, err := hs.DirtySet().Merged()
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := merged["gate-chat"]
	if !ok {
		t.Fatalf("expected gate-chat hint from accepted events: %+v", merged)
	}
	if rec.What != "messages" {
		t.Fatalf("latest accepted what should be messages: %q", rec.What)
	}
	if len(merged) != 1 {
		t.Fatalf("only gate-chat may be present, got %+v", merged)
	}

	// With an empty source list every source is allowed (the default history_lane shape).
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.HistoryLane.Sources = nil
	})
	a.noteHistoryDirty(ev("chats", "messages"), "any-source")
	merged, _ = hs.DirtySet().Merged()
	if rec := merged["gate-chat"]; rec.Source != "any-source" {
		t.Fatalf("nil source list must allow every source, got record %+v", rec)
	}

	// Disabled default app: a chats event must create no history sidecar at all.
	off, offSt := toolApp(t)
	raw := h2EventRaw(t, wire.KBChangedEvent{Kind: "chats", ID: "should-not-write", What: "messages"})
	if _, err := off.event(t.Context(), "kb.changed", raw); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(offSt.Dir, "history")); !os.IsNotExist(err) {
		t.Fatalf("disabled lane must create no history directory, stat err=%v", err)
	}
}
