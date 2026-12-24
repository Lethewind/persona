package searchindex

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

func (m *memIndexStore) SearchLastRowThrough(_ context.Context, staging bool, machine, session string, seq int) (db.SearchItemRow, bool, error) {
	var last db.SearchItemRow
	found := false
	for _, r := range m.rowsAfter(!staging, machine, session, -1, "", 0) {
		if r.Seq <= seq {
			last, found = r, true
		}
	}
	return last, found, nil
}

// frozenRig is an indexed conversation "long" of 450 messages: a frozen segment through 400 and a live one after it.
type frozenRig struct {
	c       *Component
	h       *testHost
	feed    *testFeed
	st      *memIndexStore
	logical *db.LogicalConversation
	rev     int64
}

func newFrozenRig(t testing.TB) *frozenRig {
	t.Helper()
	c, h, feed, st := indexRig(t, "long")
	end := 400
	r := &frozenRig{c: c, h: h, feed: feed, st: st, rev: 1, logical: &db.LogicalConversation{SessionID: "long", History: "h1", Segments: []logwire.Segment{
		{ID: "a", Ordinal: 1, MachineID: "m", SessionID: "long", SourceHistory: "s1", FrozenEnd: &end, State: "retired"},
		{ID: "b", Ordinal: 2, MachineID: "m", SessionID: "two", SourceHistory: "s2", Offset: 400, State: "active"},
	}}}
	c.search.owners = func() conversationhistory.LogicalLookup {
		return func(string, string) (*db.LogicalConversation, error) { row := *r.logical; return &row, nil }
	}
	feed.page = 25
	feed.history["long"] = "h1"
	feed.items["long"] = longConversation(450, "word")
	r.sweepTo(t, "h1", 450)
	feed.reads = nil
	return r
}

func (r *frozenRig) sweepTo(t testing.TB, history string, after int) {
	t.Helper()
	runSweeps(t, r.c, func() bool {
		cur, _ := r.st.cursor(true, "long")
		return cur.History == history && cur.AfterSeq == after
	})
}

// move gives the conversation a new history token and one more message.
func (r *frozenRig) move(t *testing.T, history string, change func(segs []logwire.Segment)) {
	t.Helper()
	r.logical.Segments = slices.Clone(r.logical.Segments)
	change(r.logical.Segments)
	r.logical.History, r.feed.history["long"] = history, history
	n := len(r.feed.items["long"]) + 1
	r.feed.items["long"] = append(slices.Clone(r.feed.items["long"]), tmsg(n, "user", "added"))
	r.bump()
}

func (r *frozenRig) bump() {
	r.rev++
	r.h.mu.Lock()
	r.h.list[0].Rev = r.rev
	r.h.mu.Unlock()
}

func (r *frozenRig) readFromStart() bool { return slices.Contains(r.feed.reads, "long 0") }

// checkChain says whether the stored rows' hashes are the ones a full read would have written.
func (r *frozenRig) checkChain(t *testing.T) {
	t.Helper()
	chain := ""
	rows := r.st.rows(true, "long")
	for _, row := range rows {
		chain = db.SearchPrefixHash(chain, sourceRowChecksum(row))
		if row.PrefixHash != chain {
			t.Fatalf("row %d does not continue the prefix hash", row.Seq)
		}
	}
	if cur, _ := r.st.cursor(true, "long"); cur.PrefixHash != chain {
		t.Fatalf("cursor hash %q, want %q", cur.PrefixHash, chain)
	}
	if len(rows) != len(r.feed.items["long"]) {
		t.Fatalf("indexed %d rows of %d", len(rows), len(r.feed.items["long"]))
	}
}

func TestNewTokenKeepsUnchangedFrozenSegments(t *testing.T) {
	r := newFrozenRig(t)
	for i, history := range []string{"h2", "h3"} { // the second one stands on what the first one remembered
		r.feed.reads = nil
		r.move(t, history, func(segs []logwire.Segment) { segs[1].SourceHistory = "s2-" + history })
		r.sweepTo(t, history, 451+i)
		if r.readFromStart() || !slices.Contains(r.feed.reads, "long 400") {
			t.Fatalf("%s: reads %v, want the verification to start after the frozen segment", history, r.feed.reads)
		}
		if len(r.st.prunes) != 0 {
			t.Fatalf("%s: pruned %v of an unchanged prefix", history, r.st.prunes)
		}
		r.checkChain(t)
	}
}

func TestLiveSegmentRewriteAfterFrozenSegmentIsFound(t *testing.T) {
	for _, at := range []int{401, 420} {
		r := newFrozenRig(t)
		r.feed.items["long"] = slices.Clone(r.feed.items["long"])
		r.feed.items["long"][at-1] = tmsg(at, "user", "rewritten")
		r.move(t, "h2", func(segs []logwire.Segment) { segs[1].SourceHistory = "s2b" })
		r.sweepTo(t, "h2", 451)
		if r.readFromStart() || len(r.st.prunes) != 1 || r.st.prunes[0].divergeSeq != at {
			t.Fatalf("rewrite at %d: reads %v prunes %v", at, r.feed.reads, r.st.prunes)
		}
		r.checkChain(t)
	}
}

func TestLiveSegmentEmptiedAfterFrozenSegment(t *testing.T) {
	r := newFrozenRig(t)
	r.feed.items["long"] = slices.Clone(r.feed.items["long"][:399])
	r.move(t, "h2", func(segs []logwire.Segment) { segs[1].SourceHistory = "s2b" }) // adds message 400 back
	r.feed.items["long"][399] = tmsg(400, "assistant", "word seq-400")
	r.sweepTo(t, "h2", 400)
	r.checkChain(t)
}

func TestChangedFrozenSegmentIsVerifiedFromTheStart(t *testing.T) {
	floor := 10
	for name, change := range map[string]func(r *frozenRig, segs []logwire.Segment){
		"source":       func(_ *frozenRig, segs []logwire.Segment) { segs[0].SourceHistory = "s1b" },
		"end":          func(_ *frozenRig, segs []logwire.Segment) { end := 399; segs[0].FrozenEnd = &end },
		"session":      func(_ *frozenRig, segs []logwire.Segment) { segs[0].SessionID = "other" },
		"active again": func(_ *frozenRig, segs []logwire.Segment) { segs[0].State = "active" },
		"clear floor":  func(r *frozenRig, _ []logwire.Segment) { r.logical.ClearFloorSeq = &floor },
	} {
		t.Run(name, func(t *testing.T) {
			r := newFrozenRig(t)
			r.feed.items["long"] = slices.Clone(r.feed.items["long"])
			r.feed.items["long"][99] = tmsg(100, "assistant", "rewritten early")
			r.move(t, "h2", func(segs []logwire.Segment) { change(r, segs) })
			r.sweepTo(t, "h2", 451)
			if len(r.st.prunes) != 1 || r.st.prunes[0].divergeSeq != 100 {
				t.Fatalf("prunes %v, want the change at 100 found", r.st.prunes)
			}
			r.checkChain(t)
		})
	}
}

func TestLateLogicalSnapshotStillSkipsFrozenSegments(t *testing.T) {
	r := newFrozenRig(t)
	end := 2000
	r.feed.items["long"] = longConversation(2050, "word")
	r.logical.Segments = slices.Clone(r.logical.Segments)
	r.logical.Segments[0].FrozenEnd, r.logical.Segments[1].Offset = &end, 2000
	r.bump()
	r.sweepTo(t, "h1", 2050)
	r.bump()
	r.c.searchSweep(t.Context()) // notes the segments as they are now

	fresh := *r.logical
	r.feed.reads = nil
	r.move(t, "h2", func(segs []logwire.Segment) { segs[1].SourceHistory = "s2b" })
	moved := *r.logical
	*r.logical = fresh // the snapshot has not caught up with the token the page carries
	r.c.searchSweep(t.Context())
	if !r.readFromStart() {
		t.Fatalf("reads %v, want a verification from the start while the snapshot is late", r.feed.reads)
	}
	*r.logical = moved
	r.sweepTo(t, "h2", 2051)
	if !slices.Contains(r.feed.reads, "long 2000") || slices.ContainsFunc(r.feed.reads, func(s string) bool { return strings.HasPrefix(s, "long 15") }) {
		t.Fatalf("reads %v, want the rest of the frozen segment skipped", r.feed.reads)
	}
	r.checkChain(t)
}

// An index that is still catching up starts after the frozen segments it has read, not at the beginning because it has
// not read the last of them.
func TestPartlyReadFrozenPrefixKeepsTheSegmentsRead(t *testing.T) {
	r := newFrozenRig(t)
	first, second := 200, 200
	r.logical.Segments = []logwire.Segment{
		{ID: "a", Ordinal: 1, MachineID: "m", SessionID: "long", SourceHistory: "s1", FrozenEnd: &first, State: "retired"},
		{ID: "b", Ordinal: 2, MachineID: "m", SessionID: "two", SourceHistory: "s2", Offset: 200, FrozenEnd: &second, State: "retired"},
		{ID: "c", Ordinal: 3, MachineID: "m", SessionID: "three", SourceHistory: "s3", Offset: 400, State: "active"},
	}
	var k searchKey
	for k = range r.c.search.frozen { // the rig has one conversation
	}
	r.c.noteFrozenPrefix(k, "h1")
	r.logical.History = "h2"
	for _, tc := range []struct{ read, from int }{{150, 0}, {200, 200}, {300, 200}, {400, 400}, {450, 400}} {
		state := r.c.verifyAfterFrozen(t.Context(), r.st, k, searchCursor{history: "h1", afterSeq: tc.read}, "h2", nil, r.c.staging())
		from := 0
		if state != nil {
			from = state.srcAfter
		}
		if from != tc.from {
			t.Errorf("read through %d: the verification starts after %d, want %d", tc.read, from, tc.from)
		}
	}
}

// Whatever changed between two tokens and however far the index has read, the verification skips no message of a changed
// segment and none the index has not read, and skips every segment before the first such one.
func TestUnchangedPrefixProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		known := frozenPrefix{history: "h1", clearOrdinal: rapid.IntRange(0, 2).Draw(t, "clearOrdinal"), clearAt: rapid.IntRange(-1, 2).Draw(t, "clearAt")}
		end := 0
		for i := range rapid.IntRange(0, 6).Draw(t, "segments") {
			seg := frozenSegment{id: fmt.Sprint("s", i), machine: "m", session: fmt.Sprint("p", i), source: "h", ordinal: i + 1, offset: end}
			end += rapid.IntRange(0, 5).Draw(t, "length")
			seg.end = end
			known.segments = append(known.segments, seg)
		}
		next := known
		next.history, next.segments = "h2", slices.Clone(known.segments)
		cleared := false
		switch rapid.IntRange(0, 5).Draw(t, "clear") { // mostly unchanged: a changed floor leaves nothing to skip
		case 0:
			next.clearOrdinal, cleared = next.clearOrdinal+1, true
		case 1:
			next.clearAt, cleared = next.clearAt+1, true
		}
		next.segments = next.segments[:rapid.IntRange(0, len(next.segments)).Draw(t, "kept")]
		firstChanged := len(next.segments)
		for i := range next.segments {
			seg := &next.segments[i]
			switch rapid.IntRange(0, 20).Draw(t, "change") {
			case 0:
				seg.id += "x"
			case 1:
				seg.machine += "x"
			case 2:
				seg.session += "x"
			case 3:
				seg.source += "x"
			case 4:
				seg.ordinal++
			case 5:
				seg.offset++
			case 6:
				seg.end++
			default:
				continue
			}
			firstChanged = min(firstChanged, i)
		}
		if rapid.Bool().Draw(t, "added") {
			next.segments = append(next.segments, frozenSegment{id: "new", ordinal: 9, offset: end, end: end + 3})
		}
		read := rapid.IntRange(0, end+2).Draw(t, "read")

		through := known.unchangedThrough(next, read)
		if cleared {
			if through != 0 {
				t.Fatalf("skips through %d although the clear floor moved", through)
			}
			return
		}
		if through > read {
			t.Fatalf("skips through %d, read through %d", through, read)
		}
		for i, seg := range known.segments {
			switch skippable := i < firstChanged && seg.end <= read; {
			case i >= firstChanged && through > seg.offset:
				t.Fatalf("skips through %d, into segment %d (%d-%d), changed or gone", through, i, seg.offset, seg.end)
			case skippable && through < seg.end:
				t.Fatalf("skips through %d only, segment %d ends at %d unchanged and read", through, i, seg.end)
			case !skippable && through > seg.offset && through < seg.end:
				t.Fatalf("skips through %d, inside segment %d (%d-%d)", through, i, seg.offset, seg.end)
			}
		}
	})
}

func TestPhysicalConversationHasNoFrozenPrefix(t *testing.T) {
	c, _, _, _ := indexRig(t, "long")
	c.search.owners = func() conversationhistory.LogicalLookup {
		return func(string, string) (*db.LogicalConversation, error) { return nil, nil }
	}
	if p, ok := c.frozenPrefixOf(searchKey{"", "long"}, "h1"); ok || len(p.segments) != 0 {
		t.Fatalf("frozen prefix %v of a conversation with no segments", p)
	}
}
