package sessioncache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func item(id string, seq int, role, kind, text string) proto.Item {
	return proto.Item{ID: id, Seq: seq, Role: role, Kind: kind, Text: text, TS: time.Unix(int64(seq), 0).UTC()}
}

func ptr(v int) *int { return &v }

func userItem(seq int, text string) proto.Item {
	return item(fmt.Sprintf("u%d#0", seq), seq, "user", proto.KindText, text)
}

func assistantItem(seq int, text string) proto.Item {
	return item(fmt.Sprintf("a%d#0", seq), seq, "assistant", proto.KindText, text)
}

func latestPage(history string, hasMore bool, items ...proto.Item) Page {
	to := 0
	if len(items) > 0 {
		to = items[len(items)-1].Seq
	}
	return Page{items: items, hasMore: hasMore, span: Span{history: history, toSeq: &to}}
}

func keyOf(mid, sid string) Key { return Key{machineID: mid, sessionID: sid} }

func TestLatestPageHotHitAndFences(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	session := Session{listed: true, rev: 7}
	items := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), assistantItem(4, "a2")}
	var stored []proto.Item
	stored = append(stored, items...)
	c.Store(k, session, Query{turns: 2}, latestPage("h1", false, stored...))
	// The cache owns copies and must not be affected by later caller mutation.
	stored[0].Text = "mutated"

	got, ok := c.Lookup(k, session, Query{turns: 2})
	if !ok || len(got.Items()) != 4 || got.History() != "h1" || got.Items()[0].Text != "q1" || got.Items()[3].Text != "a2" {
		t.Fatalf("latest lookup = %+v, %v", got, ok)
	}
	if got.HasMore() {
		t.Fatal("page with no more should keep has_more false")
	}

	// A different rev is fenced out.
	if _, ok := c.Lookup(k, Session{listed: true, rev: 8}, Query{turns: 2}); ok {
		t.Fatal("rev mismatch must not hit")
	}
	// Assistant conversations belong to durable history.
	if _, ok := c.Lookup(k, Session{listed: true, rev: 7, assistant: true}, Query{}); ok {
		t.Fatal("assistant conversation must bypass")
	}
	if c.Len() != 1 {
		t.Fatalf("len = %d", c.Len())
	}
	c.Invalidate(k.machineID, k.sessionID)
	if c.Len() != 0 {
		t.Fatal("invalidate did not drop entry")
	}
}

func TestStrictAndNonCacheableQueriesBypass(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	c.Store(k, s, Query{}, latestPage("h", false, userItem(1, "q"), assistantItem(2, "a")))
	for _, q := range []Query{
		{strict: true},
		{userInputs: true},
		{includeBeforeClear: true},
		{foldRange: true},
	} {
		if _, ok := c.Lookup(k, s, q); ok {
			t.Fatalf("query %+v must bypass cache", q)
		}
		if _, ok := c.Stale(k, s, q); ok {
			t.Fatalf("stale query %+v must bypass cache", q)
		}
	}
	// Strict responses are never stored.
	c.Store(k, Session{rev: 2}, Query{strict: true}, latestPage("h2", false, userItem(1, "q")))
	if c.Len() != 1 {
		t.Fatalf("strict store changed cache len=%d", c.Len())
	}
}

func TestAfterSeqReadsAndPagination(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 3}
	items := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), assistantItem(4, "a2")}
	c.Store(k, s, Query{turns: 2}, Page{items: items, hasMore: true, span: Span{history: "h", toSeq: ptr(4)}})
	got, ok := c.Lookup(k, s, Query{after: true, afterSeq: 2})
	if !ok || len(got.Items()) != 2 || got.Items()[0].Seq != 3 || got.Items()[1].Seq != 4 || got.MoreAfter() || got.ToSeq() == nil || *got.ToSeq() != 4 || got.FromSeq() == nil || *got.FromSeq() != 2 {
		t.Fatalf("after_seq = %+v, %v", got, ok)
	}
	got, ok = c.Lookup(k, s, Query{after: true, afterSeq: 4})
	if !ok || len(got.Items()) != 0 || got.HasMore() || *got.ToSeq() != 4 {
		t.Fatalf("empty after_seq = %+v, %v", got, ok)
	}
	if _, ok := c.Lookup(k, s, Query{after: true, afterSeq: 5}); ok {
		t.Fatal("after_seq past covered end must bypass")
	}
	// The latest page with before_seq can be served from the cached window when it has enough turns.
	got, ok = c.Lookup(k, s, Query{turns: 1, beforeSeq: 3})
	if !ok || len(got.Items()) != 2 || got.Items()[0].Seq != 1 || got.Items()[1].Seq != 2 || !got.HasMore() {
		t.Fatalf("before page = %+v, %v", got, ok)
	}
	if got.ToSeq() == nil || *got.ToSeq() != 2 {
		t.Fatalf("before page to_seq = %v", got.ToSeq())
	}
	// Asking for a page before the cached window cannot be answered exactly.
	if _, ok := c.Lookup(k, s, Query{turns: 2, beforeSeq: 3}); ok {
		t.Fatal("page reaching before the cached window must bypass")
	}
}

func TestAfterSeqStoreMergesAndTracksEnd(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	ts := ptr(2)
	fs := ptr(0)
	res := Page{items: []proto.Item{userItem(1, "q"), assistantItem(2, "a")}, moreAfter: true, span: Span{history: "h", fromSeq: fs, toSeq: ts}}
	c.Store(k, s, Query{after: true, afterSeq: 0}, res)
	// more_after true means the cache does not yet know the end.
	if _, ok := c.Lookup(k, s, Query{turns: 2}); ok {
		t.Fatal("non-end entry must not serve a latest page")
	}
	if _, ok := c.Lookup(k, s, Query{after: true, afterSeq: 2}); ok {
		t.Fatal("non-end entry must not claim the end for after_seq")
	}
	// Delivering the rest marks the tail complete.
	fs2 := ptr(2)
	ts2 := ptr(4)
	c.Store(k, s, Query{after: true, afterSeq: 2}, Page{items: []proto.Item{userItem(3, "q2"), assistantItem(4, "a2")}, moreAfter: false, span: Span{history: "h", fromSeq: fs2, toSeq: ts2}})
	got, ok := c.Lookup(k, s, Query{turns: 2})
	if !ok || len(got.Items()) != 4 || got.HasMore() {
		t.Fatalf("latest after completion = %+v, %v", got, ok)
	}
}

func TestPushWriteThroughAndRewriteInvalidation(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 4}
	c.Store(k, s, Query{turns: 2}, latestPage("h1", false, userItem(1, "q"), assistantItem(2, "a")))
	// Incremental live push extends the tail.
	c.ApplyPush(k, s, Span{history: "h1", fromSeq: ptr(2), toSeq: ptr(4)}, false, []proto.Item{userItem(3, "q2"), assistantItem(4, "a2")})
	got, ok := c.Lookup(k, s, Query{turns: 2})
	if !ok || len(got.Items()) != 4 || got.Items()[2].Text != "q2" {
		t.Fatalf("after push = %+v, %v", got, ok)
	}
	got, ok = c.Lookup(k, s, Query{after: true, afterSeq: 2})
	if !ok || len(got.Items()) != 2 || got.Items()[0].Seq != 3 {
		t.Fatalf("after push after_seq = %+v, %v", got, ok)
	}

	// A new history invalidates immediately and is not kept as a partial replay.
	c.ApplyPush(k, s, Span{history: "h2", fromSeq: ptr(0), toSeq: ptr(1)}, false, []proto.Item{userItem(1, "new")})
	if _, ok := c.Lookup(k, s, Query{turns: 2}); ok {
		t.Fatal("rewrite push must invalidate old cache")
	}
	if c.Len() != 0 {
		t.Fatalf("rewrite left %d entries", c.Len())
	}
	// A bare push into an empty cache seeds a usable tail.
	c.ApplyPush(k, s, Span{history: "h3", fromSeq: ptr(0), toSeq: ptr(2)}, false, []proto.Item{userItem(1, "q"), assistantItem(2, "a")})
	if got, ok := c.Lookup(k, s, Query{turns: 2}); !ok || len(got.Items()) != 2 || got.History() != "h3" {
		t.Fatalf("push-seeded cache = %+v, %v", got, ok)
	}

	// A clear-floor change invalidates too.
	clear := ptr(5)
	c.ApplyPush(k, s, Span{history: "h3", fromSeq: ptr(2), toSeq: ptr(3), clearFloorSeq: clear}, false, []proto.Item{userItem(3, "after clear")})
	if _, ok := c.Lookup(k, s, Query{turns: 2}); ok {
		t.Fatal("clear-floor change must invalidate old cache")
	}

	// A gap invalidates the old tail instead of stitching a hole.
	c.ApplyPush(k, s, Span{history: "h4", fromSeq: ptr(0), toSeq: ptr(2)}, false, []proto.Item{userItem(1, "q"), assistantItem(2, "a")})
	c.ApplyPush(k, s, Span{history: "h4", fromSeq: ptr(10), toSeq: ptr(11)}, false, []proto.Item{assistantItem(11, "later")})
	got, ok = c.Lookup(k, s, Query{after: true, afterSeq: 10})
	if !ok || len(got.Items()) != 1 || got.Items()[0].Seq != 11 {
		t.Fatalf("gap replacement = %+v, %v", got, ok)
	}
	if _, ok := c.Lookup(k, s, Query{turns: 2}); ok {
		t.Fatal("gap-tail must not serve latest turns it does not hold")
	}
}

func TestAssistantAndDeletedSessionsAreNeverStoredOrServed(t *testing.T) {
	var c Cache
	k := keyOf("m", "assistant")
	c.Store(k, Session{listed: true, rev: 1, assistant: true}, Query{}, latestPage("h", false, userItem(1, "q")))
	if c.Len() != 0 {
		t.Fatal("assistant conversation was cached")
	}
	k2 := keyOf("m", "s")
	c.Store(k2, Session{listed: true, rev: 1}, Query{}, latestPage("h", false, userItem(1, "q")))
	if _, ok := c.Lookup(k2, Session{listed: true, rev: 1, deleted: true}, Query{}); ok {
		t.Fatal("deleted session must not hit")
	}
	c.ApplyPush(k2, Session{listed: true, rev: 1, deleted: true}, Span{history: "h", fromSeq: ptr(1), toSeq: ptr(2)}, false, []proto.Item{assistantItem(2, "a")})
	if c.Len() != 1 {
		t.Fatal("deleted session push was stored")
	}
}

func TestStaleServesReadOnlyHistoryWhenOffline(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 2}
	items := []proto.Item{userItem(1, "q"), assistantItem(2, "a"), userItem(3, "q2"), assistantItem(4, "a2")}
	c.Store(k, s, Query{turns: 2}, Page{items: items, hasMore: true, span: Span{history: "h", toSeq: ptr(4), clearFloorSeq: ptr(0)}})
	// Even when the list moved to a newer rev, offline reads serve the stale tail marked stale/fallback/partial.
	stale, ok := c.Stale(k, Session{listed: true, rev: 9}, Query{turns: 2})
	if !ok || !stale.Stale() || !stale.Fallback() || !stale.Partial() {
		t.Fatalf("stale = %+v, %v", stale, ok)
	}
	if len(stale.Items()) != 4 || stale.History() != "h" || !stale.HasMore() || stale.ClearFloorSeq() == nil || *stale.ClearFloorSeq() != 0 {
		t.Fatalf("stale items = %+v", stale)
	}
	// A partial page fallback still returns cached tail when the exact page cannot be computed.
	fallback, ok := c.Stale(k, Session{rev: 9}, Query{turns: 5})
	if !ok || !fallback.Stale() || len(fallback.Items()) != 4 {
		t.Fatalf("stale fallback = %+v, %v", fallback, ok)
	}
	// Fresh lookup still misses on the rev fence.
	if _, ok := c.Lookup(k, Session{rev: 9}, Query{turns: 2}); ok {
		t.Fatal("rev mismatch hit fresh lookup")
	}
	c.Invalidate(k.machineID, k.sessionID)
	if _, ok := c.Stale(k, Session{rev: 2}, Query{turns: 2}); ok {
		t.Fatal("invalidated entry served stale")
	}
}

func TestNodeUnavailable(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{context.Canceled, false},
		{errors.New("offline"), true},
		{context.DeadlineExceeded, true},
		{&rpc.Error{Code: "machine_offline"}, true},
		{&rpc.Error{Code: "not_found", Message: "gone"}, false},
		{&rpc.Error{Code: "conversation_deleted", Message: "gone"}, false},
		{&rpc.Error{Code: "bad_request", Message: "bad"}, false},
	} {
		if got := NodeUnavailable(tt.err); got != tt.want {
			t.Errorf("NodeUnavailable(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}

func TestCacheBoundsAndLeastRecentlyUsedEviction(t *testing.T) {
	var c Cache
	turns := Query{turns: 2}
	for i := 0; i < MaxSessions+5; i++ {
		k := Key{machineID: "m", sessionID: fmt.Sprintf("s%d", i)}
		c.Store(k, Session{rev: 1}, turns, latestPage("h", false, userItem(1, "q"), assistantItem(2, "a")))
	}
	if c.Len() > MaxSessions {
		t.Fatalf("len = %d > %d", c.Len(), MaxSessions)
	}
	// Reading the oldest remaining entry makes it recent; a new entry then evicts a different one.
	oldest := Key{machineID: "m", sessionID: "s5"}
	if _, ok := c.Lookup(oldest, Session{rev: 1}, turns); !ok {
		t.Fatal("expected an early retained entry")
	}
	// Fill by size: an enormous single turn is trimmed rather than stored unbounded.
	k := Key{machineID: "m", sessionID: "huge"}
	var big []proto.Item
	for i := 0; i < MaxItemsPerSession+10; i++ {
		big = append(big, item(fmt.Sprintf("b%d", i), i+1, "assistant", proto.KindText, ""))
	}
	c.Store(k, Session{rev: 1}, Query{limit: 500}, Page{items: big, hasMore: true, span: Span{history: "h", toSeq: ptr(len(big))}})
	got, ok := c.Lookup(k, Session{rev: 1}, Query{limit: 500})
	if !ok || len(got.Items()) > MaxItemsPerSession || len(got.Items()) == 0 {
		t.Fatalf("bounded lookup len = %d, ok=%v", len(got.Items()), ok)
	}
	// Ten oldest lines were dropped, so the coverage floor moved to seq 10.
	if _, ok := c.Lookup(k, Session{rev: 1}, Query{after: true, afterSeq: 9}); ok {
		t.Fatal("after_seq before trimmed coverage must bypass")
	}
	if _, ok := c.Lookup(k, Session{rev: 1}, Query{after: true, afterSeq: 10}); !ok {
		t.Fatal("after_seq at coverage floor must serve")
	}
}

func TestFoldWorkServesAuthoritativeNodeFoldsWithoutRefolding(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{rev: 1}
	rawCodex := []proto.Item{
		userItem(1, "q"),
		{ID: "n2#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "opening", Narration: true},
		{ID: "t1#0", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read", ToolInput: []byte(`{"path":"a"}`)},
		{ID: "t2#0", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "contents"},
		assistantItem(5, "done"),
	}
	// A raw entry is never refolded with Claude rules for a fold_work request, including Codex narration.
	c.Store(k, s, Query{turns: 1}, latestPage("h", false, rawCodex...))
	if _, ok := c.Lookup(k, s, Query{turns: 1, foldWork: true}); ok {
		t.Fatal("raw entry was folded on a cache hit")
	}
	// Store the node's authoritative folded response for the matching request.
	authoritative := []proto.Item{
		userItem(1, "q"),
		{ID: "n2#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "opening", Narration: true},
		{ID: "fold:t1#0", Seq: 3, Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 2, Tools: 1, ThroughSeq: 4, ThroughID: "t2#0"}},
		assistantItem(5, "done"),
	}
	c.Store(k, s, Query{turns: 1, foldWork: true}, latestPage("h", false, authoritative...))
	got, ok := c.Lookup(k, s, Query{turns: 1, foldWork: true})
	if !ok || !reflect.DeepEqual(got.Items(), authoritative) {
		t.Fatalf("folded lookup = %+v, ok=%v", got.Items(), ok)
	}
	// A different fold page shape must not reuse a folded entry synthesized for another request.
	if _, ok := c.Lookup(k, s, Query{turns: 2, foldWork: true}); ok {
		t.Fatal("folded entry served a different turns request")
	}
	if _, ok := c.Lookup(k, s, Query{turns: 1}); ok {
		t.Fatal("folded entry served unfolded request")
	}
	if _, ok := c.Stale(k, s, Query{turns: 2, foldWork: true}); ok {
		t.Fatal("stale folded entry served a different turns request")
	}
	// The exact folded query can still be served while offline, still marked stale.
	if stale, ok := c.Stale(k, s, Query{turns: 1, foldWork: true}); !ok || !stale.Stale() || !reflect.DeepEqual(stale.Items(), authoritative) {
		t.Fatalf("stale folded lookup = %+v, ok=%v", stale.Items(), ok)
	}
}

func TestFoldEntryDoesNotServeUnfoldedOrOtherRequests(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{rev: 1}
	c.Store(k, s, Query{turns: 1, foldWork: true}, latestPage("h", false, userItem(1, "q"), assistantItem(2, "a")))
	if _, ok := c.Lookup(k, s, Query{turns: 1}); ok {
		t.Fatal("folded entry served unfolded request")
	}
	if _, ok := c.Lookup(k, s, Query{turns: 2, foldWork: true}); ok {
		t.Fatal("folded entry served a different turns request")
	}
	if _, ok := c.Lookup(k, s, Query{turns: 1, foldWork: true}); !ok {
		t.Fatal("folded entry did not serve folded request")
	}
}

func TestFoldBackgroundEntryIsolatedFromOtherShapes(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{rev: 1}
	bg := []proto.Item{
		userItem(1, "q1"),
		assistantItem(2, "a1"),
		{ID: "fold:u10", Seq: 10, Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Scope: proto.FoldScopeBackground, Rounds: 29, ThroughSeq: 120}},
		userItem(121, "q2"),
		assistantItem(122, "a2"),
	}
	bgQuery := Query{turns: 2, foldBackground: true}
	c.Store(k, s, bgQuery, latestPage("h", false, bg...))
	if got, ok := c.Lookup(k, s, bgQuery); !ok || !reflect.DeepEqual(got.Items(), bg) {
		t.Fatalf("background fold query = %+v ok=%v", got.Items(), ok)
	}
	// Other turns counts and fold_work/raw shapes must not reuse it.
	if _, ok := c.Lookup(k, s, Query{turns: 1, foldBackground: true}); ok {
		t.Fatal("background entry served a different turns query")
	}
	if _, ok := c.Lookup(k, s, Query{turns: 2, foldWork: true}); ok {
		t.Fatal("background entry served fold_work query")
	}
	if _, ok := c.Lookup(k, s, Query{turns: 2}); ok {
		t.Fatal("background entry served raw query")
	}
	if _, ok := c.Stale(k, s, bgQuery); !ok {
		t.Fatal("exact background query should serve stale")
	}
	if _, ok := c.Stale(k, s, Query{turns: 2, foldWork: true}); ok {
		t.Fatal("stale background entry must not serve fold_work")
	}
}

func TestFoldBackgroundFoldWorkIdentityIsolation(t *testing.T) {
	// Review #9 (P3): a fold_background=1 page is cached with one exact fold_work identity. The nested work fold is
	// present only when fold_work=1, so the two must never cross-hit or pollute each other's pages.
	bgItems := []proto.Item{
		userItem(1, "q1"),
		assistantItem(2, "a1"),
		{ID: "fold:u10", Seq: 10, Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Scope: proto.FoldScopeBackground, Rounds: 2, ThroughSeq: 12}},
		userItem(121, "q2"),
		assistantItem(122, "a2"),
	}
	page := latestPage("h", false, bgItems...)

	t.Run("fold_work=0 entry does not serve fold_work=1", func(t *testing.T) {
		var c Cache
		k := keyOf("m", "s")
		s := Session{rev: 1}
		noWork := Query{turns: 2, foldBackground: true}
		withWork := Query{turns: 2, foldBackground: true, foldWork: true}
		c.Store(k, s, noWork, page)
		if _, ok := c.Lookup(k, s, noWork); !ok {
			t.Fatal("exact fold_work=0 background query must hit")
		}
		if _, ok := c.Lookup(k, s, withWork); ok {
			t.Fatal("fold_work=1 must not reuse a fold_work=0 background entry (missing nested work folds)")
		}
	})

	t.Run("fold_work=1 entry does not serve fold_work=0", func(t *testing.T) {
		var c Cache
		k := keyOf("m", "s")
		s := Session{rev: 1}
		noWork := Query{turns: 2, foldBackground: true}
		withWork := Query{turns: 2, foldBackground: true, foldWork: true}
		c.Store(k, s, withWork, page)
		if _, ok := c.Lookup(k, s, withWork); !ok {
			t.Fatal("exact fold_work=1 background query must hit")
		}
		if _, ok := c.Lookup(k, s, noWork); ok {
			t.Fatal("fold_work=0 must not reuse a fold_work=1 background entry (unexpected nested work folds)")
		}
	})

	t.Run("fold_background=1&fold_work=1 entry does not serve fold_work=1 without fold_background", func(t *testing.T) {
		var c Cache
		k := keyOf("m", "s")
		s := Session{rev: 1}
		bgWithWork := Query{turns: 2, foldBackground: true, foldWork: true}
		workOnly := Query{turns: 2, foldWork: true}
		c.Store(k, s, bgWithWork, page)
		if _, ok := c.Lookup(k, s, bgWithWork); !ok {
			t.Fatal("exact fold_background=1&fold_work=1 query must hit")
		}
		if got, ok := c.Lookup(k, s, workOnly); ok {
			t.Fatalf("fold_work=1 without fold_background must not reuse a fold_background=1&fold_work=1 entry: %+v", got.Items())
		}
		if got, ok := c.Stale(k, s, workOnly); ok {
			t.Fatalf("stale fold_work=1 without fold_background must not reuse a fold_background=1&fold_work=1 entry: %+v", got.Items())
		}
	})

	t.Run("non-latest or non-turns fold_background=1 does not hit or overwrite raw entry", func(t *testing.T) {
		var c Cache
		k := keyOf("m", "s")
		s := Session{rev: 1}
		rawItems := []proto.Item{
			userItem(1, "q1"),
			assistantItem(2, "a1"),
			userItem(3, "q2"),
			assistantItem(4, "a2"),
		}
		rawQuery := Query{turns: 2}
		c.Store(k, s, rawQuery, latestPage("h", false, rawItems...))

		// Scrolling up with fold_background=1 (before_seq > 0) must miss to the node so the node can fold background rounds.
		if got, ok := c.Lookup(k, s, Query{turns: 2, beforeSeq: 4, foldBackground: true}); ok {
			t.Fatalf("before_seq fold_background=1 query must not reuse raw entry: %+v", got.Items())
		}
		// A limit-based fold_background=1 query is not a supported backgroundFoldQuery and must neither hit raw nor clobber it.
		if got, ok := c.Lookup(k, s, Query{limit: 80, foldBackground: true}); ok {
			t.Fatalf("limit fold_background=1 query must not reuse raw entry: %+v", got.Items())
		}
		c.Store(k, s, Query{limit: 80, foldBackground: true, foldWork: true}, page)
		if _, ok := c.Lookup(k, s, rawQuery); !ok {
			t.Fatal("storing an unsupported non-turns fold_background=1 page must not evict an existing raw entry")
		}
	})
}

func TestQueryFromFoldBackground(t *testing.T) {
	q := QueryFrom(url.Values{"fold_background": {"1"}, "turns": {"2"}})
	if !q.foldBackground || q.turns != 2 || !q.backgroundFoldQuery() {
		t.Fatalf("QueryFrom = %+v", q)
	}
	// Cursor/range/strict shapes are not the supported latest-turn background fold.
	for _, bad := range []Query{
		{foldBackground: true, turns: 2, after: true},
		{foldBackground: true, turns: 2, beforeSeq: 3},
		{foldBackground: true, turns: 2, foldRange: true},
		{foldBackground: true, turns: 2, strict: true},
		{foldBackground: true, turns: 0},
	} {
		if bad.backgroundFoldQuery() {
			t.Fatalf("unsupported shape accepted: %+v", bad)
		}
	}
}

func TestFoldItemWithoutLatestThinkingCountsAndCaches(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	folded := proto.Item{ID: "fold:t1#0", Seq: 2, Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 1, Tools: 1, ThroughSeq: 2}}
	withThought := proto.Item{ID: "fold:t2#0", Seq: 4, Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{
		Items: 1, Thoughts: 1, ThroughSeq: 4,
		LatestThinking: &proto.Item{ID: "th#0", Seq: 3, Role: "assistant", Kind: proto.KindThinking, Text: "thinking"},
	}}
	page := latestPage("h", false, userItem(1, "q"), folded, assistantItem(3, "a"), withThought)
	c.Store(k, s, Query{turns: 2, foldWork: true}, page)
	got, ok := c.Lookup(k, s, Query{turns: 2, foldWork: true})
	if !ok || len(got.Items()) != 4 {
		t.Fatalf("fold cache entry = %+v, ok=%v", got.Items(), ok)
	}
}

func TestAfterSeqCappedAdvanceClearsAtEnd(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	c.Store(k, s, Query{turns: 2}, latestPage("h", false, userItem(1, "q"), assistantItem(2, "a")))
	// An overlapping after_seq page that advances coverage while more_after is true must clear atEnd.
	fs, ts := ptr(2), ptr(4)
	c.Store(k, s, Query{after: true, afterSeq: 2}, Page{
		items: []proto.Item{userItem(3, "q2"), assistantItem(4, "a2")}, moreAfter: true,
		span: Span{history: "h", fromSeq: fs, toSeq: ts},
	})
	if _, ok := c.Lookup(k, s, Query{turns: 2}); ok {
		t.Fatal("capped more_after overlap still claims the transcript end")
	}
	if _, ok := c.Lookup(k, s, Query{after: true, afterSeq: 4}); ok {
		t.Fatal("capped more_after overlap served an empty end page")
	}
	fs2, ts2 := ptr(4), ptr(6)
	c.Store(k, s, Query{after: true, afterSeq: 4}, Page{
		items: []proto.Item{userItem(5, "q3"), assistantItem(6, "a3")},
		span:  Span{history: "h", fromSeq: fs2, toSeq: ts2},
	})
	if got, ok := c.Lookup(k, s, Query{limit: 10}); !ok || len(got.Items()) != 6 {
		t.Fatalf("completed tail = %+v, ok=%v", got.Items(), ok)
	}

	// The absorb branch has the same cleared-end requirement.
	var c2 Cache
	k2 := keyOf("m", "s2")
	c2.Store(k2, s, Query{turns: 2}, Page{
		items: []proto.Item{userItem(5, "q5"), assistantItem(6, "a6")}, hasMore: true, span: Span{history: "h", toSeq: ptr(6)},
	})
	c2.Store(k2, s, Query{after: true, afterSeq: 0}, Page{
		items: []proto.Item{userItem(1, "q1"), assistantItem(2, "a2")}, moreAfter: true,
		span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(8)},
	})
	if _, ok := c2.Lookup(k2, s, Query{turns: 2}); ok {
		t.Fatal("capped more_after absorb still claims the transcript end")
	}
	if _, ok := c2.Lookup(k2, s, Query{after: true, afterSeq: 8}); ok {
		t.Fatal("capped more_after absorb served an empty end page")
	}
}

func TestPushMoreAfterDoesNotClaimEnd(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	c.ApplyPush(k, s, Span{history: "h", fromSeq: ptr(0), toSeq: ptr(2)}, true, []proto.Item{userItem(1, "q"), assistantItem(2, "a")})
	if _, ok := c.Lookup(k, s, Query{turns: 2}); ok {
		t.Fatal("capped push seed claimed the transcript end")
	}
	if _, ok := c.Lookup(k, s, Query{after: true, afterSeq: 2}); ok {
		t.Fatal("capped push seed served an after_seq end page")
	}
	c.ApplyPush(k, s, Span{history: "h", fromSeq: ptr(2), toSeq: ptr(4)}, false, []proto.Item{userItem(3, "q2"), assistantItem(4, "a2")})
	if got, ok := c.Lookup(k, s, Query{turns: 2}); !ok || len(got.Items()) != 4 {
		t.Fatalf("completed push tail = %+v, ok=%v", got.Items(), ok)
	}

	// Extending an existing complete entry with a capped catch-up push clears atEnd.
	k2 := keyOf("m", "s2")
	c.Store(k2, s, Query{turns: 2}, latestPage("h", false, userItem(1, "q"), assistantItem(2, "a")))
	c.ApplyPush(k2, s, Span{history: "h", fromSeq: ptr(2), toSeq: ptr(4)}, true, []proto.Item{userItem(3, "q2"), assistantItem(4, "a2")})
	if _, ok := c.Lookup(k2, s, Query{turns: 2}); ok {
		t.Fatal("capped catch-up push left the entry claiming end")
	}
	if _, ok := c.Lookup(k2, s, Query{after: true, afterSeq: 4}); ok {
		t.Fatal("capped catch-up push served an empty after_seq page")
	}
	c.ApplyPush(k2, s, Span{history: "h", fromSeq: ptr(4), toSeq: ptr(5)}, false, []proto.Item{assistantItem(5, "a3")})
	if got, ok := c.Lookup(k2, s, Query{after: true, afterSeq: 4}); !ok || len(got.Items()) != 1 || got.Items()[0].Seq != 5 {
		t.Fatalf("completed catch-up push = %+v, ok=%v", got.Items(), ok)
	}
}

func TestAfterSeqReplacesFoldedEntryInsteadOfMixingRawRows(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	folded := []proto.Item{
		userItem(1, "q"),
		{ID: "fold:t1#0", Seq: 2, Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 2, Tools: 1, ThroughSeq: 3, ThroughID: "t2#0"}},
		assistantItem(4, "done"),
	}
	c.Store(k, s, Query{turns: 1, foldWork: true}, latestPage("h", false, folded...))
	c.Store(k, s, Query{after: true, afterSeq: 1}, Page{
		items: []proto.Item{
			{ID: "t1#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
			{ID: "t2#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "contents"},
		},
		span: Span{history: "h", fromSeq: ptr(1), toSeq: ptr(3)},
	})
	if _, ok := c.Lookup(k, s, Query{turns: 1, foldWork: true}); ok {
		t.Fatal("folded entry survived an after_seq merge into a mixed fold")
	}
	got, ok := c.Lookup(k, s, Query{after: true, afterSeq: 1})
	if !ok || len(got.Items()) != 2 || got.Items()[0].Kind != proto.KindToolUse || got.Items()[1].Kind != proto.KindToolResult {
		t.Fatalf("unfolded replacement after_seq = %+v, ok=%v", got.Items(), ok)
	}
}

func TestLazyImagesEntryIsNotServedToNonLazyRequests(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	lazyImage := proto.Item{ID: "img#0", Seq: 1, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}}
	fullImage := proto.Item{ID: "img#0", Seq: 1, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: "aGVsbG8="}}
	c.Store(k, s, Query{turns: 1, lazyImages: true}, latestPage("h", false, lazyImage, assistantItem(2, "a")))
	if _, ok := c.Lookup(k, s, Query{turns: 1, lazyImages: true}); !ok {
		t.Fatal("lazy entry did not serve a lazy request")
	}
	if _, ok := c.Lookup(k, s, Query{turns: 1}); ok {
		t.Fatal("lazy placeholder entry served a non-lazy request")
	}
	if _, ok := c.Stale(k, s, Query{turns: 1}); ok {
		t.Fatal("lazy placeholder entry served a stale non-lazy request")
	}
	// A full-image response replaces it and serves both image modes.
	c.Store(k, s, Query{turns: 1}, latestPage("h", false, fullImage, assistantItem(2, "a")))
	got, ok := c.Lookup(k, s, Query{turns: 1})
	if !ok || len(got.Items()) != 2 || got.Items()[0].Image == nil || got.Items()[0].Image.Data != "aGVsbG8=" {
		t.Fatalf("full image lookup = %+v, ok=%v", got.Items(), ok)
	}
	if _, ok := c.Lookup(k, s, Query{turns: 1, lazyImages: true}); !ok {
		t.Fatal("full entry did not serve a lazy request")
	}

	// A live push carrying an image placeholder cannot satisfy a later non-lazy request either.
	k2 := keyOf("m", "s2")
	c.ApplyPush(k2, s, Span{history: "h", fromSeq: ptr(0), toSeq: ptr(1)}, false, []proto.Item{lazyImage})
	if _, ok := c.Lookup(k2, s, Query{turns: 1}); ok {
		t.Fatal("lazy placeholder push served a non-lazy request")
	}
	if _, ok := c.Lookup(k2, s, Query{turns: 1, lazyImages: true}); !ok {
		t.Fatal("lazy placeholder push did not serve a lazy request")
	}
}

func TestCachePreservesTailBranchesAndCommittedToSeq(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	branches := []proto.BranchSummary{{BranchID: "br_tail1", Preview: "old"}}
	committed := 1
	page := latestPage("h", false, userItem(1, "q"), assistantItem(2, "a"))
	page.tailBranches, page.committedToSeq = branches, &committed
	c.Store(k, s, Query{turns: 2}, page)
	branches[0].Preview, committed = "mutated", 99
	got, ok := c.Lookup(k, s, Query{turns: 2})
	if !ok || len(got.tailBranches) != 1 || got.tailBranches[0].BranchID != "br_tail1" || got.tailBranches[0].Preview != "old" ||
		got.committedToSeq == nil || *got.committedToSeq != 1 {
		t.Fatalf("stored metadata = %+v, committed=%v, ok=%v", got.tailBranches, got.committedToSeq, ok)
	}
	got.tailBranches[0].Preview, *got.committedToSeq = "changed", 42
	again, _ := c.Lookup(k, s, Query{turns: 2})
	if again.tailBranches[0].Preview != "old" || *again.committedToSeq != 1 {
		t.Fatalf("served metadata was not cloned: %+v, %v", again.tailBranches, *again.committedToSeq)
	}
	encoded, err := json.Marshal(again)
	if err != nil || !strings.Contains(string(encoded), `"tail_branches"`) || !strings.Contains(string(encoded), `"committed_to_seq":1`) {
		t.Fatalf("encoded page missing metadata: %s, err=%v", encoded, err)
	}
	after, ok := c.Lookup(k, s, Query{after: true, afterSeq: 2})
	if !ok || len(after.tailBranches) != 1 || after.committedToSeq == nil || *after.committedToSeq != 1 {
		t.Fatalf("after_seq metadata = %+v, committed=%v, ok=%v", after.tailBranches, after.committedToSeq, ok)
	}
	c.ApplyPush(k, s, Span{history: "h", fromSeq: ptr(2), toSeq: ptr(4)}, false, []proto.Item{userItem(3, "q2"), assistantItem(4, "a2")})
	afterPush, ok := c.Lookup(k, s, Query{turns: 2})
	if !ok || len(afterPush.tailBranches) != 1 || afterPush.tailBranches[0].Preview != "old" || afterPush.committedToSeq == nil || *afterPush.committedToSeq != 1 {
		t.Fatalf("metadata lost after push: %+v, %v, ok=%v", afterPush.tailBranches, afterPush.committedToSeq, ok)
	}
	committed2 := 12
	nextBranches := []proto.BranchSummary{{BranchID: "br_tail2", Preview: "new"}}
	c.Store(k, s, Query{after: true, afterSeq: 4}, Page{
		items: []proto.Item{assistantItem(5, "a3")}, span: Span{history: "h", fromSeq: ptr(4), toSeq: ptr(5)},
		tailBranches: nextBranches, committedToSeq: &committed2,
	})
	updated, ok := c.Lookup(k, s, Query{turns: 2})
	if !ok || len(updated.tailBranches) != 1 || updated.tailBranches[0].BranchID != "br_tail2" || updated.committedToSeq == nil || *updated.committedToSeq != 12 {
		t.Fatalf("updated metadata = %+v, committed=%v, ok=%v", updated.tailBranches, updated.committedToSeq, ok)
	}
}

func TestPageMarshalJSONPreservesHTML(t *testing.T) {
	raw, err := Page{items: []proto.Item{{ID: "t1#0", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "<b>&amp;</b>"}}}.MarshalJSON()
	if err != nil || !strings.Contains(string(raw), `<b>&amp;</b>`) || strings.Contains(string(raw), `\u003c`) {
		t.Fatalf("encoded page = %s, err=%v", raw, err)
	}
}

func TestPageNextBeforeSeqRoundTrip(t *testing.T) {
	raw, err := Page{nextBeforeSeq: 9}.MarshalJSON()
	if err != nil || !strings.Contains(string(raw), `"next_before_seq":9`) {
		t.Fatalf("encoded page = %s, err=%v", raw, err)
	}
	var p Page
	if err := json.Unmarshal(raw, &p); err != nil || p.NextBeforeSeq() != 9 {
		t.Fatalf("decoded cursor = %d, err=%v", p.nextBeforeSeq, err)
	}
}

func TestFoldedCacheHitReappliesRequestedWindow(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	items := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), assistantItem(4, "a2")}
	c.Store(k, s, Query{turns: 1, foldWork: true}, latestPage("h", false, items...))
	got, ok := c.Lookup(k, s, Query{turns: 1, foldWork: true})
	if !ok || len(got.Items()) != 2 || got.Items()[0].Seq != 3 || got.Items()[1].Seq != 4 || !got.HasMore() {
		t.Fatalf("folded turns window = %+v, ok=%v", got.Items(), ok)
	}
	var c2 Cache
	c2.Store(k, s, Query{limit: 2, foldWork: true}, latestPage("h", false, items...))
	got, ok = c2.Lookup(k, s, Query{limit: 2, foldWork: true})
	if !ok || len(got.Items()) != 2 || got.Items()[0].Seq != 3 || got.Items()[1].Seq != 4 || !got.HasMore() {
		t.Fatalf("folded limit window = %+v, ok=%v", got.Items(), ok)
	}

	// Repeated latest folded responses with overlapping coverage replace the previous window instead of
	// accumulating older pages in one entry.
	var c3 Cache
	c3.Store(k, s, Query{turns: 1, foldWork: true}, latestPage("h", true, userItem(1, "q1"), assistantItem(2, "a1")))
	next := latestPage("h", true, userItem(3, "q2"), assistantItem(4, "a2"))
	next.span.clearFloorSeq = nil
	c3.Store(k, s, Query{turns: 1, foldWork: true}, next)
	got, ok = c3.Lookup(k, s, Query{turns: 1, foldWork: true})
	if !ok || len(got.Items()) != 2 || got.Items()[0].Seq != 3 || got.Items()[1].Seq != 4 {
		t.Fatalf("overlapping folded replacement = %+v, ok=%v", got.Items(), ok)
	}
}

func TestAfterSeqCompleteReadClearsCommittedWatermark(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	committed := 2
	first := latestPage("h", false, userItem(1, "q"), assistantItem(2, "a"))
	first.committedToSeq = &committed
	c.Store(k, s, Query{turns: 2}, first)
	c.Store(k, s, Query{after: true, afterSeq: 2}, Page{
		items: []proto.Item{userItem(3, "q2"), assistantItem(4, "a2")}, span: Span{history: "h", fromSeq: ptr(2), toSeq: ptr(4)},
	})
	got, ok := c.Lookup(k, s, Query{turns: 2})
	if !ok || got.committedToSeq != nil {
		t.Fatalf("overlap complete after_seq kept watermark: %v, ok=%v", got.committedToSeq, ok)
	}

	// The absorb branch clears it too, while a capped partial response keeps the previous watermark.
	var c2 Cache
	k2 := keyOf("m", "s2")
	committed2 := 4
	second := Page{items: []proto.Item{userItem(5, "q5"), assistantItem(6, "a6")}, hasMore: true, span: Span{history: "h", toSeq: ptr(6)}, committedToSeq: &committed2}
	c2.Store(k2, s, Query{turns: 2}, second)
	c2.Store(k2, s, Query{after: true, afterSeq: 0}, Page{
		items: []proto.Item{userItem(1, "q1"), assistantItem(2, "a2")}, moreAfter: true, span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(8)},
	})
	if e := c2.entries[k2]; e == nil || e.committedToSeq == nil || *e.committedToSeq != 4 {
		t.Fatalf("capped after_seq cleared watermark: %+v", e)
	}
	c2.Store(k2, s, Query{after: true, afterSeq: 0}, Page{
		items: []proto.Item{userItem(1, "q1"), assistantItem(2, "a2")}, span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(8)},
	})
	if e := c2.entries[k2]; e == nil || e.committedToSeq != nil {
		t.Fatalf("absorb complete after_seq kept watermark: %+v", e)
	}
}

func TestUnsafeAfterSeqReadsDoNotClearCommittedWatermark(t *testing.T) {
	makeEntry := func(committed int, items ...proto.Item) (*Cache, Key, Session) {
		var c Cache
		k := keyOf("m", "s")
		s := Session{listed: true, rev: 1}
		p := latestPage("h", false, items...)
		p.committedToSeq = ptr(committed)
		c.Store(k, s, Query{turns: 2}, p)
		return &c, k, s
	}
	items := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), assistantItem(4, "a2")}

	// An empty complete read at the tip does not reread the projected tail.
	c, k, s := makeEntry(3, items...)
	c.Store(k, s, Query{after: true, afterSeq: 4}, Page{
		span: Span{history: "h", fromSeq: ptr(4), toSeq: ptr(4)},
	})
	if e := c.entries[k]; e == nil || e.committedToSeq == nil || *e.committedToSeq != 3 {
		t.Fatalf("empty after_seq cleared watermark: %+v", e)
	}
	// An empty read starting at or below the watermark is also not a reread.
	c2, k2, s2 := makeEntry(3, items...)
	c2.Store(k2, s2, Query{after: true, afterSeq: 1}, Page{
		span: Span{history: "h", fromSeq: ptr(1), toSeq: ptr(4)},
	})
	if e := c2.entries[k2]; e == nil || e.committedToSeq == nil || *e.committedToSeq != 3 {
		t.Fatalf("empty anchored after_seq cleared watermark: %+v", e)
	}

	// A complete read starting above the old watermark did not reread the projected tail.
	c3, k3, s3 := makeEntry(2, items...)
	c3.Store(k3, s3, Query{after: true, afterSeq: 3}, Page{
		items: []proto.Item{assistantItem(4, "a2")}, span: Span{history: "h", fromSeq: ptr(3), toSeq: ptr(4)},
	})
	if e := c3.entries[k3]; e == nil || e.committedToSeq == nil || *e.committedToSeq != 2 {
		t.Fatalf("read above watermark cleared watermark: %+v", e)
	}

	// A complete answer ending below the cached tip cannot settle the watermark and changes nothing.
	c4, k4, s4 := makeEntry(2, items...)
	c4.Store(k4, s4, Query{after: true, afterSeq: 1}, Page{
		items: []proto.Item{assistantItem(2, "a1"), userItem(3, "q2")}, span: Span{history: "h", fromSeq: ptr(1), toSeq: ptr(3)},
	})
	e := c4.entries[k4]
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 2 || e.coveredTo != 4 || len(e.items) != 4 {
		t.Fatalf("shrinking reread settled or dropped cached tail: %+v", e)
	}
}

func TestSafeCompleteRereadDropsProjectedTailAndClearsWatermark(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	projected := []proto.Item{
		userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"),
		{ID: "proj4#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "optimistic 4"},
		{ID: "proj5#0", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "optimistic 5"},
		{ID: "proj6#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "optimistic 6"},
		{ID: "proj7#0", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "optimistic 7"},
	}
	page := latestPage("h", false, projected...)
	page.committedToSeq = ptr(3)
	c.Store(k, s, Query{turns: 2}, page)

	persisted := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("persisted%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("persisted %d", seq)}
	}
	// First capped page of a reread anchored at or below the watermark drops old projected rows in its range.
	c.Store(k, s, Query{after: true, afterSeq: 0}, Page{
		items:     []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), persisted(4), persisted(5)},
		moreAfter: true, span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(5)},
	})
	e := c.entries[k]
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 3 || e.rereadThrough == nil || *e.rereadThrough != 5 {
		t.Fatalf("capped reread state = %+v", e)
	}
	for _, it := range e.items {
		if it.ID == "proj4#0" || it.ID == "proj5#0" {
			t.Fatalf("superseded projected item survived first page: %s", it.ID)
		}
	}

	// The tracked continuation reaches the old cached tip: drop the remaining projected rows before merging.
	c.Store(k, s, Query{after: true, afterSeq: 5}, Page{
		items: []proto.Item{persisted(6), persisted(7)},
		span:  Span{history: "h", fromSeq: ptr(5), toSeq: ptr(7)},
	})
	e = c.entries[k]
	if e == nil || e.committedToSeq != nil || e.rereadThrough != nil {
		t.Fatalf("settled reread metadata = %+v", e)
	}
	seen := map[int]string{}
	for _, it := range e.items {
		if old, dup := seen[it.Seq]; dup && old != it.ID {
			t.Fatalf("duplicate copies remain at seq %d: %s and %s", it.Seq, old, it.ID)
		}
		seen[it.Seq] = it.ID
		if strings.HasPrefix(it.ID, "proj") {
			t.Fatalf("superseded projected item remained after settle: %s", it.ID)
		}
	}
	if len(e.items) != 7 {
		t.Fatalf("settled items = %d, want 7", len(e.items))
	}
}

func TestAfterSeqWatermarkRereadCursorsMissToAuthoritativeStore(t *testing.T) {
	projected := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("proj%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("optimistic %d", seq)}
	}
	persisted := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("persisted%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("persisted %d", seq)}
	}
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	items := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), projected(4), projected(5), projected(6), projected(7)}
	page := latestPage("h", false, items...)
	page.committedToSeq = ptr(3)
	c.Store(k, s, Query{turns: 2}, page)

	// Reread cursors at or below the watermark must miss the cache both online and offline.
	for _, n := range []int{0, 3} {
		if _, ok := c.Lookup(k, s, Query{after: true, afterSeq: n}); ok {
			t.Fatalf("after_seq=%d at/below watermark hit fresh cache", n)
		}
		if _, ok := c.Stale(k, s, Query{after: true, afterSeq: n}); ok {
			t.Fatalf("after_seq=%d at/below watermark hit stale cache", n)
		}
	}
	// An after_seq cursor above the watermark is not a reread cursor and still hits.
	if _, ok := c.Lookup(k, s, Query{after: true, afterSeq: 5}); !ok {
		t.Fatal("after_seq above watermark missing without a reread in progress")
	}
	// After the miss, the authoritative response reaches Store and settles the watermark, dropping old projections.
	c.Store(k, s, Query{after: true, afterSeq: 0}, Page{
		items: []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), persisted(4), persisted(5), persisted(6), persisted(7)},
		span:  Span{history: "h", fromSeq: ptr(0), toSeq: ptr(7)},
	})
	e := c.entries[k]
	if e == nil || e.committedToSeq != nil {
		t.Fatalf("authoritative reread did not clear watermark: %+v", e)
	}
	for _, it := range e.items {
		if strings.HasPrefix(it.ID, "proj") {
			t.Fatalf("authoritative reread kept superseded projection %s", it.ID)
		}
	}
	got, ok := c.Lookup(k, s, Query{turns: 2})
	if !ok || len(got.Items()) != 7 || got.committedToSeq != nil {
		t.Fatalf("settled cache lookup = %+v, ok=%v", got, ok)
	}

	// A capped reread tracks its continuation cursor, which must also miss until the authoritative page arrives.
	var c2 Cache
	k2 := keyOf("m", "s2")
	page2 := latestPage("h", false, items...)
	page2.committedToSeq = ptr(3)
	c2.Store(k2, s, Query{turns: 2}, page2)
	c2.Store(k2, s, Query{after: true, afterSeq: 0}, Page{
		items:     []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), persisted(4), persisted(5)},
		moreAfter: true, span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(5)},
	})
	if e := c2.entries[k2]; e == nil || e.rereadThrough == nil || *e.rereadThrough != 5 || e.committedToSeq == nil || *e.committedToSeq != 3 {
		t.Fatalf("capped reread state = %+v", e)
	}
	if _, ok := c2.Lookup(k2, s, Query{after: true, afterSeq: 5}); ok {
		t.Fatal("capped reread continuation cursor hit fresh cache")
	}
	if _, ok := c2.Stale(k2, s, Query{after: true, afterSeq: 5}); ok {
		t.Fatal("capped reread continuation cursor hit stale cache")
	}
	c2.Store(k2, s, Query{after: true, afterSeq: 5}, Page{
		items: []proto.Item{persisted(6), persisted(7)}, span: Span{history: "h", fromSeq: ptr(5), toSeq: ptr(7)},
	})
	e2 := c2.entries[k2]
	if e2 == nil || e2.committedToSeq != nil || e2.rereadThrough != nil || len(e2.items) != 7 {
		t.Fatalf("continued authoritative reread state = %+v", e2)
	}
	for _, it := range e2.items {
		if strings.HasPrefix(it.ID, "proj") {
			t.Fatalf("continued authoritative reread kept superseded projection %s", it.ID)
		}
	}
}

func TestShortFinalContinuationKeepsRereadGuard(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	projected := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("proj%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("optimistic %d", seq)}
	}
	persisted := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("persisted%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("persisted %d", seq)}
	}
	items := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), projected(4), projected(5), projected(6), projected(7)}
	page := latestPage("h", false, items...)
	page.committedToSeq = ptr(3)
	c.Store(k, s, Query{turns: 2}, page)
	c.Store(k, s, Query{after: true, afterSeq: 0}, Page{
		items:     []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), persisted(4), persisted(5)},
		moreAfter: true, span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(5)},
	})
	// A final continuation that stops below the cached tip must keep the guard and continuation cursor intact.
	c.Store(k, s, Query{after: true, afterSeq: 5}, Page{
		items: []proto.Item{persisted(6)}, span: Span{history: "h", fromSeq: ptr(5), toSeq: ptr(6)},
	})
	e := c.entries[k]
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 3 || e.rereadThrough == nil || *e.rereadThrough != 5 || e.coveredTo != 7 {
		t.Fatalf("short final continuation changed reread state: %+v", e)
	}
	if _, ok := c.Lookup(k, s, Query{after: true, afterSeq: 5}); ok {
		t.Fatal("short final continuation let after_seq=5 hit the cache")
	}
	if _, ok := c.Stale(k, s, Query{after: true, afterSeq: 5}); ok {
		t.Fatal("short final continuation let stale after_seq=5 hit the cache")
	}
	// A full continuation still settles the reread and clears both the watermark and the guard.
	c.Store(k, s, Query{after: true, afterSeq: 5}, Page{
		items: []proto.Item{persisted(6), persisted(7)}, span: Span{history: "h", fromSeq: ptr(5), toSeq: ptr(7)},
	})
	e = c.entries[k]
	if e == nil || e.committedToSeq != nil || e.rereadThrough != nil || len(e.items) != 7 {
		t.Fatalf("full continuation state = %+v", e)
	}
	for _, it := range e.items {
		if strings.HasPrefix(it.ID, "proj") {
			t.Fatalf("full continuation kept superseded projection %s", it.ID)
		}
	}
}

func TestNonOverlapCappedRereadTracksContinuation(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	proj := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("proj%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("optimistic %d", seq)}
	}
	persisted := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("persisted%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("persisted %d", seq)}
	}
	// The first cached item is seq 6, so coveredFrom is 5 and the first capped page ending at 4 strictly takes
	// the to < coveredFrom branch.
	page := latestPage("h", true, userItem(6, "q6"), proj(7), proj(8), proj(9))
	page.committedToSeq = ptr(3)
	c.Store(k, s, Query{turns: 2}, page)
	c.Store(k, s, Query{after: true, afterSeq: 0}, Page{
		items:     []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), persisted(3), persisted(4)},
		moreAfter: true, span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(4)},
	})
	e := c.entries[k]
	if e == nil || e.rereadThrough == nil || *e.rereadThrough != 4 || e.committedToSeq == nil || *e.committedToSeq != 3 ||
		e.coveredFrom != 5 || e.projectionFrontier != 4 {
		t.Fatalf("non-overlap capped reread state = %+v", e)
	}
	if _, ok := c.Lookup(k, s, Query{after: true, afterSeq: 4}); ok {
		t.Fatal("non-overlap continuation cursor hit the cache")
	}
	// The continuation that reaches the cached tip prunes the old projections and settles the watermark.
	c.Store(k, s, Query{after: true, afterSeq: 4}, Page{
		items: []proto.Item{persisted(5), persisted(6), persisted(7), persisted(8), persisted(9)},
		span:  Span{history: "h", fromSeq: ptr(4), toSeq: ptr(9)},
	})
	e = c.entries[k]
	if e == nil || e.committedToSeq != nil || e.rereadThrough != nil || e.coveredTo != 9 || len(e.items) != 5 {
		t.Fatalf("non-overlap settled state = %+v", e)
	}
	seen := map[int]string{}
	for _, it := range e.items {
		if strings.HasPrefix(it.ID, "proj") {
			t.Fatalf("non-overlap continuation kept superseded projection %s", it.ID)
		}
		if old, dup := seen[it.Seq]; dup && old != it.ID {
			t.Fatalf("duplicate copies at seq %d: %s and %s", it.Seq, old, it.ID)
		}
		seen[it.Seq] = it.ID
	}
}

func TestCappedCommittedWatermarkDoesNotRaiseRereadFloorEarly(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	proj := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("proj%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("optimistic %d", seq)}
	}
	persisted := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("persisted%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("persisted %d", seq)}
	}
	items := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), proj(4), proj(5), proj(6), proj(7), proj(8), proj(9), proj(10)}
	page := latestPage("h", false, items...)
	page.committedToSeq = ptr(3)
	c.Store(k, s, Query{turns: 2}, page)

	// The capped page reports a newer committed watermark (8) above this page's to_seq (5).
	c.Store(k, s, Query{after: true, afterSeq: 0}, Page{
		items:     []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), persisted(4), persisted(5)},
		moreAfter: true, committedToSeq: ptr(8), span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(5)},
	})
	e := c.entries[k]
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 8 || e.rereadThrough == nil || *e.rereadThrough != 5 || e.rereadFloor != 3 {
		t.Fatalf("raised-watermark capped reread state = %+v", e)
	}
	for _, it := range e.items {
		if it.ID == "proj4#0" || it.ID == "proj5#0" {
			t.Fatalf("first capped page kept superseded projection %s", it.ID)
		}
	}

	// The continuation has not covered the raised watermark yet: it must still prune (5,7] and keep the
	// original reread floor rather than jumping to 8.
	c.Store(k, s, Query{after: true, afterSeq: 5}, Page{
		items:     []proto.Item{persisted(6), persisted(7)},
		moreAfter: true, span: Span{history: "h", fromSeq: ptr(5), toSeq: ptr(7)},
	})
	e = c.entries[k]
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 8 || e.rereadThrough == nil || *e.rereadThrough != 7 || e.rereadFloor != 3 {
		t.Fatalf("continuation state before watermark coverage = %+v", e)
	}
	for _, it := range e.items {
		if it.ID == "proj6#0" || it.ID == "proj7#0" {
			t.Fatalf("continuation before watermark coverage kept superseded projection %s", it.ID)
		}
	}

	// Once the continuation covers the old cached tip and the raised watermark, the watermark settles and all
	// superseded projected rows are gone.
	c.Store(k, s, Query{after: true, afterSeq: 7}, Page{
		items: []proto.Item{persisted(8), persisted(9), persisted(10)},
		span:  Span{history: "h", fromSeq: ptr(7), toSeq: ptr(10)},
	})
	e = c.entries[k]
	if e == nil || e.committedToSeq != nil || e.rereadThrough != nil || len(e.items) != 10 {
		t.Fatalf("raised-watermark settled state = %+v", e)
	}
	seen := map[int]string{}
	for _, it := range e.items {
		if strings.HasPrefix(it.ID, "proj") {
			t.Fatalf("settled raised-watermark reread kept superseded projection %s", it.ID)
		}
		if old, dup := seen[it.Seq]; dup && old != it.ID {
			t.Fatalf("duplicate copies at seq %d: %s and %s", it.Seq, old, it.ID)
		}
		seen[it.Seq] = it.ID
	}
}

func TestSkippedContinuationAfterRaisedWatermarkDoesNotSettle(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	proj := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("proj%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("optimistic %d", seq)}
	}
	persisted := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("persisted%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("persisted %d", seq)}
	}
	items := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), proj(4), proj(5), proj(6), proj(7), proj(8), proj(9), proj(10)}
	page := latestPage("h", false, items...)
	page.committedToSeq = ptr(3)
	c.Store(k, s, Query{turns: 2}, page)
	c.Store(k, s, Query{after: true, afterSeq: 0}, Page{
		items:     []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), persisted(4), persisted(5)},
		moreAfter: true, committedToSeq: ptr(8), span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(5)},
	})
	e := c.entries[k]
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 8 || e.rereadThrough == nil || *e.rereadThrough != 5 ||
		e.rereadFloor != 3 || e.projectionFrontier != 5 {
		t.Fatalf("raised-watermark capped state = %+v", e)
	}
	before := cloneItems(e.items)

	// Native catch-up may choose the raised watermark (from=8), skipping the unreplaced 6..8 range. The page
	// must not reset the floor, merge duplicate projections, or settle the watermark.
	c.Store(k, s, Query{after: true, afterSeq: 8}, Page{
		items: []proto.Item{persisted(9), persisted(10)}, span: Span{history: "h", fromSeq: ptr(8), toSeq: ptr(10)},
	})
	e = c.entries[k]
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 8 || e.rereadThrough == nil || *e.rereadThrough != 5 ||
		e.rereadFloor != 3 || e.projectionFrontier != 5 || e.coveredTo != 10 {
		t.Fatalf("skipped continuation changed reread context: %+v", e)
	}
	if !reflect.DeepEqual(e.items, before) {
		t.Fatalf("skipped continuation merged items: %+v", e.items)
	}
	if _, ok := c.Lookup(k, s, Query{after: true, afterSeq: 8}); ok {
		t.Fatal("skipped continuation cursor hit the cache")
	}
	if _, ok := c.Stale(k, s, Query{after: true, afterSeq: 8}); ok {
		t.Fatal("skipped continuation cursor hit stale cache")
	}

	// Only a legal continuation from the continuous reread frontier (5) prunes 6..10 and settles the watermark.
	c.Store(k, s, Query{after: true, afterSeq: 5}, Page{
		items: []proto.Item{persisted(6), persisted(7), persisted(8), persisted(9), persisted(10)},
		span:  Span{history: "h", fromSeq: ptr(5), toSeq: ptr(10)},
	})
	e = c.entries[k]
	if e == nil || e.committedToSeq != nil || e.rereadThrough != nil || e.rereadFloor != 0 || len(e.items) != 10 {
		t.Fatalf("legal continuation settled state = %+v", e)
	}
	seen := map[int]string{}
	for _, it := range e.items {
		if strings.HasPrefix(it.ID, "proj") {
			t.Fatalf("legal continuation kept superseded projection %s", it.ID)
		}
		if old, dup := seen[it.Seq]; dup && old != it.ID {
			t.Fatalf("duplicate copies at seq %d: %s and %s", it.Seq, old, it.ID)
		}
		seen[it.Seq] = it.ID
	}
}

func TestNonRereadPageRaisingWatermarkKeepsUnreplacedFrontier(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	proj := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("proj%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("optimistic %d", seq)}
	}
	persisted := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("persisted%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("persisted %d", seq)}
	}
	items := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), proj(4), proj(5), proj(6), proj(7), proj(8), proj(9), proj(10)}
	page := latestPage("h", false, items...)
	page.committedToSeq = ptr(3)
	c.Store(k, s, Query{turns: 2}, page)
	before := cloneItems(c.entries[k].items)

	// A non-reread page (from=5 > watermark) reports a newer watermark 8; it must not raise the cache's
	// unreplaced projection frontier or merge uncropped rows.
	c.Store(k, s, Query{after: true, afterSeq: 5}, Page{
		items:          []proto.Item{persisted(6), persisted(7), persisted(8), persisted(9), persisted(10)},
		committedToSeq: ptr(8), span: Span{history: "h", fromSeq: ptr(5), toSeq: ptr(10)},
	})
	e := c.entries[k]
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 8 || e.rereadThrough != nil ||
		e.projectionFrontier != 3 || !e.projectionFrontierSet || !reflect.DeepEqual(e.items, before) {
		t.Fatalf("non-reread raised watermark state = %+v", e)
	}
	if _, ok := c.Lookup(k, s, Query{after: true, afterSeq: 8}); ok {
		t.Fatal("raised watermark served cached rows without a reread")
	}

	// Starting from the raised watermark still skips the unreplaced range and changes nothing.
	c.Store(k, s, Query{after: true, afterSeq: 8}, Page{
		items: []proto.Item{persisted(9), persisted(10)}, span: Span{history: "h", fromSeq: ptr(8), toSeq: ptr(10)},
	})
	e = c.entries[k]
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 8 || e.projectionFrontier != 3 || !reflect.DeepEqual(e.items, before) {
		t.Fatalf("skip after non-reread raise changed state: %+v", e)
	}

	// A reread from the original frontier (0 <= 3) crops all old projections and settles the watermark.
	full := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), persisted(4), persisted(5), persisted(6), persisted(7), persisted(8), persisted(9), persisted(10)}
	c.Store(k, s, Query{after: true, afterSeq: 0}, Page{
		items: full, span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(10)},
	})
	e = c.entries[k]
	if e == nil || e.committedToSeq != nil || e.projectionFrontierSet || e.rereadThrough != nil || len(e.items) != 10 {
		t.Fatalf("settled non-reread raise state = %+v", e)
	}
	seen := map[int]string{}
	for _, it := range e.items {
		if strings.HasPrefix(it.ID, "proj") {
			t.Fatalf("settled reread kept superseded projection %s", it.ID)
		}
		if old, dup := seen[it.Seq]; dup && old != it.ID {
			t.Fatalf("duplicate copies at seq %d: %s and %s", it.Seq, old, it.ID)
		}
		seen[it.Seq] = it.ID
	}
}

func TestCompleteRereadWithCommittedWatermarkKeepsProjectionFloor(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	proj := func(prefix string, seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("%s%d#0", prefix, seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("%s %d", prefix, seq)}
	}
	items := []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), proj("old", 4), proj("old", 5), proj("old", 6), proj("old", 7)}
	page := latestPage("h", false, items...)
	page.committedToSeq = ptr(3)
	c.Store(k, s, Query{turns: 2}, page)

	// A complete reread through 7 still reports committed_to_seq=3: rows above 3 remain projections, so the
	// cache frontier must not advance past the watermark.
	c.Store(k, s, Query{after: true, afterSeq: 0}, Page{
		items:          []proto.Item{userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), proj("projected", 4), proj("projected", 5), proj("projected", 6), proj("projected", 7)},
		committedToSeq: ptr(3), span: Span{history: "h", fromSeq: ptr(0), toSeq: ptr(7)},
	})
	e := c.entries[k]
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 3 || e.projectionFrontier != 3 || !e.projectionFrontierSet {
		t.Fatalf("complete reread raised frontier past watermark: %+v", e)
	}

	// A later authoritative reread anchored at the watermark uses the committed watermark as its floor and
	// replaces every projected row at 4..7 with the persisted IDs.
	c.Store(k, s, Query{after: true, afterSeq: 3}, Page{
		items: []proto.Item{proj("persisted", 4), proj("persisted", 5), proj("persisted", 6), proj("persisted", 7)},
		span:  Span{history: "h", fromSeq: ptr(3), toSeq: ptr(7)},
	})
	e = c.entries[k]
	if e == nil || e.committedToSeq != nil || e.projectionFrontierSet || len(e.items) != 7 {
		t.Fatalf("authoritative reread did not settle: %+v", e)
	}
	seen := map[int]string{}
	for _, it := range e.items {
		if strings.HasPrefix(it.ID, "old") || strings.HasPrefix(it.ID, "projected") {
			t.Fatalf("superseded projection survived authoritative reread: %s", it.ID)
		}
		if old, dup := seen[it.Seq]; dup && old != it.ID {
			t.Fatalf("duplicate copies at seq %d: %s and %s", it.Seq, old, it.ID)
		}
		seen[it.Seq] = it.ID
	}
}

func TestQueryFrom(t *testing.T) {
	q := QueryFrom(url.Values{
		"strict": {"1"}, "user_inputs": {"1"}, "include_before_clear": {"1"}, "through_seq": {"5"},
		"after_seq": {"7"}, "before_seq": {"3"}, "turns": {"2"}, "limit": {"50"}, "fold_work": {"1"}, "lazy_images": {"1"},
	})
	if !q.strict || !q.userInputs || !q.includeBeforeClear || !q.foldRange || !q.after || q.afterSeq != 7 ||
		q.beforeSeq != 3 || q.turns != 2 || q.limit != 50 || !q.foldWork || !q.lazyImages {
		t.Fatalf("QueryFrom = %+v", q)
	}
	if q := QueryFrom(url.Values{"after_seq": {"0"}}); !q.after || q.afterSeq != 0 {
		t.Fatalf("after_seq=0 must still be an after query: %+v", q)
	}
	if q := QueryFrom(url.Values{"through_seq": {"0"}}); q.foldRange {
		t.Fatalf("through_seq=0 is not a fold range: %+v", q)
	}
}

func TestInPlaceGrowthMaintainsTotalBytesAndEvictsOverMaxBytes(t *testing.T) {
	checkTotal := func(t *testing.T, c *Cache, label string) {
		t.Helper()
		want := 0
		for _, e := range c.entries {
			if e.bytes != entryBytes(e) {
				t.Fatalf("%s: entry %+v bytes=%d, want %d", label, e.key, e.bytes, entryBytes(e))
			}
			want += e.bytes
		}
		if c.total != want {
			t.Fatalf("%s: c.total=%d, want sum(entries)=%d", label, c.total, want)
		}
		if c.total < 0 {
			t.Fatalf("%s: c.total underflowed to %d", label, c.total)
		}
		if c.total > MaxBytes {
			t.Fatalf("%s: c.total=%d exceeds MaxBytes=%d", label, c.total, MaxBytes)
		}
	}

	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	payload := strings.Repeat("x", 64*1024)

	// 1. ApplyPush grows an existing entry in place.
	c.Store(k, s, Query{turns: 1}, latestPage("h", false, userItem(1, "q")))
	checkTotal(t, &c, "seed")
	c.ApplyPush(k, s, Span{history: "h", fromSeq: ptr(1), toSeq: ptr(2)}, false, []proto.Item{assistantItem(2, payload)})
	checkTotal(t, &c, "after ApplyPush")

	// 2. storeAfterLocked (overlap branch) grows the entry further in place.
	c.Store(k, s, Query{after: true, afterSeq: 2}, Page{
		items: []proto.Item{assistantItem(3, payload)},
		span:  Span{history: "h", fromSeq: ptr(2), toSeq: ptr(3)},
	})
	checkTotal(t, &c, "after storeAfterLocked overlap")

	// 3. storeAfterLocked (before-window absorb branch) grows a partial window in place.
	kAbsorb := keyOf("m", "absorb")
	c.Store(kAbsorb, s, Query{turns: 1}, latestPage("h", true, userItem(5, "q5")))
	checkTotal(t, &c, "absorb seed")
	c.Store(kAbsorb, s, Query{after: true, afterSeq: 1}, Page{
		items: []proto.Item{assistantItem(2, payload), assistantItem(5, payload)},
		span:  Span{history: "h", fromSeq: ptr(1), toSeq: ptr(5)},
	})
	checkTotal(t, &c, "after storeAfterLocked absorb")
	c.Invalidate("m", "absorb")
	checkTotal(t, &c, "after absorb Invalidate")

	// 4. storeLatestLocked (older page behind newer push) refreshes items in place.
	c.Store(k, s, Query{turns: 1}, latestPage("h", false, userItem(1, payload)))
	checkTotal(t, &c, "after storeLatestLocked refresh")

	// 5. Deleting the grown entry must return c.total to exactly 0 (never negative).
	c.Invalidate("m", "s")
	checkTotal(t, &c, "after Invalidate")

	// 6. Multiple sessions that start tiny and grow in place via ApplyPush must evict LRU entries at MaxBytes.
	var big Cache
	chunk := strings.Repeat("a", 3<<20) // 3 MiB (< MaxBytesPerSession = 4 MiB)
	for i := 0; i < 12; i++ {
		ki := keyOf("m", fmt.Sprintf("s%d", i))
		big.Store(ki, s, Query{turns: 1}, latestPage("h", false, userItem(1, "tiny")))
		big.ApplyPush(ki, s, Span{history: "h", fromSeq: ptr(1), toSeq: ptr(2)}, false, []proto.Item{assistantItem(2, chunk)})
		checkTotal(t, &big, fmt.Sprintf("after ApplyPush s%d", i))
	}
	if _, ok := big.Lookup(keyOf("m", "s11"), s, Query{turns: 1}); !ok {
		t.Fatal("most recently grown session was evicted")
	}
	if _, ok := big.Lookup(keyOf("m", "s0"), s, Query{turns: 1}); ok {
		t.Fatal("oldest session survived past MaxBytes")
	}
}

func TestAfterSeqMissesWhenFoldSpansCursor(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	folded := []proto.Item{
		userItem(1, "q"),
		{ID: "fold:t1#0", Seq: 2, Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 3, Tools: 2, ThroughSeq: 4, ThroughID: "t3#0"}},
		assistantItem(5, "done"),
	}
	c.Store(k, s, Query{turns: 1, foldWork: true}, latestPage("h", false, folded...))

	// Cursors before or inside the folded range [2..4] must miss so the node serves unfolded items.
	for _, afterSeq := range []int{1, 2, 3} {
		if p, ok := c.Lookup(k, s, Query{after: true, afterSeq: afterSeq}); ok {
			t.Fatalf("after_seq=%d inside/before fold [2..4] hit cache with items=%+v", afterSeq, p.Items())
		}
	}
	// Cursor at ThroughSeq=4 is strictly past the fold and can serve the unfolded trailing item seq 5.
	got, ok := c.Lookup(k, s, Query{after: true, afterSeq: 4})
	if !ok || len(got.Items()) != 1 || got.Items()[0].Seq != 5 {
		t.Fatalf("after_seq=4 past fold = %+v, ok=%v; want [seq 5]", got.Items(), ok)
	}

	// Defensive: a KindFold item with nil Fold metadata after the cursor must also miss.
	k2 := keyOf("m", "s2")
	c.Store(k2, s, Query{turns: 1, foldWork: true}, latestPage("h", false,
		userItem(1, "q"),
		proto.Item{ID: "fold:nil#0", Seq: 2, Role: "assistant", Kind: proto.KindFold},
		assistantItem(3, "done"),
	))
	if p, ok := c.Lookup(k2, s, Query{after: true, afterSeq: 1}); ok {
		t.Fatalf("after_seq=1 before nil-Fold KindFold hit cache with items=%+v", p.Items())
	}
}
