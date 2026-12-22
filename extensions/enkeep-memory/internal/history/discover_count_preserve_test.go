package history

import (
	"context"
	"testing"
	"time"
)

func TestRunDiscoverUnchangedMetadataPreservesCountReconciliation(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	store := h2TestStore(t)
	const id = "florist-weekly-count-guard"
	lastAt := time.Date(2025, 5, 5, 9, 0, 0, 0, time.UTC)
	kb.chats = []KBChat{{ID: id, Source: "florist", Updated: lastAt}}
	kb.metas[id] = KBMeta{ID: id, Source: "florist", Messages: 5, LastAt: lastAt}
	kb.setChain(id, map[string][]string{
		"2025-05-01": {"09:00 Florist: lily batch 1"},
		"2025-05-02": {"09:00 Florist: lily batch 2"},
		"2025-05-03": {"09:00 Florist: lily batch 3"},
		"2025-05-04": {"09:00 Florist: lily batch 4"},
		"2025-05-05": {"09:00 Florist: lily batch 5"},
	})

	cfg0 := DiscoverConfig{Now: t0, DayLoc: time.UTC, Horizon: "2026-03-01", BatchID: "count-guard-init", SourceAllowed: allowAllSources}
	rep0, err := RunDiscover(context.Background(), DiscoverDeps{KB: kb, Store: store, Config: cfg0})
	if err != nil || rep0.ChatsLocated != 1 {
		t.Fatalf("initial full discovery failed: err=%v rep=%+v", err, rep0)
	}

	t1 := t0.Add(time.Hour)
	if err := store.DirtySet().Append(DirtyRecord{Chat: id, SeenAt: t1.UTC().Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	cfg1 := DiscoverConfig{Now: t1, DayLoc: time.UTC, Horizon: "2026-03-01", BatchID: "count-guard-unchanged", SourceAllowed: allowAllSources}
	rep1, err := RunDiscover(context.Background(), DiscoverDeps{KB: kb, Store: store, Config: cfg1})
	if err != nil || rep1.ChatsUnchanged != 1 || rep1.ChatsLocated != 0 {
		t.Fatalf("unchanged-metadata check did not take the lightweight path: err=%v rep=%+v", err, rep1)
	}

	t2 := t1.Add(time.Hour)
	newLastAt := time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC)
	kb.addDay(id, "2025-05-06", []string{"09:00 Florist: roses for batch 6"}, "2025-05-05")
	kb.metas[id] = KBMeta{ID: id, Source: "florist", Messages: 6, LastAt: newLastAt}
	kb.chats[0].Updated = newLastAt
	if err := store.DirtySet().Append(DirtyRecord{Chat: id, SeenAt: t2.UTC().Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	cfg2 := DiscoverConfig{Now: t2, DayLoc: time.UTC, Horizon: "2026-03-01", BatchID: "count-guard-next-day", SourceAllowed: allowAllSources}
	rep2, err := RunDiscover(context.Background(), DiscoverDeps{KB: kb, Store: store, Config: cfg2})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.ChatsEarlyStopped != 1 || rep2.DaysProcessed != 4 {
		t.Fatalf("post-check incremental scan must early-stop after four day reads: %+v", rep2)
	}
}
