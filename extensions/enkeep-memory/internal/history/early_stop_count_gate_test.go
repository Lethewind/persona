package history

import (
	"testing"
	"time"
)

func newCountGateChat(t *testing.T, id string, metaMessages int64) (*fakeKB, *Store, *TypedQueue, KBMeta, time.Time) {
	t.Helper()
	t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	kb.setChain(id, map[string][]string{
		"2025-05-01": {"09:00 Florist: lily batch 1"},
		"2025-05-02": {"09:00 Florist: lily batch 2"},
		"2025-05-03": {"09:00 Florist: lily batch 3"},
		"2025-05-04": {"09:00 Florist: lily batch 4"},
		"2025-05-05": {"09:00 Florist: lily batch 5"},
	})
	meta := KBMeta{ID: id, Source: "florist", Messages: metaMessages, LastAt: time.Date(2025, 5, 5, 9, 0, 0, 0, time.UTC)}
	kb.metas[id] = meta
	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	return kb, store, q, meta, t0
}

func appendCountGateDay(kb *fakeKB, meta KBMeta, messages int64) KBMeta {
	meta.Messages = messages
	meta.LastAt = time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC)
	kb.metas[meta.ID] = meta
	kb.addDay(meta.ID, "2025-05-06", []string{"09:00 Florist: roses for the sixth batch"}, "2025-05-05")
	return meta
}

func TestLocateChatFullCountGate(t *testing.T) {
	t.Run("metadata_below_raw_day_sum_never_early_stops", func(t *testing.T) {
		kb, store, q, meta, t0 := newCountGateChat(t, "count-gate-mismatch", 4)
		r1 := locateRound(t, kb, store, q, h2Cfg(t0), meta, ChatWatermark{}, nil, 0, t0)
		if !r1.Complete || r1.DaysScan != 5 {
			t.Fatalf("initial full scan mismatch: %+v", r1)
		}
		meta2 := appendCountGateDay(kb, meta, 5)
		r2 := locateRound(t, kb, store, q, h2Cfg(t0.Add(time.Hour)), meta2, r1.WM, nil, 0, t0.Add(time.Hour))
		if r2.EarlyStopped || r2.DaysScan < 5 {
			t.Fatalf("chat whose full raw count disagrees with metadata must not early-stop: %+v", r2)
		}
	})

	t.Run("matching_full_count_allows_next_early_stop", func(t *testing.T) {
		kb, store, q, meta, t0 := newCountGateChat(t, "count-gate-match", 5)
		r1 := locateRound(t, kb, store, q, h2Cfg(t0), meta, ChatWatermark{}, nil, 0, t0)
		if !r1.Complete || r1.DaysScan != 5 {
			t.Fatalf("initial full scan mismatch: %+v", r1)
		}
		meta2 := appendCountGateDay(kb, meta, 6)
		r2 := locateRound(t, kb, store, q, h2Cfg(t0.Add(time.Hour)), meta2, r1.WM, nil, 0, t0.Add(time.Hour))
		if !r2.Complete || !r2.EarlyStopped {
			t.Fatalf("chat with a matching full count should retain early-stop: %+v", r2)
		}
	})

	t.Run("legacy_watermark_without_reconciliation_never_early_stops", func(t *testing.T) {
		kb, store, q, meta, t0 := newCountGateChat(t, "count-gate-legacy", 5)
		r1 := locateRound(t, kb, store, q, h2Cfg(t0), meta, ChatWatermark{}, nil, 0, t0)
		if !r1.Complete {
			t.Fatalf("initial full scan mismatch: %+v", r1)
		}
		legacyWM := ChatWatermark{
			Source:        r1.WM.Source,
			Messages:      r1.WM.Messages,
			LastAt:        r1.WM.LastAt,
			CheckedAt:     r1.WM.CheckedAt,
			Scanned:       true,
			FullScannedAt: r1.WM.FullScannedAt,
		}
		meta2 := appendCountGateDay(kb, meta, 6)
		r2 := locateRound(t, kb, store, q, h2Cfg(t0.Add(time.Hour)), meta2, legacyWM, nil, 0, t0.Add(time.Hour))
		if r2.EarlyStopped || r2.DaysScan < 5 {
			t.Fatalf("legacy watermark without a full-count match must not early-stop: %+v", r2)
		}
	})

	t.Run("resumed_full_scan_keeps_raw_total_for_next_early_stop", func(t *testing.T) {
		kb, store, q, meta, t0 := newCountGateChat(t, "count-gate-resume", 5)
		wm := ChatWatermark{}
		res := locateRound(t, kb, store, q, h2Cfg(t0), meta, wm, nil, 2, t0)
		wm = res.WM
		for i := 0; i < 4 && !res.Complete; i++ {
			now := t0.Add(time.Duration(i+1) * time.Hour)
			res = locateRound(t, kb, store, q, h2Cfg(now), meta, wm, nil, 2, now)
			wm = res.WM
		}
		if !res.Complete {
			t.Fatalf("resumed full scan did not complete: %+v", res)
		}

		meta2 := appendCountGateDay(kb, meta, 6)
		r2 := locateRound(t, kb, store, q, h2Cfg(t0.Add(6*time.Hour)), meta2, wm, nil, 0, t0.Add(6*time.Hour))
		if !r2.Complete || !r2.EarlyStopped {
			t.Fatalf("raw total must survive resume and enable the next early-stop: %+v", r2)
		}
	})
}
