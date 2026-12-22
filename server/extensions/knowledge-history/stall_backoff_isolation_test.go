package kbhistory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// defer_chats holds unfinished chats in history-only deferred state (config_deferred), preserves cursors,
// leaves kb.Selection completely untouched, blocks requeue_deferred and read-mode releases while listed,
// and resumes from the exact preserved cursor once unlisted and requeued.
func TestHistoryDeferChatsPreservesCursorAndSelection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		chatID    string
		deferList []string
	}{
		{"by_id", "slow-room", []string{"slow-room"}},
		{"by_suffix", "src-9001", []string{" 9001 ", "", "9001"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := recentStart(60, time.Hour)
			src := &fakeHistory{
				info: history.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
				chats: []history.HistoryChat{
					{ID: tc.chatID, Kind: "dm"},
					{ID: "healthy", Kind: "dm"},
					{ID: "gap-room", Kind: "dm"},
				},
				convs: map[string][]history.SourceMessage{
					tc.chatID:  historyConv(tc.chatID, 60, start, time.Hour),
					"healthy":  historyConv("healthy", 60, start, time.Hour),
					"gap-room": historyConv("gap-room", 60, start, time.Hour),
				},
				pageCap: 10,
			}
			// First run: advance tc.chatID by 1 page and defer both tc.chatID and gap-room on local_gap
			// so tc.chatID has a real mid-chat cursor, then transition tc.chatID to running to simulate an active chat.
			seenTarget := 0
			src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Chat == tc.chatID {
					seenTarget++
					if seenTarget == 2 {
						return history.HistoryPage{Deferred: true, DeferredReason: "local_gap"}, nil, true
					}
				}
				if q.Chat == "gap-room" {
					return history.HistoryPage{Deferred: true, DeferredReason: "local_gap"}, nil, true
				}
				return history.HistoryPage{}, nil, false
			}
			ht := newHistoryTest(t, src)
			ht.plan(true, nil)
			selBefore, err := json.Marshal(ht.sel.Load())
			if err != nil {
				t.Fatal(err)
			}
			ht.run()

			// Put tc.chatID back to running at its preserved mid-chat cursor (like an active chat before config deferral).
			saved := ht.state(tc.chatID)
			preservedCursor := saved.Cursor
			if preservedCursor == "" || saved.Read == 0 || saved.Written == 0 {
				t.Fatalf("setup cursor missing: %+v", saved)
			}
			saved.State = history.HistoryRunning
			saved.DeferredReason, saved.DeferredFill = "", ""
			if err := ht.e.PutHistoryState(archiveID(testSource, tc.chatID), saved); err != nil {
				t.Fatal(err)
			}

			// Configure defer_chats for tc.chatID.
			ht.cfg.Sources[0].DeferChats = tc.deferList
			pagesBefore := src.count("page")
			src.hook = nil
			ht.run()

			// tc.chatID must become config_deferred with zero extra connector calls and intact cursor/read/written.
			if got := src.count("page"); got != pagesBefore {
				t.Fatalf("unexpected page calls while deferred by config: before=%d after=%d calls=%v", pagesBefore, got, src.calls)
			}
			st := ht.state(tc.chatID)
			if st.State != history.HistoryDeferred || st.DeferredReason != historyConfigDeferredReason || st.DeferredFill != "" ||
				st.Cursor != preservedCursor || st.Read != saved.Read || st.Written != saved.Written || st.Deferred != saved.Deferred {
				t.Fatalf("config deferred state = %+v, want cursor %q read %d written %d", st, preservedCursor, saved.Read, saved.Written)
			}

			// kb.Selection (which governs daily live sync) must be completely untouched.
			selAfter, err := json.Marshal(ht.sel.Load())
			if err != nil {
				t.Fatal(err)
			}
			if string(selAfter) != string(selBefore) {
				t.Fatalf("kb.Selection mutated:\nbefore: %s\nafter:  %s", selBefore, selAfter)
			}

			// requeue_deferred while still listed releases gap-room, NOT tc.chatID.
			if _, err := ht.driver.Call(context.Background(), "kb_history_resume", []byte(`{"source":"chat","requeue_deferred":true}`)); err != nil {
				t.Fatal(err)
			}
			if st := ht.state(tc.chatID); st.State != history.HistoryDeferred || st.DeferredReason != historyConfigDeferredReason {
				t.Fatalf("defer_chats entry was released by requeue_deferred: %+v", st)
			}
			if st := ht.state("gap-room"); st.State != history.HistoryRunning {
				t.Fatalf("non-listed deferred chat was not released: %+v", st)
			}

			// A read-mode change while still listed also keeps tc.chatID deferred while finishing gap-room.
			src.mu.Lock()
			src.info.HistoryFill = "ephemeral"
			src.mu.Unlock()
			ht.run()
			if st := ht.state("gap-room"); st.State != history.HistoryDone {
				t.Fatalf("gap-room did not finish: %+v", st)
			}
			if st := ht.state(tc.chatID); st.State != history.HistoryDeferred || st.Cursor != preservedCursor {
				t.Fatalf("tc.chatID did not remain deferred across fill change: %+v", st)
			}

			// Another scheduler poll must not loop on the config-deferred chat.
			pagesBefore = src.count("page")
			ht.run()
			if src.count("page") != pagesBefore {
				t.Fatalf("scheduler polled config-deferred chat again: %v", src.calls)
			}

			// Remove from defer_chats and requeue: tc.chatID resumes from exact preservedCursor and finishes cleanly.
			ht.cfg.Sources[0].DeferChats = nil
			queriesBefore := len(src.queries)
			if _, err := ht.driver.Call(context.Background(), "kb_history_resume", []byte(`{"source":"chat","requeue_deferred":true}`)); err != nil {
				t.Fatal(err)
			}
			ht.run()
			if st := ht.state(tc.chatID); st.State != history.HistoryDone {
				t.Fatalf("tc.chatID did not finish after unlisting and requeue: %+v", st)
			}
			if len(src.queries) <= queriesBefore || src.queries[queriesBefore].Chat != tc.chatID || src.queries[queriesBefore].Before != preservedCursor {
				t.Fatalf("resumed with wrong query: %+v, want chat=%q before=%q", src.queries[queriesBefore:], tc.chatID, preservedCursor)
			}
			if got := ht.kept(tc.chatID); !slices.Equal(got, span(0, 59)) {
				t.Fatalf("kept %d messages, want all 60", len(got))
			}
		})
	}
}

// Adding a chat to defer_chats mid-run takes effect before its next step without making another connector call.
func TestHistoryDeferChatsHotReloadMidRun(t *testing.T) {
	start := recentStart(40, time.Hour)
	src := &fakeHistory{
		chats: []history.HistoryChat{
			{ID: "first", Kind: "dm"},
			{ID: "second", Kind: "dm"},
		},
		convs: map[string][]history.SourceMessage{
			"first":  historyConv("first", 40, start, time.Hour),
			"second": historyConv("second", 40, start, time.Hour),
		},
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	deferredOther := ""
	src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if n == 1 {
			if q.Chat == "first" {
				deferredOther = "second"
			} else {
				deferredOther = "first"
			}
			ht.cfg.Sources[0].DeferChats = []string{deferredOther}
		}
		return history.HistoryPage{}, nil, false
	}
	ht.run()
	if deferredOther == "" {
		t.Fatal("first page never ran")
	}
	for _, q := range src.queries {
		if q.Chat == deferredOther {
			t.Fatalf("hot-reloaded defer_chats chat %q was queried: %v", deferredOther, src.queries)
		}
	}
	if st := ht.state(deferredOther); st.State != history.HistoryDeferred || st.DeferredReason != historyConfigDeferredReason {
		t.Fatalf("hot-reloaded chat state = %+v", st)
	}
}

// Finished chats stay finished, already-deferred visibility_excluded chats keep their exclusion reason,
// and defer_chats does not leak across sources on the same driver.
func TestHistoryDeferChatsBoundaries(t *testing.T) {
	start := recentStart(20, time.Hour)
	src := &fakeHistory{
		chats: []history.HistoryChat{
			{ID: "done-chat", Kind: "dm"},
			{ID: "excluded-chat", Kind: "dm"},
			{ID: "normal-chat", Kind: "dm"},
		},
		convs: map[string][]history.SourceMessage{
			"done-chat":     historyConv("done-chat", 20, start, time.Hour),
			"excluded-chat": historyConv("excluded-chat", 20, start, time.Hour),
			"normal-chat":   historyConv("normal-chat", 20, start, time.Hour),
		},
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	need := history.ReadPlan{Read: true, Whole: true, Days: 3650}
	if err := ht.e.PutHistoryState(archiveID(testSource, "done-chat"), history.HistoryState{
		Source: testSource, Mode: history.HistoryFull, State: history.HistoryDone, Read: 20, Written: 20, Plan: &need,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ht.e.PutHistoryState(archiveID(testSource, "excluded-chat"), history.HistoryState{
		Source: testSource, Mode: history.HistoryFull, State: history.HistoryDeferred, Cursor: "10",
		Deferred: 1, DeferredReason: "visibility_excluded", Plan: &need,
	}); err != nil {
		t.Fatal(err)
	}
	ht.cfg.Sources[0].DeferChats = []string{"done-chat", "excluded-chat"}
	ht.run()

	if st := ht.state("done-chat"); st.State != history.HistoryDone {
		t.Fatalf("finished chat was overwritten by defer_chats: %+v", st)
	}
	if st := ht.state("excluded-chat"); st.State != history.HistoryDeferred || st.DeferredReason != "visibility_excluded" {
		t.Fatalf("visibility_excluded reason was clobbered: %+v", st)
	}
	if st := ht.state("normal-chat"); st.State != history.HistoryDone {
		t.Fatalf("normal chat did not finish: %+v", st)
	}

	// Unlisted defer_chats does not carry over from a prior source run on the same driver.
	src2 := twoChatSource("a")
	ht2 := newHistoryTest(t, src2)
	ht2.d.deferChats = []string{"a"}
	ht2.plan(true, nil)
	ht2.run()
	if st := ht2.state("a"); st.State != history.HistoryDone {
		t.Fatalf("stale deferChats leaked from another source: %+v", st)
	}
}

// A deep chat whose deferred answers strictly decrement remaining (keeping stalls == 0) must still
// stall to HistoryDeferred at historyZeroYieldLimit (8) with cursor intact instead of looping 256 times.
func TestHistoryZeroYieldDeferredCircuitBreaker(t *testing.T) {
	const cursor = "5000"
	ht := retryFixture(t, "deep")
	var attempts int
	ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if n == 1 {
			return history.HistoryPage{More: true, Older: cursor}, nil, true
		}
		attempts++
		if attempts > historyZeroYieldLimit {
			t.Fatalf("zero-yield circuit breaker bypassed at attempt %d", attempts)
		}
		return retryPage(int64(1000 - attempts)), nil, true
	}
	ht.run()
	ht.run() // must stay deferred on subsequent polls

	st := ht.state("deep")
	if attempts != historyZeroYieldLimit || st.State != history.HistoryDeferred || st.DeferredReason != "stalled:incomplete" ||
		st.Stalls != 0 || st.ZeroYieldRetries != historyZeroYieldLimit || st.Retries != historyZeroYieldLimit ||
		st.Cursor != cursor || st.Finished() {
		t.Fatalf("unexpected zero-yield stall state: attempts=%d st=%+v", attempts, st)
	}

	// Explicit requeue resets ZeroYieldRetries and resumes from the exact preserved cursor.
	ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if q.Before != cursor {
			t.Fatalf("requeue lost cursor: %+v", q)
		}
		return history.HistoryPage{Messages: historyConv("deep", 2, recentStart(2, time.Minute), time.Minute)}, nil, true
	}
	if _, err := ht.driver.Call(context.Background(), "kb_history_resume", []byte(`{"source":"chat","requeue_deferred":true}`)); err != nil {
		t.Fatal(err)
	}
	ht.run()
	if st := ht.state("deep"); st.State != history.HistoryDone || st.ZeroYieldRetries != 0 || st.Written != 2 {
		t.Fatalf("did not recover after requeue: %+v", st)
	}
}

// Real message output clears ZeroYieldRetries, while an empty non-deferred cursor advance preserves it;
// legacy checkpoints omitting zero_yield_retries still trip cleanly within historyZeroYieldLimit.
func TestHistoryZeroYieldResetsOnRealMessagesAndLegacyState(t *testing.T) {
	ht := retryFixture(t, "a")
	ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		switch {
		case n <= 6:
			return retryPage(int64(100 - n)), nil, true
		case n == 7:
			// Real messages (above position 0 so the chat keeps paging) reset ZeroYieldRetries to 0 and advance cursor.
			msgs := historyConv("a", 5, recentStart(10, time.Minute), time.Minute)[3:5]
			return history.HistoryPage{
				Messages: msgs,
				More:     true,
				Older:    "80",
			}, nil, true
		case n <= 13:
			// 6 more decreasing deferred answers succeed because real output reset the counter.
			return retryPage(int64(50 - (n - 7))), nil, true
		case n == 14:
			// An empty non-deferred cursor advance does not reset ZeroYieldRetries.
			return history.HistoryPage{More: true, Older: "60"}, nil, true
		case n <= 16:
			// 2 more deferred answers bring ZeroYieldRetries from 6 -> 8 and stall at cursor "60".
			return retryPage(int64(20 - (n - 14))), nil, true
		default:
			t.Fatalf("unexpected query %d: %+v", n, q)
			return history.HistoryPage{}, nil, true
		}
	}
	ht.run()
	st := ht.state("a")
	if st.State != history.HistoryDeferred || st.DeferredReason != "stalled:incomplete" ||
		st.ZeroYieldRetries != historyZeroYieldLimit || st.Cursor != "60" || st.Written != 2 {
		t.Fatalf("unexpected state %+v", st)
	}

	// Legacy checkpoint JSON without zero_yield_retries loads with 0 and still trips within historyZeroYieldLimit.
	ht2 := retryFixture(t, "legacy")
	need := history.ReadPlan{Read: true, Whole: true, Days: 3650}
	planBytes, err := json.Marshal(need)
	if err != nil {
		t.Fatal(err)
	}
	legacyJSON := `{"source":"chat","mode":"full","cursor":"77","retry_last":50,"stalls":0,"retries":5,"state":"running","plan":` + string(planBytes) + `}`
	path := StatePathFor(ht2.data, archiveID(testSource, "legacy"))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	ht2.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		calls++
		return retryPage(int64(50 - calls)), nil, true
	}
	ht2.run()
	if st := ht2.state("legacy"); calls != historyZeroYieldLimit || st.State != history.HistoryDeferred ||
		st.ZeroYieldRetries != historyZeroYieldLimit || st.Cursor != "77" {
		t.Fatalf("legacy checkpoint calls=%d st=%+v", calls, st)
	}
}

// A single slow empty deferred chat backs off on its own (at least historyChatSlowCooldown even on a decrease)
// and trips at historyZeroYieldLimit without raising the global remotePacer multiplier for healthy chats.
func TestHistorySingleChatDeferredSlowDoesNotLockGlobalPacer(t *testing.T) {
	start := recentStart(80, time.Hour)
	src := &fakeHistory{
		chats: []history.HistoryChat{
			{ID: "slow-deferred", Kind: "dm"},
			{ID: "healthy-1", Kind: "group", Estimate: 80},
			{ID: "healthy-2", Kind: "group", Estimate: 80},
		},
		convs: map[string][]history.SourceMessage{
			"healthy-1": historyConv("healthy-1", 80, start, time.Hour),
			"healthy-2": historyConv("healthy-2", 80, start, time.Hour),
		},
	}
	var slowTimes []time.Time
	src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if q.Chat == "slow-deferred" {
			src.clock.Advance(3 * time.Second) // > 2s careful SlowFloor, < 5s VerySlow
			slowTimes = append(slowTimes, src.clock.Now())
			return retryPage(int64(100 - len(slowTimes))), nil, true
		}
		src.clock.Advance(200 * time.Millisecond)
		return history.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.plan(true, map[string]string{"healthy-1": "full", "healthy-2": "full"})
	ht.run()

	// Healthy chats finished; slow-deferred stalled at 8 attempts.
	for _, id := range []string{"healthy-1", "healthy-2"} {
		if st := ht.state(id); st.State != history.HistoryDone || st.Written != 80 {
			t.Fatalf("%s state %+v", id, st)
		}
	}
	if st := ht.state("slow-deferred"); len(slowTimes) != historyZeroYieldLimit || st.State != history.HistoryDeferred || st.DeferredReason != "stalled:incomplete" {
		t.Fatalf("slow-deferred times=%d state=%+v", len(slowTimes), st)
	}
	// Global remotePacer multiplier remained 1.0 (never locked at 2x..10x).
	ss := readStatus(ht.data)[testSource]
	if ss.Pace == nil || ss.Pace.Mult != 1 {
		t.Fatalf("global pacer was penalized by single slow deferred chat: %+v", ss.Pace)
	}
	if ss.RemoteLastSlow == nil || ss.RemoteLastSlow.Code != "slow_deferred_chat" {
		t.Fatalf("expected slow_deferred_chat record, got %+v", ss.RemoteLastSlow)
	}
	// Even on attempt 2 (first decrease, where progress backoff alone is 0s), per-chat slow cooldown held >= 2m.
	if gap := slowTimes[2].Sub(slowTimes[1]); gap < historyChatSlowCooldown {
		t.Fatalf("second-to-third slow deferred gap = %v, want >= %v", gap, historyChatSlowCooldown)
	}
}

// Isolated slow empty deferred answers from fewer than historyDeferredGlobalChats (3) distinct chats
// neither raise global mult nor reset normal recovery progress.
func TestHistoryMinorityDeferredSlowPreservesGlobalRecovery(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	now := ht.d.now()
	pc := newHistoryPacer(historyProfile(historyProfileCareful), ht.d.rng, time.UTC, now, time.Time{})
	pc.mult = 4
	for range 20 {
		pc.observeCallForChat("healthy-chat", "history", "ok", 50, false, 300*time.Millisecond, now)
	}
	if pc.normal != 20 || pc.mult != 4 {
		t.Fatalf("setup normal=%d mult=%v", pc.normal, pc.mult)
	}

	// Two distinct chats (< 3) produce repeated slow empty deferred answers.
	for _, chat := range []string{"bad-1", "bad-2", "bad-1", "bad-2"} {
		v := pc.observeCallForChat(chat, "history", "deferred", 0, false, 3*time.Second, now)
		if !v.slow || v.verySlow || !v.isolatedDeferredSlow || v.rest != 0 || v.note.Code != "slow_deferred_chat" {
			t.Fatalf("chat %s verdict = %+v", chat, v)
		}
		if pc.mult != 4 || pc.normal != 20 {
			t.Fatalf("minority deferred slow disturbed global state: mult=%v normal=%d", pc.mult, pc.normal)
		}
	}

	// Five more healthy normal calls complete the 25-call recovery step (4.0 -> 3.2).
	for range 5 {
		pc.observeCallForChat("healthy-chat", "history", "ok", 50, false, 300*time.Millisecond, now)
	}
	if pc.mult != 3.2 || pc.normal != 0 {
		t.Fatalf("global recovery did not proceed: mult=%v normal=%d", pc.mult, pc.normal)
	}
}

// Once historyDeferredGlobalChats (3) distinct chats produce slow empty deferred answers within the
// 20-call window, global pacer backoff escalates; recent_deferred persists across snapshot/restore
// while legacy snapshots without recent_deferred restore cleanly.
func TestHistoryMultiChatDeferredSlowEscalatesAndPersists(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	now := ht.d.now()
	pc := newHistoryPacer(historyProfile(historyProfileCareful), ht.d.rng, time.UTC, now, time.Time{})

	// First two distinct chats stay isolated.
	if v := pc.observeCallForChat("c1", "history", "deferred", 0, false, 3*time.Second, now); !v.isolatedDeferredSlow || pc.mult != 1 {
		t.Fatalf("chat 1: %+v mult=%v", v, pc.mult)
	}
	if v := pc.observeCallForChat("c2", "history", "deferred", 0, false, 3*time.Second, now); !v.isolatedDeferredSlow || pc.mult != 1 {
		t.Fatalf("chat 2: %+v mult=%v", v, pc.mult)
	}

	// Snapshot/restore across restart preserves recent_deferred so a 3rd distinct chat still escalates.
	raw, err := json.Marshal(pc.snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var ps historyPaceState
	if err := json.Unmarshal(raw, &ps); err != nil {
		t.Fatal(err)
	}
	restored := newHistoryPacer(historyProfile(historyProfileCareful), ht.d.rng, time.UTC, now, time.Time{})
	restored.restore(ps, now)

	v3 := restored.observeCallForChat("c3", "history", "deferred", 0, false, 3*time.Second, now)
	if v3.isolatedDeferredSlow || !v3.slow || restored.mult != 2 || v3.note.Code != "slow" {
		t.Fatalf("3rd distinct chat did not escalate globally: %+v mult=%v", v3, restored.mult)
	}

	// Continuing cross-chat slowness triggers slow_repeated and clears recentDeferred.
	restored.observeCallForChat("c4", "history", "deferred", 0, false, 3*time.Second, now)
	v5 := restored.observeCallForChat("c5", "history", "deferred", 0, false, 3*time.Second, now)
	if v5.note.Code != "slow_repeated" || v5.rest == 0 || restored.mult != restored.maxMult() || len(restored.recentDeferred) != 0 {
		t.Fatalf("cross-chat slow_repeated failed: %+v mult=%v recentDeferred=%v", v5, restored.mult, restored.recentDeferred)
	}

	// Healthy snapshots omit recent_deferred, and legacy snapshots without it restore cleanly.
	cleanSnap, err := json.Marshal(restored.snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cleanSnap), "recent_deferred") {
		t.Fatalf("clean snapshot serialized recent_deferred: %s", cleanSnap)
	}
	var legacy historyPaceState
	if err := json.Unmarshal([]byte(`{"mult":2,"recent":[true]}`), &legacy); err != nil {
		t.Fatal(err)
	}
	fromLegacy := newHistoryPacer(historyProfile(historyProfileCareful), ht.d.rng, time.UTC, now, time.Time{})
	fromLegacy.restore(legacy, now)
	if fromLegacy.mult != 2 || len(fromLegacy.recentDeferred) != 0 {
		t.Fatalf("legacy restore mult=%v recentDeferred=%v", fromLegacy.mult, fromLegacy.recentDeferred)
	}
}

// Real global overload signals (normal slow pages, very_slow even on a single deferred chat, errors,
// paced responses, anchor search, media) continue to receive full global remotePacer protection.
func TestHistoryGlobalOverloadProtectionUnchanged(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	now := ht.d.now()

	// Normal slow "ok" page on a single chat immediately doubles global mult.
	pc := newHistoryPacer(historyProfile(historyProfileCareful), ht.d.rng, time.UTC, now, time.Time{})
	v := pc.observeCallForChat("single-chat", "history", "ok", 20, false, 3*time.Second, now)
	if v.isolatedDeferredSlow || !v.slow || pc.mult != 2 || v.note.Code != "slow" {
		t.Fatalf("normal slow ok page: %+v mult=%v", v, pc.mult)
	}

	// Single-chat empty deferred page exceeding VerySlow still rests, doubles mult, and trips very_slow_twice.
	pc2 := newHistoryPacer(historyProfile(historyProfileCareful), ht.d.rng, time.UTC, now, time.Time{})
	v1 := pc2.observeCallForChat("single-chat", "history", "deferred", 0, false, 6*time.Second, now)
	if !v1.verySlow || v1.isolatedDeferredSlow || v1.rest != historyVerySlowRest || pc2.mult != 2 {
		t.Fatalf("first very_slow deferred: %+v mult=%v", v1, pc2.mult)
	}
	v2 := pc2.observeCallForChat("single-chat", "history", "deferred", 0, false, 6*time.Second, now.Add(31*time.Minute))
	if v2.stop.Code != "very_slow_twice" {
		t.Fatalf("second very_slow deferred did not stop: %+v", v2)
	}

	// Slow errors, paced responses, history_anchors and archive_media all trigger global backoff.
	for _, tc := range []struct {
		method, result string
	}{
		{"history", "rate_limited"},
		{"history", "paced"},
		{"history_anchors", "ok"},
		{historyImageMethod, "ok"},
	} {
		pc3 := newHistoryPacer(historyProfile(historyProfileCareful), ht.d.rng, time.UTC, now, time.Time{})
		got := pc3.observeCallForChat("single-chat", tc.method, tc.result, 0, false, 3*time.Second, now)
		if got.isolatedDeferredSlow || !got.slow || pc3.mult != 2 {
			t.Fatalf("%+v bypassed global backoff: %+v mult=%v", tc, got, pc3.mult)
		}
	}
}

// A slow empty history_cursor_unknown page that advances the cursor (page.Advances(q) == true) clears
// page.Deferred and keeps stepping immediately without per-chat cooldown, so it must stay under full
// global remotePacer slow protection instead of being isolated as slow_deferred_chat.
func TestHistorySlowAdvancingCursorUnknownKeepsGlobalBackoff(t *testing.T) {
	src := &fakeHistory{
		chats: []history.HistoryChat{{ID: "advancing", Kind: "dm"}},
	}
	calls := 0
	src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		calls++
		if calls == 1 {
			src.clock.Advance(3 * time.Second) // > 2s careful SlowFloor, < 5s VerySlow
			return history.HistoryPage{
				Deferred:       true,
				DeferredReason: "history_cursor_unknown",
				More:           true,
				Older:          "10",
			}, nil, true
		}
		if q.Before != "10" {
			t.Fatalf("expected second query to advance cursor to 10, got %+v", q)
		}
		src.clock.Advance(200 * time.Millisecond)
		return history.HistoryPage{More: false}, nil, true
	}
	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.plan(true, nil)
	ht.run()

	if st := ht.state("advancing"); st.State != history.HistoryDone || calls != 2 {
		t.Fatalf("advancing calls=%d state=%+v", calls, st)
	}
	ss := readStatus(ht.data)[testSource]
	if ss.Pace == nil || ss.Pace.Mult != 2 {
		t.Fatalf("slow advancing history_cursor_unknown bypassed global pacer: %+v", ss.Pace)
	}
	if ss.RemoteLastSlow == nil || ss.RemoteLastSlow.Code != "slow" {
		t.Fatalf("expected global slow reason, got %+v", ss.RemoteLastSlow)
	}
}

// A slow certified around-proof page (provedAround) covers the deleted range directly without entering
// deferred/retry cooldown, so it must remain under full global remotePacer slow protection.
func TestHistorySlowProvedAroundKeepsGlobalBackoff(t *testing.T) {
	ht, w, st := proofFixture(t)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.d.remotePacer = newHistoryPacer(historyProfile(historyProfileCareful), ht.d.rng, time.UTC, ht.clock.Now(), time.Time{})
	ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if q.Around != "100" {
			t.Fatalf("unexpected query %+v", q)
		}
		ht.clock.Advance(3 * time.Second) // > 2s careful SlowFloor, < 5s VerySlow
		return history.HistoryPage{
			Deferred:       true,
			DeferredReason: "history_around_incomplete",
			ProvenLo:       proofBound(0),
			ProvenHi:       proofBound(200),
		}, nil, true
	}

	if _, err := ht.d.stepPositional(context.Background(), ht.e, w, st); err != nil {
		t.Fatal(err)
	}
	if st.State != history.HistoryRunning || !slices.Equal(st.Positions.Have, [][2]int64{{50, 150}}) {
		t.Fatalf("provedAround did not cover range cleanly: st=%+v pos=%+v", st, st.Positions)
	}
	if ht.d.remotePacer.mult != 2 {
		t.Fatalf("slow provedAround bypassed global pacer: mult=%v", ht.d.remotePacer.mult)
	}
	ss := readStatus(ht.data)[testSource]
	if ss.RemoteLastSlow == nil || ss.RemoteLastSlow.Code != "slow" {
		t.Fatalf("expected global slow reason for provedAround, got %+v", ss.RemoteLastSlow)
	}
}

// A slow connector error whose wire code happens to be "deferred" (err != nil) must never be
// misclassified as an isolated deferred history page and must trigger global remotePacer backoff.
func TestHistorySlowErrorWithDeferredCodeKeepsGlobalBackoff(t *testing.T) {
	src := &fakeHistory{
		chats: []history.HistoryChat{{ID: "err-chat", Kind: "dm"}},
	}
	calls := 0
	src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
		calls++
		if calls == 1 {
			src.clock.Advance(3 * time.Second) // > 2s careful SlowFloor, < 5s VerySlow
			return history.HistoryPage{}, &testWireError{Code: "deferred", Message: "wire deferred error"}, true
		}
		src.clock.Advance(200 * time.Millisecond)
		return history.HistoryPage{More: false}, nil, true
	}
	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.plan(true, nil)
	ht.run()

	if calls < 1 {
		t.Fatalf("expected at least 1 call, got %d", calls)
	}
	ss := readStatus(ht.data)[testSource]
	if ss.Pace == nil || ss.Pace.Mult < 2 {
		t.Fatalf("slow wire error with code 'deferred' bypassed global pacer: %+v", ss.Pace)
	}
	if ss.RemoteLastSlow == nil || ss.RemoteLastSlow.Code != "slow" {
		t.Fatalf("expected global slow reason for error call, got %+v", ss.RemoteLastSlow)
	}
}

// Completing a chat via stepFallback (empty terminal page after deferred retries or empty fallback
// list after Start pruning) or syncPositions (zero anchors and zero fallback years) must clear
// ZeroYieldRetries and all retry fields before marking HistoryDone.
func TestHistoryFallbackAndSyncPositionsDoneClearsZeroYieldRetries(t *testing.T) {
	t.Run("stepFallback_empty_terminal_page", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		year := ht.clock.Now().UTC().Year()
		st.Cursor = "50"
		st.Positions = &history.PositionState{
			WindowsDone: true,
			Probed:      true,
			Year:        year,
		}
		calls := 0
		ht.src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
			calls++
			if calls <= 2 {
				return retryPage(int64(50 - calls)), nil, true
			}
			// Empty terminal page: answered() keeps ZeroYieldRetries via clearRetryKeepZeroYield,
			// then stepFallback finishes the year/chat and must clear ZeroYieldRetries.
			return history.HistoryPage{More: false}, nil, true
		}
		for range 2 {
			done, err := ht.d.stepFallback(context.Background(), ht.e, w, st)
			if err != nil || done {
				t.Fatalf("retry step done=%v err=%v st=%+v", done, err, st)
			}
		}
		if st.ZeroYieldRetries != 2 {
			t.Fatalf("expected ZeroYieldRetries=2 after two deferred retries, got %+v", st)
		}
		done, err := ht.d.stepFallback(context.Background(), ht.e, w, st)
		if err != nil || !done {
			t.Fatalf("terminal stepFallback done=%v err=%v st=%+v", done, err, st)
		}
		if st.State != history.HistoryDone || st.ZeroYieldRetries != 0 || st.Retries != 0 || st.Stalls != 0 || !st.RetryAt.IsZero() {
			t.Fatalf("stepFallback terminal page left stale retry fields: %+v", st)
		}
	})

	t.Run("stepFallback_pruned_empty_fallback", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		now := ht.clock.Now().UTC()
		st.ZeroYieldRetries = 3
		st.Retries = 2
		st.Stalls = 1
		st.RetryAt = now.Add(time.Minute)
		st.Positions = &history.PositionState{
			WindowsDone: true,
			Probed:      true,
			Start:       time.Date(now.Year(), 1, 1, 0, 0, 0, 0, time.UTC),
			Fallback:    []int{now.Year() - 1},
		}
		done, err := ht.d.stepFallback(context.Background(), ht.e, w, st)
		if err != nil || !done {
			t.Fatalf("pruned stepFallback done=%v err=%v st=%+v", done, err, st)
		}
		if st.State != history.HistoryDone || st.ZeroYieldRetries != 0 || st.Retries != 0 || st.Stalls != 0 || !st.RetryAt.IsZero() {
			t.Fatalf("pruned stepFallback left stale retry fields: %+v", st)
		}
	})

	t.Run("syncPositions_zero_anchors_done", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		now := ht.clock.Now().UTC()
		st.ZeroYieldRetries = 4
		st.Retries = 3
		st.Stalls = 1
		st.RetryAt = now.Add(time.Minute)
		st.Positions = nil
		cache := &historyAnchorsCache{
			Source: testSource,
			Done:   true,
		}
		changed, nonNumeric, err := cache.syncPositions(ht.e, w, st, nil)
		if err != nil || nonNumeric || !changed {
			t.Fatalf("syncPositions changed=%v nonNumeric=%v err=%v st=%+v", changed, nonNumeric, err, st)
		}
		if st.State != history.HistoryDone || st.ZeroYieldRetries != 0 || st.Retries != 0 || st.Stalls != 0 || !st.RetryAt.IsZero() {
			t.Fatalf("syncPositions done left stale retry fields: %+v", st)
		}
	})
}

// Slow empty deferred responses that answered() hard-defers without scheduling a per-chat retry
// (retry: false, or deferred_reason: "visibility_excluded") must never be isolated from global
// remotePacer slow backoff, whereas retryable single-chat slow empty deferred pages stay isolated.
func TestHistorySlowHardDeferralKeepsGlobalBackoff(t *testing.T) {
	for _, tc := range []struct {
		name         string
		page         history.HistoryPage
		wantMult     float64
		wantSlowCode string
		wantReason   string
		wantIsolated bool
	}{
		{
			name: "retry_false_hard_deferral",
			page: history.HistoryPage{
				Deferred:       true,
				Retry:          false,
				DeferredReason: "local_gap",
			},
			wantMult:     2,
			wantSlowCode: "slow",
			wantReason:   "local_gap",
			wantIsolated: false,
		},
		{
			name: "visibility_excluded_hard_deferral",
			page: history.HistoryPage{
				Deferred:       true,
				Retry:          true,
				DeferredReason: "visibility_excluded",
			},
			wantMult:     2,
			wantSlowCode: "slow",
			wantReason:   "visibility_excluded",
			wantIsolated: false,
		},
		{
			name: "visibility_excluded_trimmed_hard_deferral",
			page: history.HistoryPage{
				Deferred:       true,
				Retry:          true,
				DeferredReason: "  visibility_excluded  ",
			},
			wantMult:     2,
			wantSlowCode: "slow",
			wantReason:   "visibility_excluded",
			wantIsolated: false,
		},
		{
			name: "retryable_single_chat_stays_isolated",
			page: history.HistoryPage{
				Deferred:       true,
				Retry:          true,
				DeferredReason: "incomplete",
				Remaining:      42,
			},
			wantMult:     1,
			wantSlowCode: "slow_deferred_chat",
			wantReason:   "stalled:incomplete",
			wantIsolated: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeHistory{
				chats: []history.HistoryChat{{ID: "target-chat", Kind: "dm"}},
			}
			calls := 0
			src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
				calls++
				src.clock.Advance(3 * time.Second) // > 2s careful SlowFloor, < 5s VerySlow
				p := tc.page
				if tc.wantIsolated && p.Remaining > 0 {
					p.Remaining = max(int64(1), p.Remaining-int64(calls))
				}
				return p, nil, true
			}
			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].Profile = historyProfileCareful
			ht.plan(true, nil)
			ht.run()

			st := ht.state("target-chat")
			if st.State != history.HistoryDeferred || st.DeferredReason != tc.wantReason {
				t.Fatalf("state=%+v want deferred reason=%q", st, tc.wantReason)
			}
			if !tc.wantIsolated && (calls != 1 || st.Retries != 0 || !st.RetryAt.IsZero()) {
				t.Fatalf("hard deferral should not schedule retry: calls=%d st=%+v", calls, st)
			}
			if tc.wantIsolated && calls != historyZeroYieldLimit {
				t.Fatalf("retryable single chat calls=%d want %d", calls, historyZeroYieldLimit)
			}
			ss := readStatus(ht.data)[testSource]
			if ss.Pace == nil || ss.Pace.Mult != tc.wantMult {
				t.Fatalf("pace=%+v want mult=%v", ss.Pace, tc.wantMult)
			}
			if ss.RemoteLastSlow == nil || ss.RemoteLastSlow.Code != tc.wantSlowCode {
				t.Fatalf("RemoteLastSlow=%+v want code=%q", ss.RemoteLastSlow, tc.wantSlowCode)
			}
		})
	}
}
