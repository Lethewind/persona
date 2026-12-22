package transcript

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

func TestTimelineEntriesRoundAnchorsAndSelectedFold(t *testing.T) {
	round := patrolRound(10, 0)
	entries := TimelineEntries(round, BackgroundFoldOptions{})
	if len(entries) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
	entry := entries[0]
	if entry.ClassID != timelinewire.TimelineEntryClassPatrolFollowup ||
		entry.Eligibility != timelinewire.TimelineEligibilityMovable || entry.LockReason != "" {
		t.Fatalf("entry = %+v", entry)
	}
	if entry.Anchor.Seq != 10 || entry.Anchor.ThroughSeq != 13 || entry.Anchor.SourceKind != timelinewire.TimelineSourceKindTranscript {
		t.Errorf("anchor = %+v", entry.Anchor)
	}

	onlyPatrol := map[timelinewire.TimelineEntryClass]bool{timelinewire.TimelineEntryClassPatrolFollowup: true}
	if got := FoldBackgroundSelected(round, BackgroundFoldOptions{}, onlyPatrol); len(got) != 1 || got[0].Kind != proto.KindFold {
		t.Fatalf("selected patrol round was not compressed: %+v", got)
	}
	otherClass := map[timelinewire.TimelineEntryClass]bool{timelinewire.TimelineEntryClassSupervision: true}
	if got := FoldBackgroundSelected(round, BackgroundFoldOptions{}, otherClass); len(got) != len(round) {
		t.Fatalf("unselected round changed: %d items", len(got))
	}
	pending := BackgroundFoldOptions{activePendingToolUseIDs: []string{"call-0"}}
	locked := TimelineEntries(round, pending)
	if len(locked) != 1 || locked[0].Eligibility != timelinewire.TimelineEligibilityLockedOutside ||
		locked[0].LockReason != timelinewire.TimelineLockReasonPending {
		t.Fatalf("pending entry = %+v", locked)
	}
	if got := FoldBackgroundSelected(round, pending, onlyPatrol); len(got) != len(round) {
		t.Fatalf("client hint bypassed pending lock: %d items", len(got))
	}
}

func TestTimelineEntriesInvalidAnchorAndIndivisibleMarkerStayOutside(t *testing.T) {
	round := patrolRound(20, 0)
	round[0].TS = time.Time{} // missing start time is incomplete ordering evidence.
	entries := TimelineEntries(round, BackgroundFoldOptions{})
	if len(entries) != 1 || entries[0].LockReason != timelinewire.TimelineLockReasonUnknown {
		t.Fatalf("invalid-anchor entries = %+v", entries)
	}

	round = patrolRound(30, 1)
	round[1].Compact = &proto.Compact{}
	entries = TimelineEntries(round, BackgroundFoldOptions{})
	if len(entries) != 1 || entries[0].ClassID != timelinewire.TimelineEntryClassCompactionRecap ||
		entries[0].Anchor.Seq != 31 {
		t.Fatalf("marker entries = %+v", entries)
	}
	selected := map[timelinewire.TimelineEntryClass]bool{
		timelinewire.TimelineEntryClassPatrolFollowup:  true,
		timelinewire.TimelineEntryClassCompactionRecap: true,
	}
	if got := FoldBackgroundSelected(round, BackgroundFoldOptions{}, selected); len(got) != len(round) {
		t.Fatalf("round containing a compact marker was split or compressed: %d items", len(got))
	}
	pending := BackgroundFoldOptions{activePendingToolUseIDs: []string{"call-1"}}
	entries = TimelineEntries(round, pending)
	if len(entries) != 1 || entries[0].Eligibility != timelinewire.TimelineEligibilityLockedOutside ||
		entries[0].LockReason != timelinewire.TimelineLockReasonPending {
		t.Fatalf("marker inherited the round's pending boundary: %+v", entries)
	}
}

func TestTimelineEntriesLongBackgroundScanProjectsEveryRound(t *testing.T) {
	var items []proto.Item
	seq := 10
	for i := 0; i < 29; i++ {
		items = append(items, patrolRound(seq, i)...)
		seq += 4
	}
	entries := TimelineEntries(items, BackgroundFoldOptions{})
	if len(entries) != 29 {
		t.Fatalf("entries = %d, want one for each of 29 rounds", len(entries))
	}
	for i, entry := range entries {
		if entry.Anchor.Seq != int64(10+4*i) || entry.Anchor.ThroughSeq != int64(13+4*i) {
			t.Fatalf("entry %d anchor = %+v", i, entry.Anchor)
		}
	}
}

func TestTimelineEntriesSuppressPageBoundaryFragments(t *testing.T) {
	first := patrolRound(10, 0)
	second := patrolRound(14, 1)
	items := append(append([]proto.Item{}, first[2:]...), second...)
	selected := map[timelinewire.TimelineEntryClass]bool{timelinewire.TimelineEntryClassPatrolFollowup: true}

	entries := TimelineEntries(items, BackgroundFoldOptions{})
	if len(entries) != 1 || entries[0].Anchor.Seq != 14 || entries[0].Anchor.ThroughSeq != 17 {
		t.Fatalf("leading fragment must have no round entry; entries = %+v", entries)
	}
	folded := FoldBackgroundSelected(items, BackgroundFoldOptions{}, selected)
	if len(folded) != 3 || folded[0].Seq != 12 || folded[1].Seq != 13 || folded[2].Kind != proto.KindFold ||
		folded[2].Seq != 14 {
		t.Fatalf("leading fragment or following complete round folded incorrectly: %+v", folded)
	}

	items = append(append([]proto.Item{}, first...), second...)
	opts := BackgroundFoldOptions{}.WithPageTailTruncated(true)
	entries = TimelineEntries(items, opts)
	if len(entries) != 1 || entries[0].Anchor.Seq != 10 || entries[0].Anchor.ThroughSeq != 13 {
		t.Fatalf("truncated tail must publish only the complete middle round; entries = %+v", entries)
	}
	folded = FoldBackgroundSelected(items, opts, selected)
	if len(folded) != 5 || folded[0].Kind != proto.KindFold || folded[0].Seq != 10 ||
		folded[1].Seq != 14 || folded[len(folded)-1].Seq != 17 {
		t.Fatalf("truncated tail was compressed or complete round changed: %+v", folded)
	}
}

func TestTimelineEntriesLeadingFragmentKeepsOnlyStableMarker(t *testing.T) {
	fragment := patrolRound(20, 0)[2:]
	fragment[0].Compact = &proto.Compact{}
	entries := TimelineEntries(fragment, BackgroundFoldOptions{})
	if len(entries) != 1 || entries[0].ClassID != timelinewire.TimelineEntryClassCompactionRecap ||
		entries[0].Anchor.Seq != 22 {
		t.Fatalf("stable marker in a leading fragment = %+v", entries)
	}
}

func TestTimelineEntriesCompleteMiddleRoundIdentityStableAcrossPages(t *testing.T) {
	rounds := [][]proto.Item{patrolRound(30, 0), patrolRound(34, 1), patrolRound(38, 2), patrolRound(42, 3)}
	var all []proto.Item
	for _, round := range rounds {
		all = append(all, round...)
	}
	want := timelineRoundEntryAt(t, TimelineEntries(all, BackgroundFoldOptions{}), 34)

	pages := [][]proto.Item{
		all[2:12], // round 30 is itself a loaded tail fragment; round 34 remains bounded by 38.
		all[:12],  // a different page size with both neighboring openings loaded.
		all[:16],
	}
	for i, page := range pages {
		got := timelineRoundEntryAt(t, TimelineEntries(page, BackgroundFoldOptions{}), 34)
		if got.ID != want.ID || got.Anchor.Seq != want.Anchor.Seq || got.Anchor.ThroughSeq != want.Anchor.ThroughSeq {
			t.Fatalf("page %d changed round identity/range: got %+v want %+v", i, got, want)
		}
	}
}

func TestTimelineEntriesWakeSettledApprovalRoundHasStableOpening(t *testing.T) {
	round := func(base int) []proto.Item {
		wake := reviewItem("wake", base, "system", proto.KindNotice, "background review wake")
		wake.Wake = true
		return []proto.Item{
			wake,
			bgCall(base+1, "rev", "task_review", `{"verdict":"accepted"}`),
			bgResult(base+2, "rev", `{"background":true,"message":"accepted"}`),
		}
	}
	items := round(40)
	entries := TimelineEntries(items, BackgroundFoldOptions{})
	if len(entries) != 1 || entries[0].ClassID != timelinewire.TimelineEntryClassSettledApproval {
		t.Fatalf("wake-only settled approval must publish round metadata: %+v", entries)
	}
	if entries[0].Anchor.Seq != 40 || entries[0].Anchor.ThroughSeq != 42 {
		t.Fatalf("wake round anchor = %+v", entries[0].Anchor)
	}
	selected := map[timelinewire.TimelineEntryClass]bool{timelinewire.TimelineEntryClassSettledApproval: true}
	if folded := FoldBackgroundSelected(items, BackgroundFoldOptions{}, selected); len(folded) != 1 || folded[0].Kind != proto.KindFold {
		t.Fatalf("wake-only settled approval was not optionally folded: %+v", folded)
	}

	// A page that starts after the wake marker still lacks a valid opening and stays raw.
	fragmentAndRound := append(append([]proto.Item{}, items[1:]...), round(50)...)
	entries = TimelineEntries(fragmentAndRound, BackgroundFoldOptions{})
	if len(entries) != 1 || entries[0].Anchor.Seq != 50 {
		t.Fatalf("leading wake-less fragment must stay suppressed: %+v", entries)
	}
}

func timelineRoundEntryAt(t *testing.T, entries []timelinewire.TimelineEntryMeta, seq int64) timelinewire.TimelineEntryMeta {
	t.Helper()
	for _, entry := range entries {
		if entry.Anchor.Seq == seq && entry.ClassID == timelinewire.TimelineEntryClassPatrolFollowup {
			return entry
		}
	}
	t.Fatalf("no patrol round at seq %d in %+v", seq, entries)
	return timelinewire.TimelineEntryMeta{}
}
