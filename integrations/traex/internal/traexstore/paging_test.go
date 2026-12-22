package traexstore

import (
	"testing"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

func seqItems(n int) []runtimesdk.SessionItem {
	items := make([]runtimesdk.SessionItem, n)
	for i := range items {
		items[i] = runtimesdk.SessionItem{Seq: int64(i + 1), Kind: "text", Role: "assistant", Text: "m"}
	}
	return items
}

func afterPtr(v int64) *int64 { return &v }

func seqRange(items []runtimesdk.SessionItem) (first, last int64, count int) {
	if len(items) == 0 {
		return 0, 0, 0
	}
	return items[0].Seq, items[len(items)-1].Seq, len(items)
}

func TestPageRangeInclusive(t *testing.T) {
	all := seqItems(10)

	cases := []struct {
		name          string
		p             PageParams
		wantFirst     int64
		wantLast      int64
		wantCount     int
		wantMore      bool
		wantHasMore   bool
		wantMoreAfter bool
		wantToSeq     int64
	}{
		{
			name:      "full range",
			p:         PageParams{FromSeq: 1, ThroughSeq: 10},
			wantFirst: 1, wantLast: 10, wantCount: 10,
			wantToSeq: 10,
		},
		{
			name:      "middle range reports older and newer",
			p:         PageParams{FromSeq: 4, ThroughSeq: 7},
			wantFirst: 4, wantLast: 7, wantCount: 4,
			wantHasMore: true, wantMoreAfter: true, wantToSeq: 7,
		},
		{
			name:      "range starting at one has no older",
			p:         PageParams{FromSeq: 1, ThroughSeq: 5},
			wantFirst: 1, wantLast: 5, wantCount: 5,
			wantHasMore: false, wantMoreAfter: true, wantToSeq: 5,
		},
		{
			name:      "range ending at tip has no newer",
			p:         PageParams{FromSeq: 6, ThroughSeq: 10},
			wantFirst: 6, wantLast: 10, wantCount: 5,
			wantHasMore: true, wantMoreAfter: false, wantToSeq: 10,
		},
		{
			name:      "through only defaults from one",
			p:         PageParams{ThroughSeq: 3},
			wantFirst: 1, wantLast: 3, wantCount: 3,
			wantMoreAfter: true, wantToSeq: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pg := pageItems(all, tc.p)
			first, last, count := seqRange(pg.Items)
			if first != tc.wantFirst || last != tc.wantLast || count != tc.wantCount {
				t.Fatalf("window = seq %d..%d count %d, want %d..%d count %d", first, last, count, tc.wantFirst, tc.wantLast, tc.wantCount)
			}
			if pg.ToSeq != tc.wantToSeq {
				t.Fatalf("to_seq = %d, want %d", pg.ToSeq, tc.wantToSeq)
			}
			if pg.More != false {
				t.Fatalf("more = true, want false for a small complete range")
			}
			if pg.HasMore != tc.wantHasMore {
				t.Fatalf("has_more = %v, want %v", pg.HasMore, tc.wantHasMore)
			}
			if pg.MoreAfter != tc.wantMoreAfter {
				t.Fatalf("more_after = %v, want %v", pg.MoreAfter, tc.wantMoreAfter)
			}
		})
	}
}

func TestPageRangeCapsAndReportsMore(t *testing.T) {
	all := seqItems(RangeItemCap + 50)
	for _, through := range []int64{int64(len(all)), int64(len(all)) + 500} {
		pg := pageItems(all, PageParams{FromSeq: 1, ThroughSeq: through})
		if !pg.More {
			t.Fatalf("through=%d: expected more=true when the range exceeds the page cap", through)
		}
		if len(pg.Items) != RangeItemCap {
			t.Fatalf("through=%d: capped items = %d, want %d", through, len(pg.Items), RangeItemCap)
		}
		// to_seq must be the actual last returned seq, not the global end.
		if pg.ToSeq != RangeItemCap {
			t.Fatalf("through=%d: to_seq = %d, want %d (actual window end)", through, pg.ToSeq, RangeItemCap)
		}
		if pg.ToSeq == int64(len(all)) {
			t.Fatalf("through=%d: to_seq must not report the global end after truncation", through)
		}
		if !pg.MoreAfter {
			t.Fatalf("through=%d: more_after = false, want true when capped to_seq (%d) < tip (%d)", through, pg.ToSeq, len(all))
		}
	}
}

func TestPageAfterCatchUp(t *testing.T) {
	all := seqItems(10)

	// Fully caught up: empty window but to_seq is the global tip.
	pg := pageItems(all, PageParams{AfterSeq: afterPtr(10)})
	if len(pg.Items) != 0 {
		t.Fatalf("expected no items, got %d", len(pg.Items))
	}
	if pg.ToSeq != 10 {
		t.Fatalf("to_seq at tip = %d, want 10", pg.ToSeq)
	}
	if pg.HasMore {
		t.Fatal("after page must never set has_more")
	}
	if pg.MoreAfter {
		t.Fatal("no more_after when caught up")
	}

	// Normal catch-up returns the tail and to_seq is the last item.
	pg = pageItems(all, PageParams{AfterSeq: afterPtr(7)})
	if got := pg.Items; len(got) != 3 || got[0].Seq != 8 || got[2].Seq != 10 {
		t.Fatalf("after window = %+v", got)
	}
	if pg.ToSeq != 10 || pg.MoreAfter {
		t.Fatalf("to_seq=%d more_after=%v", pg.ToSeq, pg.MoreAfter)
	}

	// Truncation at the 500 cap reports the real window end + more_after.
	big := seqItems(1200)
	pg = pageItems(big, PageParams{AfterSeq: afterPtr(1)})
	if len(pg.Items) != MaxForwardLimit {
		t.Fatalf("after cap = %d, want %d", len(pg.Items), MaxForwardLimit)
	}
	if !pg.MoreAfter {
		t.Fatal("more_after must be true when the catch-up is truncated")
	}
	if pg.ToSeq != MaxForwardLimit+1 {
		t.Fatalf("truncated to_seq = %d, want %d (actual window end)", pg.ToSeq, MaxForwardLimit+1)
	}
}

func TestPageBackwardDefaultAndLimit(t *testing.T) {
	all := seqItems(200)

	// Default newest window is 80.
	pg := pageItems(all, PageParams{})
	if len(pg.Items) != DefaultBackwardLimit {
		t.Fatalf("default window = %d, want %d", len(pg.Items), DefaultBackwardLimit)
	}
	if pg.Items[0].Seq != 121 || pg.Items[len(pg.Items)-1].Seq != 200 {
		t.Fatalf("default window seqs = %d..%d", pg.Items[0].Seq, pg.Items[len(pg.Items)-1].Seq)
	}
	if !pg.HasMore {
		t.Fatal("has_more must be true when older items exist")
	}
	if pg.ToSeq != 200 {
		t.Fatalf("tail to_seq = %d, want global 200", pg.ToSeq)
	}

	// Explicit limit.
	pg = pageItems(all, PageParams{Limit: 10})
	if len(pg.Items) != 10 || pg.Items[0].Seq != 191 {
		t.Fatalf("limit window = %d items from %d", len(pg.Items), pg.Items[0].Seq)
	}

	// Limit above the max is capped at 500 when more than 500 exist.
	big := seqItems(600)
	pg = pageItems(big, PageParams{Limit: 9999})
	if len(pg.Items) != MaxBackwardLimit {
		t.Fatalf("cap window = %d, want %d", len(pg.Items), MaxBackwardLimit)
	}
	if pg.Items[0].Seq != 101 {
		t.Fatalf("capped window starts at seq %d, want 101", pg.Items[0].Seq)
	}
}

func TestPageBeforeCursor(t *testing.T) {
	all := seqItems(100)
	pg := pageItems(all, PageParams{BeforeSeq: 50, Limit: 10})
	if len(pg.Items) != 10 {
		t.Fatalf("before window count = %d", len(pg.Items))
	}
	// Every returned seq is below the cursor.
	for _, it := range pg.Items {
		if it.Seq >= 50 {
			t.Fatalf("item seq %d >= before_seq 50", it.Seq)
		}
	}
	last := pg.Items[len(pg.Items)-1].Seq
	if pg.ToSeq != last {
		t.Fatalf("before to_seq = %d, want actual last %d", pg.ToSeq, last)
	}
	if pg.ToSeq == 100 {
		t.Fatal("before page must not report the global end")
	}
	if !pg.MoreAfter {
		t.Fatal("more_after should be true because newer items exist beyond the cursor")
	}
	if !pg.HasMore {
		t.Fatal("has_more should be true because the window is truncated by limit")
	}
}

func TestPageTurnsHeuristic(t *testing.T) {
	// Build alternating user/assistant prompts: 5 turns = 10 items.
	all := make([]runtimesdk.SessionItem, 0, 10)
	for i := 0; i < 5; i++ {
		all = append(all,
			runtimesdk.SessionItem{Seq: int64(len(all) + 1), Kind: "text", Role: "user", Text: "q"},
			runtimesdk.SessionItem{Seq: int64(len(all) + 1), Kind: "text", Role: "assistant", Text: "a"},
		)
	}
	pg := pageItems(all, PageParams{Turns: 2})
	// The window starts at the 4th user prompt (turn 4 of 5): items 7..10.
	if len(pg.Items) != 4 {
		t.Fatalf("turns=2 window = %d items, want 4: %+v", len(pg.Items), pg.Items)
	}
	if pg.Items[0].Role != "user" || pg.Items[0].Seq != 7 {
		t.Fatalf("window must start at a user prompt seq 7, got seq %d role %s", pg.Items[0].Seq, pg.Items[0].Role)
	}

	// turns is clamped to MaxTurns.
	pg = pageItems(all, PageParams{Turns: 99})
	if len(pg.Items) != 10 {
		t.Fatalf("clamped turns window = %d, want all 10", len(pg.Items))
	}
}

func TestPageEmpty(t *testing.T) {
	pg := pageItems(nil, PageParams{})
	if len(pg.Items) != 0 || pg.ToSeq != 0 || pg.HasMore {
		t.Fatalf("empty page = %+v", pg)
	}
	pg = pageItems(nil, PageParams{AfterSeq: afterPtr(0)})
	if pg.ToSeq != 0 {
		t.Fatalf("empty after to_seq = %d", pg.ToSeq)
	}
}

// P1-1: an out-of-range or inverted span must never size a negative slice. It
// returns an empty page anchored at the source tip (canonical pastTip case).
func TestRound2RangeOutOfRangeAnchorsAtTip(t *testing.T) {
	all := seqItems(600)

	cases := []struct {
		name          string
		from, through int64
		wantAnchor    int64
	}{
		{"past tip", 1005, 1010, 600},
		{"from past through huge", 601, 9999, 600},
		{"inverted from greater than through", 10, 5, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Must not panic with "makeslice: len out of range".
			pg := pageItems(all, PageParams{FromSeq: tc.from, ThroughSeq: tc.through})
			if len(pg.Items) != 0 {
				t.Fatalf("expected empty span, got %d items", len(pg.Items))
			}
			if pg.More {
				t.Fatal("out-of-range span must not be truncated (more=false)")
			}
			if pg.FromSeq != tc.wantAnchor || pg.ToSeq != tc.wantAnchor {
				t.Fatalf("anchor = (%d,%d), want (%d,%d)", pg.FromSeq, pg.ToSeq, tc.wantAnchor, tc.wantAnchor)
			}
		})
	}
}

// P1-2: explicit after_seq:0 pages the OLDEST window (items 1..500), not the
// newest backward default. Presence of the pointer is what matters.
func TestRound2AfterZeroReturnsFirstPage(t *testing.T) {
	big := seqItems(1200)

	pg := pageItems(big, PageParams{AfterSeq: afterPtr(0), Limit: 500})
	if len(pg.Items) != 500 {
		t.Fatalf("after=0 page length = %d, want 500", len(pg.Items))
	}
	if pg.Items[0].Seq != 1 || pg.Items[499].Seq != 500 {
		t.Fatalf("after=0 window = seq %d..%d, want 1..500", pg.Items[0].Seq, pg.Items[499].Seq)
	}
	if !pg.MoreAfter {
		t.Fatal("after=0 with 1200 items must report more_after=true")
	}
	if pg.ToSeq != 500 {
		t.Fatalf("to_seq = %d, want 500 (window end)", pg.ToSeq)
	}

	// Omitting after_seq entirely stays on the newest backward default (80).
	back := pageItems(big, PageParams{})
	if len(back.Items) != DefaultBackwardLimit || back.Items[0].Seq != 1121 {
		t.Fatalf("omitted after must page newest %d, got first seq %d len %d",
			DefaultBackwardLimit, back.Items[0].Seq, len(back.Items))
	}
}

// TestRound3TurnsLastUserFallbackForAutomaticWindow pins the Round-3 P2: the
// turns heuristic records the newest any-user text/image row before the
// isPagePrompt filter, so a window holding only automatic supervision/wake
// records still reaches the lastUser fallback instead of anchoring at the cap.
func TestRound3TurnsLastUserFallbackForAutomaticWindow(t *testing.T) {
	autoWake := "⏰（Persona 叫醒你，第 1 次）\n请检查节点状态"

	// Case 1: the whole window is automatic records: turnCount == 0 but the
	// newest automatic user row must anchor the start.
	all := []runtimesdk.SessionItem{
		{Seq: 1, Kind: "text", Role: "assistant", Text: "a"},
		{Seq: 2, Kind: "text", Role: "user", Text: autoWake},
		{Seq: 3, Kind: "text", Role: "assistant", Text: "a"},
		{Seq: 4, Kind: "text", Role: "user", Text: autoWake},
		{Seq: 5, Kind: "text", Role: "assistant", Text: "a"},
	}
	pg := pageItems(all, PageParams{Turns: 1})
	if len(pg.Items) != 2 {
		t.Fatalf("auto-only window = %d items, want 2 (newest auto user + reply): %+v", len(pg.Items), pg.Items)
	}
	if pg.Items[0].Role != "user" || pg.Items[0].Seq != 4 {
		t.Fatalf("fallback must start at newest auto user seq 4, got seq %d role %s", pg.Items[0].Seq, pg.Items[0].Role)
	}

	// Case 2: the only real question is older than the item cap, so the scanned
	// tail counts zero turns but still contains an automatic user row.
	capped := []runtimesdk.SessionItem{
		{Seq: 1, Kind: "text", Role: "user", Text: "a real question"},
		{Seq: 2, Kind: "text", Role: "assistant", Text: "a"},
		{Seq: 3, Kind: "text", Role: "user", Text: autoWake},
		{Seq: 4, Kind: "text", Role: "assistant", Text: "a"},
		{Seq: 5, Kind: "text", Role: "user", Text: autoWake},
		{Seq: 6, Kind: "text", Role: "assistant", Text: "a"},
	}
	pg = pageItems(capped, PageParams{Turns: 1, Limit: 3})
	if len(pg.Items) != 2 {
		t.Fatalf("capped auto tail = %d items, want 2: %+v", len(pg.Items), pg.Items)
	}
	if pg.Items[0].Seq != 5 {
		t.Fatalf("real question outside cap must still fall back to newest tail user seq 5, got first seq %d", pg.Items[0].Seq)
	}
}

func TestPageItemsUsesActualTipSeqForOffsetLiveLogAndSharedSeqGroups(t *testing.T) {
	// Offset live log: st.log after disk seeding holds items at seq 51..52.
	liveLog := []runtimesdk.SessionItem{
		{Seq: 51, Kind: "text", Role: "user", Text: "prompt"},
		{Seq: 52, Kind: "text", Role: "assistant", Text: "reply"},
	}

	back := PageItems(liveLog, PageParams{})
	if back.ToSeq != 52 {
		t.Fatalf("offset backward ToSeq = %d, want 52", back.ToSeq)
	}

	caughtUp := PageItems(liveLog, PageParams{AfterSeq: afterPtr(52)})
	if caughtUp.ToSeq != 52 || len(caughtUp.Items) != 0 || caughtUp.MoreAfter {
		t.Fatalf("offset after_seq=52 = %+v, want empty with ToSeq=52 MoreAfter=false", caughtUp)
	}

	beforeRange := PageItems(liveLog, PageParams{FromSeq: 1, ThroughSeq: 50})
	if !beforeRange.MoreAfter || beforeRange.ToSeq != 50 || beforeRange.HasMore {
		t.Fatalf("offset range 1..50 = %+v, want ToSeq=50 HasMore=false MoreAfter=true", beforeRange)
	}

	exactRange := PageItems(liveLog, PageParams{FromSeq: 51, ThroughSeq: 52})
	if exactRange.ToSeq != 52 || exactRange.HasMore || exactRange.MoreAfter {
		t.Fatalf("offset range 51..52 = %+v, want ToSeq=52 HasMore=false MoreAfter=false", exactRange)
	}

	// Shared-seq transcript: len == 4, actual tip seq == 3.
	shared := []runtimesdk.SessionItem{
		{Seq: 1, Kind: "text", Role: "user", Text: "q"},
		{Seq: 2, Kind: "text", Role: "assistant", Text: "part1"},
		{Seq: 2, Kind: "tool_call", Role: "assistant", ToolName: "shell"},
		{Seq: 3, Kind: "text", Role: "assistant", Text: "done"},
	}

	backShared := PageItems(shared, PageParams{})
	if backShared.ToSeq != 3 {
		t.Fatalf("shared-seq backward ToSeq = %d, want 3", backShared.ToSeq)
	}
	afterShared := PageItems(shared, PageParams{AfterSeq: afterPtr(3)})
	if afterShared.ToSeq != 3 {
		t.Fatalf("shared-seq after_seq=3 ToSeq = %d, want 3", afterShared.ToSeq)
	}
	rangeShared := PageItems(shared, PageParams{FromSeq: 1, ThroughSeq: 3})
	if rangeShared.ToSeq != 3 || rangeShared.MoreAfter {
		t.Fatalf("shared-seq range 1..3 = %+v, want ToSeq=3 MoreAfter=false", rangeShared)
	}
}

func TestPageTurnsCountsSharedSeqUserItemsAsOneTurn(t *testing.T) {
	all := []runtimesdk.SessionItem{
		{Seq: 1, Kind: "text", Role: "user", Text: "first question"},
		{Seq: 2, Kind: "text", Role: "assistant", Text: "first answer"},
		{Seq: 3, Kind: "text", Role: "user", Text: "second question with image"},
		{Seq: 3, Kind: "image", Role: "user"},
		{Seq: 4, Kind: "text", Role: "assistant", Text: "second answer"},
	}

	pg := PageItems(all, PageParams{Turns: 2})
	if len(pg.Items) != 5 || pg.Items[0].Seq != 1 {
		t.Fatalf("turns=2 with shared-seq user text+image returned %d items starting at seq %d, want all 5 items from seq 1", len(pg.Items), pg.Items[0].Seq)
	}
}

func TestPageRangeHasMoreFalseOnEmptyLog(t *testing.T) {
	pg := PageItems(nil, PageParams{FromSeq: 5, ThroughSeq: 10})
	if pg.HasMore || pg.ToSeq != 0 || pg.FromSeq != 0 {
		t.Fatalf("empty range 5..10 = %+v, want HasMore=false ToSeq=0 FromSeq=0", pg)
	}
}
