package searchindex

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/chatsearch"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// recordingSearchStore is an in-memory searchStore that records every PutSearchItems call
// and supports pre-seeded cursors, resets, drops, and substring search queries.
type recordingSearchStore struct {
	mu           sync.Mutex
	cursors      map[searchKey]db.SearchCursorRow
	rows         map[searchKey][]db.SearchItemRow
	puts         []restartPutRecord
	reset        int64
	purges       int
	failedResets int
}

type restartPutRecord struct {
	machine  string
	session  string
	history  string
	afterSeq int
	itemCnt  int
	reset    bool
}

func newRecordingSearchStore(seed ...db.SearchCursorRow) *recordingSearchStore {
	s := &recordingSearchStore{
		cursors: make(map[searchKey]db.SearchCursorRow, len(seed)),
		rows:    map[searchKey][]db.SearchItemRow{},
	}
	for _, c := range seed {
		s.cursors[searchKey{c.MachineID, c.SessionID}] = c
	}
	return s
}

func (s *recordingSearchStore) SearchCursors(context.Context) ([]db.SearchCursorRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.SearchCursorRow, 0, len(s.cursors))
	for _, c := range s.cursors {
		out = append(out, c)
	}
	return out, nil
}

func (s *recordingSearchStore) PutSearchItems(_ context.Context, machine, session, history string, afterSeq int, items []db.SearchItemRow, reset bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := searchKey{machine, session}
	if reset && s.failedResets > 0 {
		s.failedResets--
		return fmt.Errorf("injected reset write failure")
	}
	s.puts = append(s.puts, restartPutRecord{
		machine:  machine,
		session:  session,
		history:  history,
		afterSeq: afterSeq,
		itemCnt:  len(items),
		reset:    reset,
	})
	if reset {
		delete(s.rows, k)
	}
	for _, it := range items {
		s.rows[k] = slices.DeleteFunc(s.rows[k], func(r db.SearchItemRow) bool {
			return r.Seq == it.Seq && r.ItemID == it.ItemID
		})
		s.rows[k] = append(s.rows[k], it)
	}
	s.cursors[k] = db.SearchCursorRow{
		MachineID: machine,
		SessionID: session,
		History:   history,
		AfterSeq:  afterSeq,
	}
	return nil
}

func (s *recordingSearchStore) DropSearchConversation(_ context.Context, machine, session string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := searchKey{machine, session}
	delete(s.cursors, k)
	delete(s.rows, k)
	return nil
}

func (s *recordingSearchStore) SearchAssistantItems(_ context.Context, machines, sessions, words []string, per int) ([]db.SearchHitRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.SearchHitRow
	for i := range machines {
		k := searchKey{machines[i], sessions[i]}
		var hits []db.SearchItemRow
		for _, r := range s.rows[k] {
			if chatsearch.Holds(r.Folded, words) {
				hits = append(hits, r)
			}
		}
		for n, r := range hits {
			if n == per {
				break
			}
			out = append(out, db.SearchHitRow{
				MachineID: k.machine,
				SessionID: k.session,
				Seq:       r.Seq,
				ItemID:    r.ItemID,
				Role:      r.Role,
				TS:        r.TS,
				Body:      r.Body,
				Hits:      len(hits),
			})
		}
	}
	return out, nil
}

func (s *recordingSearchStore) SearchReset(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reset, nil
}

func (s *recordingSearchStore) PurgeSearch(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursors = map[searchKey]db.SearchCursorRow{}
	s.rows = map[searchKey][]db.SearchItemRow{}
	s.purges++
	return nil
}

func (s *recordingSearchStore) putCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.puts)
}

func (s *recordingSearchStore) snapshotPuts() []restartPutRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.puts)
}

// syncFakeHost wraps fakeHost with mutex-protected session list updates for race-safe tests.
type syncFakeHost struct {
	*fakeHost
	mu sync.Mutex
}

func (h *syncFakeHost) Conversations(context.Context) ([]proto.Session, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.list), "main"
}

func (h *syncFakeHost) updateSession(id string, fn func(*proto.Session)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.list {
		if h.list[i].SessionID == id {
			fn(&h.list[i])
			return
		}
	}
}

func TestRestartRecheckThrottlesAndYieldsByBatch(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	var sessions []proto.Session
	var seed []db.SearchCursorRow
	for i := range 6 {
		id := fmt.Sprintf("chat-%d", i)
		sessions = append(sessions, proto.Session{
			SessionID: id,
			MachineID: "server",
			Title:     "Chat " + id,
			Assistant: true,
			Rev:       10 + int64(i),
			UpdatedAt: t0.Add(time.Duration(i) * time.Minute),
		})
		seed = append(seed, db.SearchCursorRow{
			MachineID: "server",
			SessionID: id,
			History:   "h-" + id,
			AfterSeq:  5,
		})
	}

	h := &syncFakeHost{fakeHost: &fakeHost{FakeBase: platformtest.NewBase(t), list: sessions}}
	st := newRecordingSearchStore(seed...)
	c := New(h)
	c.search.init()
	c.search.store = st
	c.search.recheckBatch = 2
	c.search.now = func() time.Time { return t0.Add(time.Hour) }

	var events []string
	c.search.waitGap = func(_ context.Context, d time.Duration) error {
		events = append(events, fmt.Sprintf("gap:%s", d))
		return nil
	}
	c.search.fetch = func(_ context.Context, _, session string, after int) (searchPage, error) {
		events = append(events, fmt.Sprintf("fetch:%s:%d", session, after))
		// chat-5 has two pages to confirm inter-page throttling also applies to restart rechecks.
		if session == "chat-5" && after == 5 {
			return searchPage{
				History:   "h-chat-5",
				MoreAfter: true,
				Items:     []proto.Item{{ID: "i6", Seq: 6, Role: "user", Kind: proto.KindText, Text: "missed while down", TS: t0.Add(6 * time.Minute)}},
			}, nil
		}
		return searchPage{History: "h-" + session}, nil
	}

	ctx := context.Background()

	// Sweep 1: processes newest 2 (chat-5, chat-4), throttles both inter-page and inter-session, then yields.
	if next := c.searchSweep(ctx); next != searchBackfillGap {
		t.Fatalf("sweep 1 next = %s, want %s", next, searchBackfillGap)
	}
	wantSweep1 := []string{
		"fetch:chat-5:5",
		"gap:100ms", // inter-page throttle inside searchRead for restart recheck
		"fetch:chat-5:6",
		"gap:100ms", // inter-session throttle before chat-4
		"fetch:chat-4:5",
	}
	if !slices.Equal(events, wantSweep1) {
		t.Fatalf("sweep 1 events = %v, want %v", events, wantSweep1)
	}
	// Only chat-5 page 1 (which had a new item) should write; chat-5 trailing empty page and chat-4 empty page skip DB writes.
	if puts := st.snapshotPuts(); len(puts) != 1 || puts[0].session != "chat-5" || puts[0].afterSeq != 6 {
		t.Fatalf("sweep 1 puts = %+v, want only chat-5 afterSeq=6", puts)
	}

	// Sweep 2: processes next 2 (chat-3, chat-2), skips empty-page DB writes, still yields.
	events = nil
	if next := c.searchSweep(ctx); next != searchBackfillGap {
		t.Fatalf("sweep 2 next = %s, want %s", next, searchBackfillGap)
	}
	wantSweep2 := []string{"fetch:chat-3:5", "gap:100ms", "fetch:chat-2:5"}
	if !slices.Equal(events, wantSweep2) {
		t.Fatalf("sweep 2 events = %v, want %v", events, wantSweep2)
	}
	if got := st.putCount(); got != 1 {
		t.Fatalf("sweep 2 wrote redundant empty pages: total puts = %d, want 1", got)
	}

	// Sweep 3: finishes last 2 (chat-1, chat-0) and returns searchIdle.
	events = nil
	if next := c.searchSweep(ctx); next != searchIdle {
		t.Fatalf("sweep 3 next = %s, want %s", next, searchIdle)
	}
	wantSweep3 := []string{"fetch:chat-1:5", "gap:100ms", "fetch:chat-0:5"}
	if !slices.Equal(events, wantSweep3) {
		t.Fatalf("sweep 3 events = %v, want %v", events, wantSweep3)
	}

	// Sweep 4: all conversations are verified; zero fetches and zero throttle waits.
	events = nil
	if next := c.searchSweep(ctx); next != searchIdle {
		t.Fatalf("sweep 4 next = %s, want %s", next, searchIdle)
	}
	if len(events) != 0 {
		t.Fatalf("sweep 4 events = %v, want none", events)
	}
}

func TestLiveUpdatePreemptsRestartRecheckWithZeroDelay(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	var sessions []proto.Session
	var seed []db.SearchCursorRow
	for i := range 5 {
		id := fmt.Sprintf("chat-%d", i)
		sessions = append(sessions, proto.Session{
			SessionID: id,
			MachineID: "server",
			Title:     "Chat " + id,
			Assistant: true,
			Rev:       1,
			UpdatedAt: t0.Add(time.Duration(i) * time.Minute),
		})
		seed = append(seed, db.SearchCursorRow{
			MachineID: "server",
			SessionID: id,
			History:   "h-" + id,
			AfterSeq:  3,
		})
	}

	h := &syncFakeHost{fakeHost: &fakeHost{FakeBase: platformtest.NewBase(t), list: sessions}}
	st := newRecordingSearchStore(seed...)
	c := New(h)
	c.search.init()
	c.search.store = st
	c.search.recheckBatch = 2
	c.search.now = func() time.Time { return t0.Add(time.Hour) }

	var events []string
	c.search.waitGap = func(_ context.Context, d time.Duration) error {
		events = append(events, fmt.Sprintf("gap:%s", d))
		return nil
	}
	livePages := false
	c.search.fetch = func(_ context.Context, _, session string, after int) (searchPage, error) {
		events = append(events, fmt.Sprintf("fetch:%s:%d", session, after))
		if livePages && session == "chat-3" {
			if after == 3 {
				return searchPage{
					History:   "h-chat-3",
					MoreAfter: true,
					Items:     []proto.Item{{ID: "live4", Seq: 4, Role: "user", Kind: proto.KindText, Text: "urgent live alpha", TS: t0.Add(20 * time.Minute)}},
				}, nil
			}
			return searchPage{
				History: "h-chat-3",
				Items:   []proto.Item{{ID: "live5", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "urgent live beta", TS: t0.Add(21 * time.Minute)}},
			}, nil
		}
		return searchPage{History: "h-" + session}, nil
	}

	ctx := context.Background()
	// Sweep 1 verifies chat-4 and chat-3; chat-2, chat-1, chat-0 remain pending restart recheck.
	if next := c.searchSweep(ctx); next != searchBackfillGap {
		t.Fatalf("sweep 1 next = %s, want %s", next, searchBackfillGap)
	}

	// Now chat-3 receives a live update with an older UpdatedAt than chat-2 to prove priority is by live class, not timestamp.
	livePages = true
	h.updateSession("chat-3", func(s *proto.Session) {
		s.Rev = 2
		s.UpdatedAt = t0.Add(-time.Hour)
	})
	events = nil

	if next := c.searchSweep(ctx); next != searchBackfillGap {
		t.Fatalf("sweep 2 next = %s, want %s (chat-0 still deferred)", next, searchBackfillGap)
	}

	// Live multi-page update chat-3 must run first with ZERO waitGap calls, ahead of pending rechecks chat-2 and chat-1.
	wantSweep2 := []string{
		"fetch:chat-3:3",
		"fetch:chat-3:4", // zero gap between pages of a live update
		"fetch:chat-2:3",
		"gap:100ms",
		"fetch:chat-1:3",
	}
	if !slices.Equal(events, wantSweep2) {
		t.Fatalf("sweep 2 events = %v, want %v", events, wantSweep2)
	}

	ans := c.AnswerQuery(ctx, "urgent live beta")
	if len(ans.Results) != 1 || ans.Results[0].SessionID != "chat-3" || len(ans.Results[0].Hits) != 1 {
		t.Fatalf("live message not immediately searchable: %+v", ans.Results)
	}
}

func TestSearchReadSkipsRedundantEmptyPageWrites(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	committed := func(n int) *int { return &n }

	cases := []struct {
		name      string
		cur       searchCursor
		hasCursor bool
		pages     []searchPage
		wantPuts  int
		wantReset bool
		wantAfter int
		wantHist  string
	}{
		{
			name:      "existing cursor unchanged empty page skips write",
			cur:       searchCursor{history: "h1", afterSeq: 5},
			hasCursor: true,
			pages:     []searchPage{{History: "h1"}},
			wantPuts:  0,
			wantAfter: 5,
			wantHist:  "h1",
		},
		{
			name:      "existing cursor blank history empty page skips write",
			cur:       searchCursor{history: "h1", afterSeq: 5},
			hasCursor: true,
			pages:     []searchPage{{History: ""}},
			wantPuts:  0,
			wantAfter: 5,
			wantHist:  "h1",
		},
		{
			name:      "existing cursor only live uncommitted item skips write",
			cur:       searchCursor{history: "h1", afterSeq: 5},
			hasCursor: true,
			pages: []searchPage{{
				History:        "h1",
				CommittedToSeq: committed(5),
				Items:          []proto.Item{{ID: "l6", Seq: 6, Role: "user", Kind: proto.KindText, Text: "draft"}},
			}},
			wantPuts:  0,
			wantAfter: 5,
			wantHist:  "h1",
		},
		{
			name:      "initial backfill without cursor writes empty initial cursor",
			cur:       searchCursor{},
			hasCursor: false,
			pages:     []searchPage{{History: ""}},
			wantPuts:  1,
			wantAfter: 0,
			wantHist:  "",
		},
		{
			name:      "existing cursor non-indexed item advancing seq writes cursor",
			cur:       searchCursor{history: "h1", afterSeq: 5},
			hasCursor: true,
			pages: []searchPage{{
				History: "h1",
				Items:   []proto.Item{{ID: "t6", Seq: 6, Role: "assistant", Kind: proto.KindThinking, Text: "thinking"}},
			}},
			wantPuts:  1,
			wantAfter: 6,
			wantHist:  "h1",
		},
		{
			name:      "existing cursor discovering history token writes cursor",
			cur:       searchCursor{history: "", afterSeq: 5},
			hasCursor: true,
			pages:     []searchPage{{History: "h1"}},
			wantPuts:  1,
			wantAfter: 5,
			wantHist:  "h1",
		},
		{
			name:      "existing cursor rewritten to empty transcript writes reset",
			cur:       searchCursor{history: "h0", afterSeq: 5},
			hasCursor: true,
			pages:     []searchPage{{History: "h1"}, {History: "h1"}},
			wantPuts:  1,
			wantReset: true,
			wantAfter: 0,
			wantHist:  "h1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &fakeHost{FakeBase: platformtest.NewBase(t)}
			st := newRecordingSearchStore()
			c := New(h)
			c.search.init()
			c.search.waitGap = func(context.Context, time.Duration) error { return nil }
			idx := 0
			c.search.fetch = func(context.Context, string, string, int) (searchPage, error) {
				p := tc.pages[min(idx, len(tc.pages)-1)]
				idx++
				return p, nil
			}
			session := proto.Session{MachineID: "server", SessionID: "chat-empty", UpdatedAt: t0}
			cur, done, err := c.searchReadCursor(context.Background(), st, session, tc.cur, false, tc.hasCursor)
			if err != nil || !done {
				t.Fatalf("searchReadCursor: cur=%+v done=%v err=%v", cur, done, err)
			}
			if cur.afterSeq != tc.wantAfter || cur.history != tc.wantHist {
				t.Fatalf("cursor = %+v, want {history:%q afterSeq:%d}", cur, tc.wantHist, tc.wantAfter)
			}
			puts := st.snapshotPuts()
			if len(puts) != tc.wantPuts {
				t.Fatalf("PutSearchItems calls = %d (%+v), want %d", len(puts), puts, tc.wantPuts)
			}
			if tc.wantReset && (len(puts) == 0 || !puts[0].reset) {
				t.Fatalf("expected reset PutSearchItems call, got %+v", puts)
			}
		})
	}
}

func TestIncrementalRecheckSkipsOnlyRedundantEmptyWrites(t *testing.T) {
	tests := []struct {
		name      string
		seed      bool
		items     []proto.Item
		wantPuts  int
		wantAfter int
	}{
		{name: "existing unchanged empty page", seed: true, wantPuts: 0, wantAfter: 5},
		{name: "initial empty page persists cursor", wantPuts: 1, wantAfter: 0},
		{
			name: "non-indexed item still advances cursor",
			seed: true,
			items: []proto.Item{{
				ID: "tool-6", Seq: 6, Role: "assistant", Kind: proto.KindThinking, Text: "not indexed",
			}},
			wantPuts: 1, wantAfter: 6,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, _, feed, st := indexRig(t, "chat")
			feed.history["chat"] = "h"
			feed.items["chat"] = tc.items
			k := searchKey{machine: "server", session: "chat"}
			if tc.seed {
				st.activeCur[k] = db.SearchCursorRow{MachineID: "server", SessionID: "chat", History: "h", AfterSeq: 5}
			}
			if next := c.searchSweep(t.Context()); next != searchIdle {
				t.Fatalf("next = %s, want %s", next, searchIdle)
			}
			st.mu.Lock()
			puts := len(st.puts)
			cur := st.activeCur[k]
			st.mu.Unlock()
			if puts != tc.wantPuts || cur.AfterSeq != tc.wantAfter || cur.History != "h" {
				t.Fatalf("puts=%d cursor=%+v, want puts=%d after=%d history=h", puts, cur, tc.wantPuts, tc.wantAfter)
			}
			c.search.mu.Lock()
			rev, seen := c.search.readRev[k]
			c.search.mu.Unlock()
			if !seen || rev != 1 {
				t.Fatalf("readRev=%d seen=%v, want completed revision 1", rev, seen)
			}
		})
	}
}

func TestRestartRecheckCancelDuringThrottle(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	var sessions []proto.Session
	var seed []db.SearchCursorRow
	for i := range 4 {
		id := fmt.Sprintf("chat-%d", i)
		sessions = append(sessions, proto.Session{
			SessionID: id,
			MachineID: "server",
			Assistant: true,
			Rev:       1,
			UpdatedAt: t0.Add(time.Duration(i) * time.Minute),
		})
		seed = append(seed, db.SearchCursorRow{
			MachineID: "server",
			SessionID: id,
			History:   "h-" + id,
			AfterSeq:  2,
		})
	}

	h := &fakeHost{FakeBase: platformtest.NewBase(t), list: sessions}
	st := newRecordingSearchStore(seed...)
	c := New(h)
	c.search.init()
	c.search.store = st
	c.search.recheckBatch = 4

	ctx, cancel := context.WithCancel(context.Background())
	var fetched []string
	c.search.fetch = func(_ context.Context, _, session string, _ int) (searchPage, error) {
		fetched = append(fetched, session)
		return searchPage{History: "h-" + session}, nil
	}
	c.search.waitGap = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}

	c.searchSweep(ctx)
	if !slices.Equal(fetched, []string{"chat-3"}) {
		t.Fatalf("fetched %v, want only first session before cancel", fetched)
	}
	c.search.mu.Lock()
	retries := len(c.search.retry)
	c.search.mu.Unlock()
	if retries != 0 {
		t.Fatalf("cancellation recorded %d retry backoffs, want 0", retries)
	}
}

func TestRestartRecheckConcurrentSafety(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	const total = 10
	var sessions []proto.Session
	var seed []db.SearchCursorRow
	for i := range total {
		id := fmt.Sprintf("chat-%02d", i)
		sessions = append(sessions, proto.Session{
			SessionID: id,
			MachineID: "server",
			Title:     "Topic " + id,
			Assistant: true,
			Rev:       1,
			UpdatedAt: t0.Add(time.Duration(i) * time.Minute),
		})
		seed = append(seed, db.SearchCursorRow{
			MachineID: "server",
			SessionID: id,
			History:   "h-" + id,
			AfterSeq:  1,
		})
	}

	h := &syncFakeHost{fakeHost: &fakeHost{FakeBase: platformtest.NewBase(t), list: sessions}}
	st := newRecordingSearchStore(seed...)
	c := New(h)
	c.search.init()
	c.search.store = st
	c.search.recheckBatch = 3
	c.search.now = func() time.Time { return t0.Add(time.Hour) }
	c.search.waitGap = func(context.Context, time.Duration) error { return nil }
	c.search.fetch = func(_ context.Context, _, session string, after int) (searchPage, error) {
		if strings.HasSuffix(session, "09") && after == 1 {
			return searchPage{
				History: "h-" + session,
				Items:   []proto.Item{{ID: "i2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "concurrent keyword", TS: t0.Add(20 * time.Minute)}},
			}, nil
		}
		return searchPage{History: "h-" + session}, nil
	}

	ctx := context.Background()
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 5 {
			c.searchSweep(ctx)
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			c.Wake()
			c.ForgetRefusals()
			c.RetryOwnershipRefusals(func(string) bool { return true })
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			_ = c.AnswerQuery(ctx, "concurrent")
		}
	}()
	wg.Wait()

	// Verify SearchReset still purges and re-reads all conversations from 0 after restart rechecks.
	st.mu.Lock()
	st.reset++
	st.mu.Unlock()
	c.searchSweep(ctx)
	if st.purges != 1 {
		t.Fatalf("purges = %d, want 1 after reset", st.purges)
	}
	if got := c.IndexCursorCount(); got != total {
		t.Fatalf("cursors after reindex = %d, want %d", got, total)
	}
}

func TestHistoryResetWriteFailureDoesNotAdvanceCursor(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	session := proto.Session{SessionID: "chat", MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0}
	h := &fakeHost{FakeBase: platformtest.NewBase(t), list: []proto.Session{session}}
	st := newRecordingSearchStore(db.SearchCursorRow{MachineID: "server", SessionID: "chat", History: "h0", AfterSeq: 5})
	k := searchKey{"server", "chat"}
	st.rows[k] = []db.SearchItemRow{{Seq: 5, ItemID: "old", Role: "user", Body: "old transcript", Folded: "old transcript"}}
	st.failedResets = 1

	c := New(h)
	c.search.init()
	c.search.store = st
	c.search.now = func() time.Time { return t0.Add(time.Hour) }
	var fetched []int
	c.search.fetch = func(_ context.Context, _, _ string, after int) (searchPage, error) {
		fetched = append(fetched, after)
		return searchPage{History: "h1"}, nil
	}

	c.searchSweep(context.Background())
	c.search.mu.Lock()
	cur := c.search.cursors[k]
	_, seen := c.search.readRev[k]
	_, retry := c.search.retry[k]
	c.search.mu.Unlock()
	if cur != (searchCursor{history: "h0", afterSeq: 5}) {
		t.Fatalf("failed reset advanced cursor to %+v, want the persisted h0 cursor", cur)
	}
	if seen || !retry {
		t.Fatalf("failed reset state: seen=%v retry=%v, want false and true", seen, retry)
	}

	c.ClearIndexRetries()
	c.searchSweep(context.Background())
	if want := []int{5, 0, 5, 0}; !slices.Equal(fetched, want) {
		t.Fatalf("fetched after seq %v, want %v: the retry must detect and reset the rewrite again", fetched, want)
	}
	puts := st.snapshotPuts()
	if len(puts) != 1 || !puts[0].reset || puts[0].history != "h1" || puts[0].afterSeq != 0 {
		t.Fatalf("successful puts = %+v, want the retried h1 reset", puts)
	}
	if rows := st.rows[k]; len(rows) != 0 {
		t.Fatalf("old transcript rows survived the successful retry: %+v", rows)
	}
	c.search.mu.Lock()
	cur = c.search.cursors[k]
	rev, seen := c.search.readRev[k]
	c.search.mu.Unlock()
	if cur != (searchCursor{history: "h1"}) || !seen || rev != 1 {
		t.Fatalf("after retry: cursor=%+v rev=%d seen=%v", cur, rev, seen)
	}
}

func TestRestartRecheckFailureKeepsRetryWhenVersionChanges(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	sessions := []proto.Session{
		{SessionID: "initial", MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0},
		{SessionID: "cold", MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0.Add(time.Minute)},
		{SessionID: "hot", MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0.Add(2 * time.Minute)},
	}
	seed := []db.SearchCursorRow{
		{MachineID: "server", SessionID: "cold", History: "h-cold", AfterSeq: 3},
		{MachineID: "server", SessionID: "hot", History: "h-hot", AfterSeq: 3},
	}
	h := &syncFakeHost{fakeHost: &fakeHost{FakeBase: platformtest.NewBase(t), list: sessions}}
	st := newRecordingSearchStore(seed...)
	now := t0.Add(time.Hour)
	c := New(h)
	c.search.init()
	c.search.store = st
	c.search.recheckBatch = 1
	c.search.now = func() time.Time { return now }

	var fetched []string
	c.search.fetch = func(_ context.Context, _, session string, _ int) (searchPage, error) {
		fetched = append(fetched, session)
		if session == "hot" {
			return searchPage{}, assistantwire.ErrNoDevice
		}
		return searchPage{History: "h-" + session}, nil
	}

	c.searchSweep(context.Background())
	// The recheck cap defers cold but never skips the initial backfill, whose empty page must persist its first cursor.
	if want := []string{"hot", "initial"}; !slices.Equal(fetched, want) {
		t.Fatalf("first sweep fetched %v, want %v", fetched, want)
	}
	h.updateSession("hot", func(s *proto.Session) {
		s.Rev++
		s.UpdatedAt = t0.Add(3 * time.Minute)
	})

	// A changed version must not let an unseen, failing recheck clear its own wait and take every capped batch.
	c.searchSweep(context.Background())
	if want := []string{"hot", "initial", "cold"}; !slices.Equal(fetched, want) {
		t.Fatalf("second sweep fetched %v, want %v: hot must keep its retry while cold runs", fetched, want)
	}
	puts := st.snapshotPuts()
	if len(puts) != 1 || puts[0].session != "initial" || puts[0].history != "h-initial" || puts[0].afterSeq != 0 {
		t.Fatalf("puts = %+v, want only the initial empty cursor write", puts)
	}
	initial := searchKey{"server", "initial"}
	cold := searchKey{"server", "cold"}
	hot := searchKey{"server", "hot"}
	c.search.mu.Lock()
	initialCur := c.search.cursors[initial]
	initialRev, initialSeen := c.search.readRev[initial]
	coldRev, coldSeen := c.search.readRev[cold]
	_, hotSeen := c.search.readRev[hot]
	_, hotRetry := c.search.retry[hot]
	c.search.mu.Unlock()
	if initialCur != (searchCursor{history: "h-initial"}) || !initialSeen || initialRev != 1 {
		t.Fatalf("initial cursor=%+v rev=%d seen=%v", initialCur, initialRev, initialSeen)
	}
	if !coldSeen || coldRev != 1 || hotSeen || !hotRetry {
		t.Fatalf("cold rev=%d seen=%v; hot seen=%v retry=%v", coldRev, coldSeen, hotSeen, hotRetry)
	}

	// The hot conversation still retries when its own deadline expires.
	now = now.Add(5 * time.Minute)
	fetched = nil
	c.searchSweep(context.Background())
	if want := []string{"hot"}; !slices.Equal(fetched, want) {
		t.Fatalf("expired retry fetched %v, want %v", fetched, want)
	}
}

func TestRestartRecheckCancelBetweenPagesKeepsProgressWithoutRetry(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 17, 0, 0, 0, time.UTC)
	session := proto.Session{SessionID: "chat", MachineID: "server", Assistant: true, Rev: 7, UpdatedAt: t0}
	h := &fakeHost{FakeBase: platformtest.NewBase(t), list: []proto.Session{session}}
	st := newRecordingSearchStore(db.SearchCursorRow{MachineID: "server", SessionID: "chat", History: "h", AfterSeq: 1})
	c := New(h)
	c.search.init()
	c.search.store = st
	c.search.now = func() time.Time { return t0.Add(time.Hour) }

	ctx, cancel := context.WithCancel(context.Background())
	fetches := 0
	c.search.fetch = func(_ context.Context, _, _ string, after int) (searchPage, error) {
		fetches++
		if after != 1 {
			t.Fatalf("after = %d, want the seeded cursor 1", after)
		}
		return searchPage{
			History:   "h",
			MoreAfter: true,
			Items: []proto.Item{{
				ID: "i2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "stored before cancellation", TS: t0,
			}},
		}, nil
	}
	c.search.waitGap = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}

	c.searchSweep(ctx)
	if fetches != 1 {
		t.Fatalf("fetches = %d, want only the page before cancellation", fetches)
	}
	puts := st.snapshotPuts()
	if len(puts) != 1 || puts[0].afterSeq != 2 || puts[0].itemCnt != 1 {
		t.Fatalf("puts = %+v, want the completed page at seq 2", puts)
	}
	k := searchKey{"server", "chat"}
	c.search.mu.Lock()
	cur := c.search.cursors[k]
	_, retry := c.search.retry[k]
	_, refused := c.search.refusal[k]
	_, seen := c.search.readRev[k]
	c.search.mu.Unlock()
	if cur != (searchCursor{history: "h", afterSeq: 2}) {
		t.Fatalf("cursor = %+v, want completed progress at seq 2", cur)
	}
	if retry || refused {
		t.Fatalf("cancellation polluted failure state: retry=%v refusal=%v", retry, refused)
	}
	if seen {
		t.Fatal("cancellation marked the interrupted recheck complete")
	}
}
