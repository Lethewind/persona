package history

import (
	"testing"
	"time"
)

// An incremental day whose raw messages include empty-text media entries must still
// reconcile against the metadata message total instead of forcing a full-chain walk.
func TestLocateChatEmptyTextIncrementDoesNotRescanFullChain(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	const id = "florist-empty-text-red"
	kb.setChain(id, map[string][]string{
		"2025-05-01": {"09:00 Florist: lily batch 1"},
		"2025-05-02": {"09:00 Florist: lily batch 2"},
		"2025-05-03": {"09:00 Florist: lily batch 3"},
		"2025-05-04": {"09:00 Florist: lily batch 4"},
		"2025-05-05": {"09:00 Florist: lily batch 5"},
		"2025-05-06": {"09:00 Florist: lily batch 6"},
	})
	metaV1 := KBMeta{ID: id, Source: "florist", Messages: 6, LastAt: time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC)}
	kb.metas[id] = metaV1

	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	r1 := locateRound(t, kb, store, q, h2Cfg(t0), metaV1, ChatWatermark{}, nil, 0, t0)
	if !r1.Complete || r1.DaysScan != 6 {
		t.Fatalf("initial scan mismatch: %+v", r1)
	}

	t1 := t0.Add(time.Hour)
	metaV2 := KBMeta{ID: id, Source: "florist", Messages: 9, LastAt: time.Date(2025, 5, 7, 9, 0, 0, 0, time.UTC)}
	kb.metas[id] = metaV2
	kb.addDay(id, "2025-05-07", []string{"09:00 Florist: trimmed roses", "", "   "}, "2025-05-06")

	r2 := locateRound(t, kb, store, q, h2Cfg(t1), metaV2, r1.WM, nil, 0, t1)
	if !r2.Complete || r2.NewDays != 1 || r2.Enqueued != 1 {
		t.Fatalf("empty-text incremental scan did not process the new day: %+v", r2)
	}
	if r2.DaysScan >= 6 {
		t.Fatalf("empty-text message delta forced a full-chain rescan: DaysScan=%d, want fewer than 6", r2.DaysScan)
	}
}
