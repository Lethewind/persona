package history

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func h2TestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func h2Cfg(now time.Time) DiscoverConfig {
	return DiscoverConfig{
		Now:     now,
		DayLoc:  time.UTC,
		Horizon: "2026-03-01",
		BatchID: "locate-batch",
	}
}

// locateRound runs one LocateChat round with a fresh per-round budget and a fresh monthly
// fingerprint cache (a new RunDiscover round reloads the durable dayfp logs).
func locateRound(t *testing.T, kb *fakeKB, store *Store, q *TypedQueue, cfg DiscoverConfig, meta KBMeta, wm ChatWatermark, covered CoveredFunc, maxDays int, now time.Time) *ChatLocateResult {
	t.Helper()
	budget := &RunBudget{MaxDays: maxDays}
	fp := NewDayFPCache(store)
	res, err := LocateChat(context.Background(), kb, q, cfg, meta, wm, covered, budget, fp, cfg.BatchID, now)
	if err != nil {
		t.Fatalf("LocateChat: %v", err)
	}
	return res
}

func TestLocateChatNewDaysBootstrapAndEra(t *testing.T) {
	now := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	kb.chats = []KBChat{{ID: "chat-a", Source: "openwechat", Updated: now}}
	meta := KBMeta{ID: "chat-a", Source: "openwechat", Messages: 3, LastAt: time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)}
	kb.metas["chat-a"] = meta
	kb.setChain("chat-a", map[string][]string{
		"2025-06-14": {"09:00 SynthPol: older imported day"},
		"2025-06-15": {"09:00 SynthPol: newest imported day", "09:01 Rho: reply"},
	})
	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	covered := func(chat, day string) (bool, error) {
		return chat == "chat-a" && day == "2025-06-14", nil
	}

	res := locateRound(t, kb, store, q, h2Cfg(now), meta, ChatWatermark{}, covered, 0, now)
	if !res.Complete || res.Truncated {
		t.Fatalf("result not complete: %+v", res)
	}
	if res.DaysScan != 2 || res.NewDays != 2 || res.BootstrapSkip != 1 || res.Enqueued != 1 {
		t.Fatalf("counts wrong: %+v", res)
	}
	if res.BytesRead <= 0 {
		t.Fatalf("bytes accounting wrong: %+v", res)
	}
	if !res.WM.Scanned || res.WM.Messages != 3 || res.WM.LastAt == "" {
		t.Fatalf("completed chat must advance a scanned watermark: %+v", res.WM)
	}
	pending, err := q.DequeueBatch(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("queue pending = %d, want 1", len(pending))
	}
	item := pending[0]
	if item.Day != "2025-06-15" || item.Era != EraHistory || item.Source != "openwechat" || item.Batch != "locate-batch" {
		t.Fatalf("queued item wrong: %+v", item)
	}
	if item.Fingerprint == "" {
		t.Fatal("fingerprint must be set")
	}
	fpLog, err := store.DayFPLog("2025-06")
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := fpLog.Count(); n != 2 {
		t.Fatalf("dayfp records = %d, want 2", n)
	}
	for _, p := range pending {
		if p.Day == "2025-06-14" {
			t.Fatal("bootstrap-covered day must not be enqueued")
		}
	}
}

func TestLocateChatSecondScanUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	meta := KBMeta{ID: "chat-a", Source: "synthetic", Messages: 2, LastAt: time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)}
	kb.metas["chat-a"] = meta
	kb.setChain("chat-a", map[string][]string{
		"2025-06-15": {"09:00 SynthPol: hello", "09:01 Rho: hi"},
	})
	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	cfg := h2Cfg(now)

	first := locateRound(t, kb, store, q, cfg, meta, ChatWatermark{}, nil, 0, now)
	if first.NewDays != 1 || first.Enqueued != 1 {
		t.Fatalf("first scan: %+v", first)
	}
	fpLog, _ := store.DayFPLog("2025-06")
	n1, _ := fpLog.Count()

	// Second round with the advanced watermark and a fresh cache reloading dayfp.
	second := locateRound(t, kb, store, q, cfg, meta, first.WM, nil, 0, now)
	if second.UnchangedDays != 1 || second.NewDays != 0 || second.Enqueued != 0 {
		t.Fatalf("second scan must be unchanged: %+v", second)
	}
	n2, _ := fpLog.Count()
	if n2 != n1 {
		t.Fatalf("unchanged rescan must not append fingerprints: %d -> %d", n1, n2)
	}
	if pending, _ := q.PendingCount(); pending != 1 {
		t.Fatalf("queue must stay at 1 pending, got %d", pending)
	}
}

func TestLocateChatAppendedDaySupersedesOldPending(t *testing.T) {
	now := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	meta := KBMeta{ID: "chat-a", Source: "synthetic", Messages: 2, LastAt: time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)}
	kb.metas["chat-a"] = meta
	kb.setChain("chat-a", map[string][]string{
		"2025-06-15": {"09:00 SynthPol: hello", "09:01 Rho: hi"},
	})
	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	cfg := h2Cfg(now)
	first := locateRound(t, kb, store, q, cfg, meta, ChatWatermark{}, nil, 0, now)
	if first.Enqueued != 1 {
		t.Fatalf("first scan enqueued = %d", first.Enqueued)
	}

	// A new message is appended to the same day file (OWC tail-append semantics).
	meta.Messages = 3
	kb.metas["chat-a"] = meta
	kb.addDay("chat-a", "2025-06-15", []string{"09:00 SynthPol: hello", "09:01 Rho: hi", "09:02 SynthPol: one more"}, "")
	second := locateRound(t, kb, store, q, cfg, meta, first.WM, nil, 0, now)
	if second.AppendedDays != 1 || second.Enqueued != 1 || second.Superseded != 1 {
		t.Fatalf("appended scan: %+v", second)
	}
	pending, _ := q.Pending()
	if len(pending) != 1 {
		t.Fatalf("same (chat,day) must keep exactly one latest pending item, got %d: %+v", len(pending), pending)
	}
	// The surviving item must be the newest fingerprint recorded for the day.
	fpCache := NewDayFPCache(store)
	latest, ok, err := fpCache.Latest("chat-a", "2025-06-15")
	if err != nil || !ok {
		t.Fatalf("latest dayfp lookup: ok=%v err=%v", ok, err)
	}
	if pending[0].Fingerprint != latest.Fingerprint {
		t.Fatalf("surviving queue fp %q != latest dayfp %q", pending[0].Fingerprint, latest.Fingerprint)
	}
	if pending[0].Day != "2025-06-15" {
		t.Fatalf("unexpected day: %+v", pending[0])
	}
}

// TestLocateChatBudgetResumeConvergesFixedBudget is the check regression: with a fixed
// MaxDays=2 and NO budget lift between rounds, a 5-day chain converges in exactly three
// rounds scanning 2+2+1 days, following the resume checkpoint rather than re-walking the
// already fingerprinted newest days.
func TestLocateChatBudgetResumeConvergesFixedBudget(t *testing.T) {
	now := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	meta := KBMeta{ID: "chat-a", Source: "synthetic", Messages: 5, LastAt: time.Date(2025, 6, 5, 10, 0, 0, 0, time.UTC)}
	kb.metas["chat-a"] = meta
	kb.setChain("chat-a", map[string][]string{
		"2025-06-01": {"day one"},
		"2025-06-02": {"day two"},
		"2025-06-03": {"day three"},
		"2025-06-04": {"day four"},
		"2025-06-05": {"day five"},
	})
	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	cfg := h2Cfg(now)

	var wm ChatWatermark
	wantScans := []int{2, 2, 1}
	wantResume := []string{"2025-06-03", "2025-06-01", ""}
	for round, wantDays := range wantScans {
		res := locateRound(t, kb, store, q, cfg, meta, wm, nil, 2, now)
		if res.DaysScan != wantDays {
			t.Fatalf("round %d DaysScan=%d, want %d (res=%+v)", round+1, res.DaysScan, wantDays, res)
		}
		if res.WM.ResumeDay != wantResume[round] {
			t.Fatalf("round %d ResumeDay=%q, want %q (WM=%+v)", round+1, res.WM.ResumeDay, wantResume[round], res.WM)
		}
		if round < 2 {
			if res.Complete || !res.Truncated {
				t.Fatalf("round %d must truncate incomplete: %+v", round+1, res)
			}
			if res.WM.Scanned {
				t.Fatalf("round %d must not mark the chat scanned", round+1)
			}
		} else {
			if !res.Complete || res.Truncated {
				t.Fatalf("round 3 must complete: %+v", res)
			}
			if !res.WM.Scanned || res.WM.Messages != 5 || res.WM.ResumeDay != "" {
				t.Fatalf("final watermark must be advanced/cleared: %+v", res.WM)
			}
		}
		wm = res.WM
	}

	wantCalls := []string{
		"chat-a/2025-06-05", "chat-a/2025-06-04",
		"chat-a/2025-06-03", "chat-a/2025-06-02",
		"chat-a/2025-06-01",
	}
	if got := kb.dayCallsSnapshot(); len(got) != len(wantCalls) {
		t.Fatalf("day calls = %v, want %v", got, wantCalls)
	} else {
		for i := range wantCalls {
			if got[i] != wantCalls[i] {
				t.Fatalf("day call sequence mismatch at %d: got %v want %v (full=%v)", i, got[i], wantCalls[i], got)
			}
		}
	}
	if n, _ := q.PendingCount(); n != 5 {
		t.Fatalf("converged queue pending = %d, want 5", n)
	}
}

// TestLocateChatResumeInvalidatedByMetaChange covers the round-2 P0 closure: an active
// long chat gains a new top day while the old chain is still being resumed under a fixed
// per-round budget. The resume checkpoint is honored unconditionally, so the old chain is
// finished first (2+2+1 scans across three MaxDays=2 rounds). Only at chain end does the
// moved meta matter: the completed OLD snapshot is watermarked as scanned with
// Complete=false (dirty retained), and the following round walks the new top and advances
// to the new meta.
func TestLocateChatResumeInvalidatedByMetaChange(t *testing.T) {
	now := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	metaV1 := KBMeta{ID: "chat-a", Source: "synthetic", Messages: 5, LastAt: time.Date(2025, 6, 5, 10, 0, 0, 0, time.UTC)}
	kb.metas["chat-a"] = metaV1
	kb.setChain("chat-a", map[string][]string{
		"2025-06-01": {"day one"}, "2025-06-02": {"day two"},
		"2025-06-03": {"day three"}, "2025-06-04": {"day four"},
		"2025-06-05": {"day five"},
	})
	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	cfg := h2Cfg(now)
	v1Stamp := metaV1.LastAt.UTC().Format(time.RFC3339Nano)

	// First scan (MaxDays=2, meta v1): newest two old-chain days scanned, checkpoint 06-03.
	r1 := locateRound(t, kb, store, q, cfg, metaV1, ChatWatermark{}, nil, 2, now)
	if r1.DaysScan != 2 || r1.WM.ResumeDay != "2025-06-03" || r1.WM.ScanMessages != 5 {
		t.Fatalf("r1 resume state wrong: days=%d wm=%+v", r1.DaysScan, r1.WM)
	}

	// A new message arrives at the top before round 2: meta v2 with a new 06-06 day.
	metaV2 := KBMeta{ID: "chat-a", Source: "synthetic", Messages: 6, LastAt: time.Date(2025, 6, 6, 9, 0, 0, 0, time.UTC)}
	kb.metas["chat-a"] = metaV2
	kb.addDay("chat-a", "2025-06-06", []string{"day six new top"}, "2025-06-05")

	// Second scan (MaxDays=2, meta v2): the checkpoint is honored unconditionally; resume at
	// 06-03, scan 06-03/06-02, checkpoint advances to 06-01; snapshot stays v1.
	r2 := locateRound(t, kb, store, q, cfg, metaV2, r1.WM, nil, 2, now)
	if r2.StartDay != "2025-06-03" {
		t.Fatalf("r2 must unconditionally resume at checkpoint, StartDay=%q", r2.StartDay)
	}
	if r2.DaysScan != 2 || r2.WM.ResumeDay != "2025-06-01" ||
		r2.WM.ScanMessages != 5 || r2.WM.ScanLastAt != v1Stamp {
		t.Fatalf("r2 resume state wrong: days=%d wm=%+v", r2.DaysScan, r2.WM)
	}

	// Third scan (MaxDays=2): resume at 06-01 and reach the old chain end. Current meta is v2
	// while the scan snapshot is v1, so the old snapshot is persisted as scanned but the
	// result is not Complete (the new top is left for the next round).
	r3 := locateRound(t, kb, store, q, cfg, metaV2, r2.WM, nil, 2, now)
	if r3.DaysScan != 1 || r3.Complete || !r3.SnapshotMoved {
		t.Fatalf("r3 should finish the old chain with snapshot-moved outcome: %+v", r3)
	}
	if !r3.WM.Scanned || r3.WM.Messages != 5 || r3.WM.LastAt != v1Stamp || r3.WM.ResumeDay != "" {
		t.Fatalf("r3 must persist the completed old snapshot as scanned: %+v", r3.WM)
	}

	// The five old-chain days were each read exactly once in chain order; the new 06-06
	// top was never read during the three resume rounds.
	wantOldCalls := []string{
		"chat-a/2025-06-05", "chat-a/2025-06-04",
		"chat-a/2025-06-03", "chat-a/2025-06-02",
		"chat-a/2025-06-01",
	}
	if got := kb.dayCallsSnapshot(); !slices.Equal(got, wantOldCalls) {
		t.Fatalf("old chain calls = %v, want %v", got, wantOldCalls)
	}

	// Fourth scan (next round, unlimited budget): the scanned old-snapshot watermark versus
	// meta v2 drives a fresh top walk; the new 06-06 day is discovered and the watermark
	// advances to the new meta.
	r4 := locateRound(t, kb, store, q, cfg, metaV2, r3.WM, nil, 0, now)
	if !r4.Complete || r4.SnapshotMoved {
		t.Fatalf("r4 should complete against current meta: %+v", r4)
	}
	if !r4.WM.Scanned || r4.WM.Messages != 6 || r4.WM.LastAt == "" || r4.WM.ResumeDay != "" {
		t.Fatalf("r4 must advance to the new meta: %+v", r4.WM)
	}
	if r4.NewDays != 1 || r4.Enqueued != 1 {
		t.Fatalf("r4 should discover/enqueue only the new top day: %+v", r4)
	}
	calls := kb.dayCallsSnapshot()
	round4Calls := calls[len(wantOldCalls):]
	if len(round4Calls) == 0 || round4Calls[0] != "chat-a/2025-06-06" {
		t.Fatalf("round4 must start at the new top day 06-06; round4 calls=%v", round4Calls)
	}
	if n, _ := q.PendingCount(); n != 6 {
		t.Fatalf("queue pending = %d, want 6 (five old-chain days + new top)", n)
	}
}

func TestLocateChatEmptyChatCompletes(t *testing.T) {
	now := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	meta := KBMeta{ID: "empty-chat", Source: "synthetic"} // zero Messages + zero LastAt
	res := locateRound(t, kb, store, q, h2Cfg(now), meta, ChatWatermark{}, nil, 0, now)
	if !res.Complete || res.DaysScan != 0 || res.StartMissing {
		t.Fatalf("empty chat must complete without reading days: %+v", res)
	}
	if !res.WM.Scanned || res.WM.Messages != 0 || res.WM.LastAt != "" {
		t.Fatalf("empty chat watermark must be scanned with empty LastAt: %+v", res.WM)
	}
	if kb.dayCallCount() != 0 {
		t.Fatalf("empty chat must issue no day reads, got %d", kb.dayCallCount())
	}
}

func TestLocateChatStartMissingAndChainGap(t *testing.T) {
	now := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	cfg := h2Cfg(now)

	// Start day absent.
	kb := newFakeKB()
	meta := KBMeta{ID: "ghost", Source: "synthetic", Messages: 1, LastAt: time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)}
	kb.metas["ghost"] = meta
	r := locateRound(t, kb, store, q, cfg, meta, ChatWatermark{}, nil, 0, now)
	if !r.StartMissing || r.Complete {
		t.Fatalf("start missing outcome: %+v", r)
	}
	if r.WM != (ChatWatermark{}) {
		t.Fatalf("start-missing must preserve the prior (zero) watermark: %+v", r.WM)
	}

	// Prev link points at an unreadable day after one good day.
	kb2 := newFakeKB()
	meta2 := KBMeta{ID: "gap", Source: "synthetic", Messages: 2, LastAt: time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)}
	kb2.metas["gap"] = meta2
	kb2.addDay("gap", "2025-06-15", []string{"newest day"}, "2025-06-14")
	kb2.dayErr["gap/2025-06-14"] = ErrDayNotFound
	r2 := locateRound(t, kb2, store, q, cfg, meta2, ChatWatermark{}, nil, 0, now)
	if !r2.ChainGap || r2.Complete {
		t.Fatalf("chain gap outcome: %+v", r2)
	}

	// A cycle in prev links is detected and reported as a gap.
	kb3 := newFakeKB()
	meta3 := KBMeta{ID: "cycle", Source: "synthetic", Messages: 2, LastAt: time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)}
	kb3.metas["cycle"] = meta3
	kb3.addDay("cycle", "2025-06-15", []string{"day a"}, "2025-06-14")
	kb3.addDay("cycle", "2025-06-14", []string{"day b"}, "2025-06-15")
	r3 := locateRound(t, kb3, store, q, cfg, meta3, ChatWatermark{}, nil, 0, now)
	if !r3.ChainGap || r3.Complete {
		t.Fatalf("cycle outcome: %+v", r3)
	}
}

func TestLocateChatPropagatesReadError(t *testing.T) {
	now := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	kb := newFakeKB()
	meta := KBMeta{ID: "err-chat", Source: "synthetic", Messages: 1, LastAt: time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)}
	kb.metas["err-chat"] = meta
	kb.dayErr["err-chat/2025-06-15"] = errors.New("rpc unavailable")
	fp := NewDayFPCache(store)
	_, err := LocateChat(context.Background(), kb, q, h2Cfg(now), meta, ChatWatermark{}, nil, &RunBudget{}, fp, "b", now)
	if err == nil {
		t.Fatal("expected day read error to propagate")
	}
}

func TestLocateChatIncrementalEarlyStopAfterWatermark(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	const id = "orchard-journal"
	days := map[string][]string{
		"2025-05-01": {"09:00 Keeper: pruned pear row 1"},
		"2025-05-02": {"09:00 Keeper: pruned pear row 2"},
		"2025-05-03": {"09:00 Keeper: pruned pear row 3"},
		"2025-05-04": {"09:00 Keeper: pruned pear row 4"},
		"2025-05-05": {"09:00 Keeper: pruned pear row 5"},
		"2025-05-06": {"09:00 Keeper: pruned pear row 6"},
		"2025-05-07": {"09:00 Keeper: pruned pear row 7"},
		"2025-05-08": {"09:00 Keeper: pruned pear row 8"},
		"2025-05-09": {"09:00 Keeper: pruned pear row 9"},
		"2025-05-10": {"09:00 Keeper: pruned pear row 10"},
	}
	kb.setChain(id, days)
	metaV1 := KBMeta{ID: id, Source: "orchard", Messages: 10, LastAt: time.Date(2025, 5, 10, 9, 0, 0, 0, time.UTC)}
	kb.metas[id] = metaV1

	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	r1 := locateRound(t, kb, store, q, h2Cfg(t0), metaV1, ChatWatermark{}, nil, 0, t0)
	if !r1.Complete || r1.EarlyStopped || r1.DaysScan != 10 || r1.WM.FullScannedAt == "" {
		t.Fatalf("initial full scan mismatch: %+v", r1)
	}
	origFullAt := r1.WM.FullScannedAt
	callsBefore := len(kb.dayCallsSnapshot())

	// One new day arrives with 1 message; incremental rescan should read only the new day,
	// the watermark day (05-10), and IncrementalUnchangedStop (2) unchanged days before it.
	t1 := t0.Add(time.Hour)
	metaV2 := KBMeta{ID: id, Source: "orchard", Messages: 11, LastAt: time.Date(2025, 5, 11, 9, 0, 0, 0, time.UTC)}
	kb.metas[id] = metaV2
	kb.addDay(id, "2025-05-11", []string{"09:00 Keeper: pruned pear row 11"}, "2025-05-10")

	r2 := locateRound(t, kb, store, q, h2Cfg(t1), metaV2, r1.WM, nil, 0, t1)
	if !r2.Complete || !r2.EarlyStopped {
		t.Fatalf("incremental rescan must complete via early-stop: %+v", r2)
	}
	if r2.DaysScan != 4 || r2.NewDays != 1 || r2.UnchangedDays != 3 || r2.Enqueued != 1 {
		t.Fatalf("incremental counts = %+v, want DaysScan=4 New=1 Unchanged=3 Enqueued=1", r2)
	}
	if !r2.WM.Scanned || r2.WM.Messages != 11 || r2.WM.FullScannedAt != origFullAt {
		t.Fatalf("incremental watermark must advance meta while preserving FullScannedAt=%q: %+v", origFullAt, r2.WM)
	}
	wantR2Calls := []string{
		id + "/2025-05-11",
		id + "/2025-05-10",
		id + "/2025-05-09",
		id + "/2025-05-08",
	}
	gotR2Calls := kb.dayCallsSnapshot()[callsBefore:]
	if !slices.Equal(gotR2Calls, wantR2Calls) {
		t.Fatalf("incremental calls = %v, want %v", gotR2Calls, wantR2Calls)
	}
}

func TestLocateChatSameRoundNewMessageAndOldBackfill(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	const id = "kiln-log"
	kb.setChain(id, map[string][]string{
		"2025-05-01": {"09:00 Potter: clay batch 1"},
		"2025-05-02": {"09:00 Potter: clay batch 2"},
		"2025-05-03": {"09:00 Potter: clay batch 3"},
		"2025-05-04": {"09:00 Potter: clay batch 4"},
		"2025-05-05": {"09:00 Potter: clay batch 5"},
		"2025-05-06": {"09:00 Potter: clay batch 6"},
		"2025-05-07": {"09:00 Potter: clay batch 7"},
		"2025-05-08": {"09:00 Potter: clay batch 8"},
		"2025-05-09": {"09:00 Potter: clay batch 9"},
		"2025-05-10": {"09:00 Potter: clay batch 10"},
	})
	metaV1 := KBMeta{ID: id, Source: "pottery", Messages: 10, LastAt: time.Date(2025, 5, 10, 9, 0, 0, 0, time.UTC)}
	kb.metas[id] = metaV1

	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	r1 := locateRound(t, kb, store, q, h2Cfg(t0), metaV1, ChatWatermark{}, nil, 0, t0)
	if !r1.Complete || r1.DaysScan != 10 {
		t.Fatalf("initial scan mismatch: %+v", r1)
	}
	callsBefore := len(kb.dayCallsSnapshot())

	// Same round: +1 message on new top day 05-11 AND +2 backfilled messages on old day 05-04.
	// Total message delta is +3; after seeing only +1 at the top, early-stop must NOT trigger
	// until 05-04 is discovered and brings observedDelta to +3, then early-stop skips 05-01.
	t1 := t0.Add(time.Hour)
	metaV2 := KBMeta{ID: id, Source: "pottery", Messages: 13, LastAt: time.Date(2025, 5, 11, 9, 0, 0, 0, time.UTC)}
	kb.metas[id] = metaV2
	kb.addDay(id, "2025-05-11", []string{"09:00 Potter: clay batch 11"}, "2025-05-10")
	kb.addDay(id, "2025-05-04", []string{
		"09:00 Potter: clay batch 4",
		"10:00 Potter: backfilled glaze note A",
		"11:00 Potter: backfilled glaze note B",
	}, "2025-05-03")

	r2 := locateRound(t, kb, store, q, h2Cfg(t1), metaV2, r1.WM, nil, 0, t1)
	if !r2.Complete || !r2.EarlyStopped {
		t.Fatalf("same-round backfill scan should catch backfill then early-stop before 05-01: %+v", r2)
	}
	if r2.DaysScan != 10 || r2.NewDays != 1 || r2.AppendedDays != 1 || r2.Enqueued != 2 || r2.Superseded != 1 {
		t.Fatalf("same-round backfill counts = %+v, want DaysScan=10 New=1 Appended=1 Enqueued=2 Superseded=1", r2)
	}
	gotR2Calls := kb.dayCallsSnapshot()[callsBefore:]
	wantR2Calls := []string{
		id + "/2025-05-11", id + "/2025-05-10", id + "/2025-05-09",
		id + "/2025-05-08", id + "/2025-05-07", id + "/2025-05-06",
		id + "/2025-05-05", id + "/2025-05-04", id + "/2025-05-03",
		id + "/2025-05-02",
	}
	if !slices.Equal(gotR2Calls, wantR2Calls) {
		t.Fatalf("same-round backfill calls = %v, want %v", gotR2Calls, wantR2Calls)
	}

	// Verify both the new day and the updated old-day fingerprint are queued.
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 11 {
		t.Fatalf("pending = %d, want 11 (10 original + 05-11, with 05-04 superseded)", len(pending))
	}
	fpCache := NewDayFPCache(store)
	latestOld, ok, err := fpCache.Latest(id, "2025-05-04")
	if err != nil || !ok || latestOld.Lines != 3 {
		t.Fatalf("backfilled day 05-04 fingerprint wrong: ok=%v err=%v rec=%+v", ok, err, latestOld)
	}
	foundNew, foundUpdatedOld := false, false
	for _, it := range pending {
		if it.Day == "2025-05-11" {
			foundNew = true
		}
		if it.Day == "2025-05-04" && it.Fingerprint == latestOld.Fingerprint {
			foundUpdatedOld = true
		}
	}
	if !foundNew || !foundUpdatedOld {
		t.Fatalf("expected both new day (05-11=%v) and updated backfill (05-04=%v) in queue", foundNew, foundUpdatedOld)
	}
}

func TestLocateChatPureOldBackfillWithoutLastAtChange(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	const id = "bakery-archive"
	kb.setChain(id, map[string][]string{
		"2025-05-01": {"08:00 Baker: sourdough starter day 1"},
		"2025-05-02": {"08:00 Baker: sourdough starter day 2"},
		"2025-05-03": {"08:00 Baker: sourdough starter day 3"},
		"2025-05-04": {"08:00 Baker: sourdough starter day 4"},
		"2025-05-05": {"08:00 Baker: sourdough starter day 5"},
		"2025-05-06": {"08:00 Baker: sourdough starter day 6"},
		"2025-05-07": {"08:00 Baker: sourdough starter day 7"},
		"2025-05-08": {"08:00 Baker: sourdough starter day 8"},
	})
	metaV1 := KBMeta{ID: id, Source: "bakery", Messages: 8, LastAt: time.Date(2025, 5, 8, 8, 0, 0, 0, time.UTC)}
	kb.metas[id] = metaV1

	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	r1 := locateRound(t, kb, store, q, h2Cfg(t0), metaV1, ChatWatermark{}, nil, 0, t0)
	if !r1.Complete {
		t.Fatalf("initial scan incomplete: %+v", r1)
	}

	// Pure historical backfill on 05-03 (+2 messages) with meta.LastAt unchanged.
	metaV2 := metaV1
	metaV2.Messages = 10
	kb.metas[id] = metaV2
	kb.addDay(id, "2025-05-03", []string{
		"08:00 Baker: sourdough starter day 3",
		"09:00 Baker: imported oven temp",
		"10:00 Baker: imported crust note",
	}, "2025-05-02")

	t1 := t0.Add(time.Hour)
	r2 := locateRound(t, kb, store, q, h2Cfg(t1), metaV2, r1.WM, nil, 0, t1)
	if !r2.Complete || r2.AppendedDays != 1 || r2.Enqueued != 1 || r2.Superseded != 1 {
		t.Fatalf("pure old backfill must be discovered: %+v", r2)
	}
}

func TestLocateChatFullScanCatchesInPlaceEdit(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	const id = "apiary-notes"
	kb.setChain(id, map[string][]string{
		"2025-05-01": {"08:00 Apiarist: hive one inspection"},
		"2025-05-02": {"08:00 Apiarist: hive two inspection"},
		"2025-05-03": {"08:00 Apiarist: hive three inspection"},
		"2025-05-04": {"08:00 Apiarist: hive four inspection"},
		"2025-05-05": {"08:00 Apiarist: hive five inspection"},
		"2025-05-06": {"08:00 Apiarist: hive six inspection"},
	})
	meta := KBMeta{ID: id, Source: "apiary", Messages: 6, LastAt: time.Date(2025, 5, 6, 8, 0, 0, 0, time.UTC)}
	kb.metas[id] = meta

	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	r1 := locateRound(t, kb, store, q, h2Cfg(t0), meta, ChatWatermark{}, nil, 0, t0)
	if !r1.Complete {
		t.Fatalf("initial scan incomplete: %+v", r1)
	}

	// Edit oldest day in place without changing message count or LastAt.
	kb.addDay(id, "2025-05-01", []string{"08:00 Apiarist: hive one inspection corrected"}, "")
	t1 := t0.Add(28 * 24 * time.Hour)
	budget := &RunBudget{}
	fp := NewDayFPCache(store)
	rFull, err := LocateChatFull(context.Background(), kb, q, h2Cfg(t1), meta, r1.WM, nil, budget, fp, "full-batch", t1)
	if err != nil {
		t.Fatalf("LocateChatFull: %v", err)
	}
	if !rFull.Complete || rFull.EarlyStopped || rFull.DaysScan != 6 || rFull.AppendedDays != 1 || rFull.Enqueued != 1 {
		t.Fatalf("LocateChatFull mismatch: %+v", rFull)
	}
	if rFull.WM.FullScannedAt != t1.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("FullScannedAt = %q, want %q", rFull.WM.FullScannedAt, t1.UTC().Format(time.RFC3339Nano))
	}
}

func TestLocateChatEarlyStopWithEmptyTextMessagesAndLegacyFP(t *testing.T) {
	t.Run("new_day_and_same_day_empty_text_media_early_stop", func(t *testing.T) {
		t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
		kb := newFakeKB()
		const id = "florist-journal"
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

		// New day arrives with 1 text message and 2 empty-text media messages (3 raw messages, 1 canonical line).
		t1 := t0.Add(time.Hour)
		metaV2 := KBMeta{ID: id, Source: "florist", Messages: 9, LastAt: time.Date(2025, 5, 7, 9, 0, 0, 0, time.UTC)}
		kb.metas[id] = metaV2
		kb.addDay(id, "2025-05-07", []string{"09:00 Florist: trimmed roses", "", "   "}, "2025-05-06")

		r2 := locateRound(t, kb, store, q, h2Cfg(t1), metaV2, r1.WM, nil, 0, t1)
		if !r2.Complete || !r2.EarlyStopped || r2.EarlyStopDeltaMismatch {
			t.Fatalf("empty-text new day must still early-stop cleanly: %+v", r2)
		}
		if r2.DaysScan != 4 || r2.NewDays != 1 || r2.Enqueued != 1 {
			t.Fatalf("r2 counts = %+v, want DaysScan=4 New=1 Enqueued=1", r2)
		}
		fpRec, ok, err := NewDayFPCache(store).Latest(id, "2025-05-07")
		if err != nil || !ok || fpRec.Lines != 1 || fpRec.Msgs != 3 {
			t.Fatalf("dayfp 2025-05-07 = %+v (ok=%v err=%v), want Lines=1 Msgs=3", fpRec, ok, err)
		}

		// One additional empty-text sticker lands on 2025-05-07: text hash stays identical,
		// raw delta (+1) still reconciles and early-stops without re-enqueuing unchanged text.
		t2 := t1.Add(time.Hour)
		metaV3 := KBMeta{ID: id, Source: "florist", Messages: 10, LastAt: time.Date(2025, 5, 7, 10, 0, 0, 0, time.UTC)}
		kb.metas[id] = metaV3
		kb.addDay(id, "2025-05-07", []string{"09:00 Florist: trimmed roses", "", "   ", ""}, "2025-05-06")

		r3 := locateRound(t, kb, store, q, h2Cfg(t2), metaV3, r2.WM, nil, 0, t2)
		if !r3.Complete || !r3.EarlyStopped || r3.EarlyStopDeltaMismatch || r3.Enqueued != 0 || r3.DaysScan != 3 {
			t.Fatalf("same-day empty-text append must early-stop without re-enqueue: %+v", r3)
		}
		fpRec3, ok, err := NewDayFPCache(store).Latest(id, "2025-05-07")
		if err != nil || !ok || fpRec3.Lines != 1 || fpRec3.Msgs != 4 {
			t.Fatalf("updated dayfp 2025-05-07 = %+v (ok=%v err=%v), want Lines=1 Msgs=4", fpRec3, ok, err)
		}
	})

	t.Run("legacy_dayfp_without_msgs_disables_early_stop", func(t *testing.T) {
		t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
		kb := newFakeKB()
		const id = "legacy-fp-chat"
		days := map[string][]string{
			"2025-05-01": {"09:00 Weaver: spool 1"},
			"2025-05-02": {"09:00 Weaver: spool 2"},
			"2025-05-03": {"09:00 Weaver: spool 3"},
			"2025-05-04": {"09:00 Weaver: spool 4"},
			"2025-05-05": {"09:00 Weaver: spool 5"},
			"2025-05-06": {"09:00 Weaver: spool 6"},
		}
		kb.setChain(id, days)

		store := h2TestStore(t)
		fpCache := NewDayFPCache(store)
		for day, texts := range days {
			// Persist legacy fingerprint records with Msgs=0 (field omitted).
			rec := FingerprintDay(id, day, CanonicalDayLines(kb.days[id][day].Messages), t0)
			if err := fpCache.Append(rec); err != nil {
				t.Fatal(err)
			}
			_ = texts
		}
		priorWM := ChatWatermark{
			Source:        "weaver",
			Messages:      6,
			LastAt:        time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
			CheckedAt:     t0.Format(time.RFC3339Nano),
			Scanned:       true,
			FullScannedAt: t0.Format(time.RFC3339Nano),
		}

		// Append 1 message to 2025-05-06: because its prior fingerprint lacks Msgs, early-stop
		// must be disabled for this walk so the entire 6-day chain is checked safely.
		t1 := t0.Add(time.Hour)
		metaV2 := KBMeta{ID: id, Source: "weaver", Messages: 7, LastAt: time.Date(2025, 5, 6, 11, 0, 0, 0, time.UTC)}
		kb.metas[id] = metaV2
		kb.addDay(id, "2025-05-06", []string{"09:00 Weaver: spool 6", "11:00 Weaver: spool 6b"}, "2025-05-05")

		q := NewTypedQueue(store.QueueLog())
		r := locateRound(t, kb, store, q, h2Cfg(t1), metaV2, priorWM, nil, 0, t1)
		if !r.Complete || r.EarlyStopped || r.DaysScan != 6 || r.AppendedDays != 1 || r.Enqueued != 1 {
			t.Fatalf("legacy dayfp append must walk full chain without early-stop: %+v", r)
		}
		updated, ok, err := NewDayFPCache(store).Latest(id, "2025-05-06")
		if err != nil || !ok || updated.Msgs != 2 {
			t.Fatalf("updated dayfp must stamp Msgs=2: %+v ok=%v err=%v", updated, ok, err)
		}
	})

	t.Run("legacy_unchanged_empty_text_backfills_msgs_and_disables_early_stop", func(t *testing.T) {
		t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
		kb := newFakeKB()
		const id = "legacy-empty-text-fp"
		days := map[string][]string{
			"2025-05-01": {"09:00 Weaver: spool 1"},
			"2025-05-02": {"09:00 Weaver: spool 2"},
			"2025-05-03": {"09:00 Weaver: spool 3"},
			"2025-05-04": {"09:00 Weaver: spool 4"},
			"2025-05-05": {"09:00 Weaver: spool 5"},
			"2025-05-06": {"09:00 Weaver: spool 6"},
		}
		kb.setChain(id, days)

		store := h2TestStore(t)
		fpCache := NewDayFPCache(store)
		for day := range days {
			rec := FingerprintDay(id, day, CanonicalDayLines(kb.days[id][day].Messages), t0)
			if err := fpCache.Append(rec); err != nil {
				t.Fatal(err)
			}
		}
		priorWM := ChatWatermark{
			Source:           "weaver",
			Messages:         6,
			LastAt:           time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
			CheckedAt:        t0.Format(time.RFC3339Nano),
			Scanned:          true,
			FullScannedAt:    t0.Format(time.RFC3339Nano),
			FullCountMatched: true,
		}

		// A new text day accounts for the meta delta. The older day only gains empty-text
		// entries, so its legacy fingerprint must be backfilled and early-stop disabled.
		t1 := t0.Add(time.Hour)
		metaV2 := KBMeta{ID: id, Source: "weaver", Messages: 7, LastAt: time.Date(2025, 5, 7, 9, 0, 0, 0, time.UTC)}
		kb.metas[id] = metaV2
		kb.addDay(id, "2025-05-07", []string{"09:00 Weaver: spool 7"}, "2025-05-06")
		kb.addDay(id, "2025-05-06", []string{"09:00 Weaver: spool 6", "", "   "}, "2025-05-05")

		q := NewTypedQueue(store.QueueLog())
		r := locateRound(t, kb, store, q, h2Cfg(t1), metaV2, priorWM, nil, 0, t1)
		if !r.Complete || r.EarlyStopped || r.DaysScan != 7 {
			t.Fatalf("legacy empty-text day must disable early-stop and walk the chain: %+v", r)
		}
		updated, ok, err := NewDayFPCache(store).Latest(id, "2025-05-06")
		if err != nil || !ok || updated.Msgs != 3 {
			t.Fatalf("legacy unchanged day fp = %+v (ok=%v err=%v), want Msgs=3", updated, ok, err)
		}
	})
}

func TestLocateChatDeletedPreWatermarkDayAndCrashResume(t *testing.T) {
	t.Run("deleted_day_before_watermark_walks_full_chain", func(t *testing.T) {
		t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
		kb := newFakeKB()
		const id = "orchard-delete"
		kb.setChain(id, map[string][]string{
			"2025-05-01": {"08:00 Grower: row 1"},
			"2025-05-02": {"08:00 Grower: row 2"},
			"2025-05-03": {"08:00 Grower: row 3"},
			"2025-05-04": {"08:00 Grower: row 4"},
			"2025-05-05": {"08:00 Grower: row 5"},
			"2025-05-06": {"08:00 Grower: row 6"},
		})
		metaV1 := KBMeta{ID: id, Source: "orchard", Messages: 6, LastAt: time.Date(2025, 5, 6, 8, 0, 0, 0, time.UTC)}
		kb.metas[id] = metaV1

		store := h2TestStore(t)
		q := NewTypedQueue(store.QueueLog())
		r1 := locateRound(t, kb, store, q, h2Cfg(t0), metaV1, ChatWatermark{}, nil, 0, t0)
		if !r1.Complete {
			t.Fatalf("initial scan incomplete: %+v", r1)
		}

		// Delete 2025-05-02 before the watermark: expectedDelta is -1, so walk must not
		// early-stop and must report EarlyStopDeltaMismatch after traversing all remaining days.
		kb.setChain(id, map[string][]string{
			"2025-05-01": {"08:00 Grower: row 1"},
			"2025-05-03": {"08:00 Grower: row 3"},
			"2025-05-04": {"08:00 Grower: row 4"},
			"2025-05-05": {"08:00 Grower: row 5"},
			"2025-05-06": {"08:00 Grower: row 6"},
		})
		metaV2 := KBMeta{ID: id, Source: "orchard", Messages: 5, LastAt: metaV1.LastAt}
		kb.metas[id] = metaV2

		t1 := t0.Add(time.Hour)
		r2 := locateRound(t, kb, store, q, h2Cfg(t1), metaV2, r1.WM, nil, 0, t1)
		if !r2.Complete || r2.EarlyStopped || !r2.EarlyStopDeltaMismatch || r2.DaysScan != 5 {
			t.Fatalf("negative expected delta must walk full chain and report mismatch: %+v", r2)
		}
	})

	t.Run("crash_after_fp_before_watermark_resumes_cleanly", func(t *testing.T) {
		t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
		kb := newFakeKB()
		const id = "pottery-crash-resume"
		kb.setChain(id, map[string][]string{
			"2025-05-01": {"08:00 Potter: bowl 1"},
			"2025-05-02": {"08:00 Potter: bowl 2"},
			"2025-05-03": {"08:00 Potter: bowl 3"},
			"2025-05-04": {"08:00 Potter: bowl 4"},
			"2025-05-05": {"08:00 Potter: bowl 5"},
			"2025-05-06": {"08:00 Potter: bowl 6"},
		})
		metaV1 := KBMeta{ID: id, Source: "pottery", Messages: 6, LastAt: time.Date(2025, 5, 6, 8, 0, 0, 0, time.UTC)}
		kb.metas[id] = metaV1

		store := h2TestStore(t)
		q := NewTypedQueue(store.QueueLog())
		r1 := locateRound(t, kb, store, q, h2Cfg(t0), metaV1, ChatWatermark{}, nil, 0, t0)
		if !r1.Complete {
			t.Fatalf("initial scan incomplete: %+v", r1)
		}

		// New top day 05-07 (+1) and older backfill on 05-02 (+1); meta.Messages grows by +2.
		t1 := t0.Add(time.Hour)
		metaV2 := KBMeta{ID: id, Source: "pottery", Messages: 8, LastAt: time.Date(2025, 5, 7, 8, 0, 0, 0, time.UTC)}
		kb.metas[id] = metaV2
		kb.addDay(id, "2025-05-07", []string{"08:00 Potter: bowl 7"}, "2025-05-06")
		kb.addDay(id, "2025-05-02", []string{"08:00 Potter: bowl 2", "09:00 Potter: glaze backfill"}, "2025-05-01")

		// First pass with budget=2 scans 05-07 (new, +1) and 05-06 (unchanged), saving ResumeDay=05-05
		// with ScanAccountedDelta=1. Simulate a crash after round 1 wrote 05-07's queue item + fp
		// and before a later round saved its watermark: re-running from r2a.WM must still catch
		// 05-02 without duplicating 05-07.
		r2a := locateRound(t, kb, store, q, h2Cfg(t1), metaV2, r1.WM, nil, 2, t1)
		if !r2a.Truncated || r2a.WM.ResumeDay != "2025-05-05" || r2a.WM.ScanAccountedDelta != 1 {
			t.Fatalf("truncated checkpoint mismatch: %+v", r2a.WM)
		}

		// Simulate crash mid-continuation: run far enough to write 05-02's appended fingerprint
		// and queue replacement, then DISCARD its watermark so recovery resumes from r2a.WM.
		t2 := t1.Add(time.Minute)
		r2c := locateRound(t, kb, store, q, h2Cfg(t2), metaV2, r2a.WM, nil, 4, t2)
		if !r2c.Truncated || r2c.AppendedDays != 1 || r2c.Enqueued != 1 || r2c.Superseded != 1 {
			t.Fatalf("discarded continuation must actually write 05-02: %+v", r2c)
		}
		pendingAfterWrite, err := q.Pending()
		if err != nil {
			t.Fatal(err)
		}
		if len(pendingAfterWrite) != 7 {
			t.Fatalf("pending after discarded write = %d, want 7", len(pendingAfterWrite))
		}

		t3 := t2.Add(time.Minute)
		r2b := locateRound(t, kb, store, q, h2Cfg(t3), metaV2, r2a.WM, nil, 0, t3)
		if !r2b.Complete || r2b.AppendedDays != 0 || r2b.Enqueued != 0 || r2b.Superseded != 0 {
			t.Fatalf("recovery resume must not re-enqueue the already-written 05-02 day: %+v", r2b)
		}
		pending, err := q.Pending()
		if err != nil {
			t.Fatal(err)
		}
		if len(pending) != len(pendingAfterWrite) {
			t.Fatalf("pending after recovery = %d, want unchanged %d", len(pending), len(pendingAfterWrite))
		}
	})
}

func TestLocateChatSkipsCurrentEraEnqueueWhenHorizonSet(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	const id = "bakery-horizon"
	kb.setChain(id, map[string][]string{
		"2026-02-27": {"08:00 Baker: winter rye"},
		"2026-02-28": {"08:00 Baker: winter oat"},
		"2026-03-01": {"08:00 Baker: spring wheat"},
		"2026-03-05": {"08:00 Baker: spring brioche"},
	})
	metaV1 := KBMeta{ID: id, Source: "bakery", Messages: 4, LastAt: time.Date(2026, 3, 5, 8, 0, 0, 0, time.UTC)}
	kb.metas[id] = metaV1

	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	var coveredCalledDays []string
	covered := func(_ string, day string) (bool, error) {
		coveredCalledDays = append(coveredCalledDays, day)
		return false, nil
	}

	r1 := locateRound(t, kb, store, q, h2Cfg(t0), metaV1, ChatWatermark{}, covered, 0, t0)
	if !r1.Complete || r1.DaysScan != 4 || r1.NewDays != 4 || r1.CurrentSkipped != 2 || r1.Enqueued != 2 {
		t.Fatalf("horizon current-era skip mismatch: %+v", r1)
	}
	for _, d := range coveredCalledDays {
		if d >= "2026-03-01" {
			t.Fatalf("covered callback should not run for current-era day %q", d)
		}
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("pending = %d, want 2 historical items only", len(pending))
	}
	for _, it := range pending {
		if it.Era != EraHistory || it.Day >= "2026-03-01" {
			t.Fatalf("current-era item leaked into history queue: %+v", it)
		}
	}

	// Next incremental round: a new current-era day is fingerprinted and skipped without
	// growing the queue.
	t1 := t0.Add(time.Hour)
	metaV2 := KBMeta{ID: id, Source: "bakery", Messages: 5, LastAt: time.Date(2026, 3, 6, 8, 0, 0, 0, time.UTC)}
	kb.metas[id] = metaV2
	kb.addDay(id, "2026-03-06", []string{"08:00 Baker: spring sourdough"}, "2026-03-05")

	r2 := locateRound(t, kb, store, q, h2Cfg(t1), metaV2, r1.WM, covered, 0, t1)
	if !r2.Complete || !r2.EarlyStopped || r2.CurrentSkipped != 1 || r2.Enqueued != 0 {
		t.Fatalf("current-era incremental update mismatch: %+v", r2)
	}
	if n, _ := q.PendingCount(); n != 2 {
		t.Fatalf("queue pending grew on current-era day: got %d, want 2", n)
	}
}

func TestValidHorizonRequiresRealCalendarDay(t *testing.T) {
	for _, tc := range []struct {
		horizon string
		want    bool
	}{
		{horizon: "", want: false},
		{horizon: "  ", want: false},
		{horizon: "2026-03-01", want: true},
		{horizon: "2026-13-01", want: false},
		{horizon: "2026-02-30", want: false},
		{horizon: "not-a-day", want: false},
	} {
		if got := validHorizon(tc.horizon); got != tc.want {
			t.Fatalf("validHorizon(%q) = %v, want %v", tc.horizon, got, tc.want)
		}
	}
}

func TestLocateChatEmptyHorizonKeepsLegacyEnqueue(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	kb := newFakeKB()
	const id = "bakery-empty-horizon"
	kb.addDay(id, "2026-03-01", []string{"08:00 Baker: spring wheat"}, "")
	meta := KBMeta{ID: id, Source: "bakery", Messages: 1, LastAt: time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)}
	kb.metas[id] = meta
	store := h2TestStore(t)
	q := NewTypedQueue(store.QueueLog())
	cfg := h2Cfg(t0)
	cfg.Horizon = ""
	res := locateRound(t, kb, store, q, cfg, meta, ChatWatermark{}, nil, 0, t0)
	if !res.Complete || res.CurrentSkipped != 0 || res.Enqueued != 1 {
		t.Fatalf("empty horizon must preserve legacy enqueue behavior: %+v", res)
	}
}
