package logicalhistory

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func logicalBackgroundRound() []proto.Item {
	ts := func(seq int) time.Time { return time.Unix(1700000000+int64(seq), 0) }
	return []proto.Item{
		{ID: "u1", Seq: 1, TS: ts(1), Role: "user", Kind: proto.KindText, Text: "patrol",
			Source:   &proto.MessageSource{Kind: proto.SourcePatrol, Title: "routine"},
			Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "daily"}},
		{ID: "a2", Seq: 2, TS: ts(2), Role: "assistant", Kind: proto.KindText, Text: "checked"},
		{ID: "d3", Seq: 3, TS: ts(3), Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 10, Source: "test"}},
	}
}

func logicalFoldAnchors(items []proto.Item) [][2]int {
	var out [][2]int
	for _, it := range items {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			out = append(out, [2]int{it.Seq, it.Fold.ThroughSeq})
		}
	}
	return out
}

// TestLogicalBackgroundFoldKeepsAnchorsAcrossSegments combines two physical segments before folding. Offsets have
// already been projected onto every item, so each round keeps its own monotonic logical interval instead of merging
// across the segment seam (#37330).
func TestLogicalBackgroundFoldKeepsAnchorsAcrossSegments(t *testing.T) {
	frozenEnd := 3
	conv := &db.LogicalConversation{
		MachineID: "server", SessionID: "logical-main", History: "logical:h1",
		Segments: []logwire.Segment{
			{ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "old", SourceHistory: "h-old", Offset: 0, FrozenEnd: &frozenEnd, State: "retired"},
			{ID: "seg-2", Ordinal: 2, MachineID: "server", SessionID: "live", SourceHistory: "h-new", Offset: 3, State: "active"},
		},
	}
	host := narrowPageHost{fakeHost: fakeHost{platformtest.NewBase(t)}, pages: map[string]string{
		"old":  logicalPageJSON("h-old", 0, 3, logicalBackgroundRound()),
		"live": logicalPageJSON("h-new", 0, 3, logicalBackgroundRound()),
	}}
	stored := *conv
	st := &narrowLogicalStore{conv: &stored}
	component := New(host, nil)
	page, err := component.Page(t.Context(), st, conv, durablehistory.Params{FoldBackground: true})
	if err != nil {
		t.Fatal(err)
	}
	got := logicalFoldAnchors(page.Items)
	want := [][2]int{{1, 3}, {4, 6}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("fold anchors = %v, want %v (items %+v)", got, want, page.Items)
	}
	for i := 1; i < len(got); i++ {
		if got[i][0] <= got[i-1][1] {
			t.Fatalf("fold anchors overlap or go backwards: %v", got)
		}
	}
	if len(page.TimelineEntries) != 0 {
		t.Fatalf("legacy fold returned timeline metadata: %+v", page.TimelineEntries)
	}
	page, err = component.Page(t.Context(), st, conv, durablehistory.Params{FoldBackground: true, TimelineMeta: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.TimelineEntries) != 2 || page.TimelineEntries[0].Anchor.Seq != 1 ||
		page.TimelineEntries[0].Anchor.ThroughSeq != 3 || page.TimelineEntries[1].Anchor.Seq != 4 ||
		page.TimelineEntries[1].Anchor.ThroughSeq != 6 {
		t.Fatalf("cross-segment timeline entries = %+v", page.TimelineEntries)
	}
}

// TestLogicalBackgroundFoldStartsAfterClearFloor pins the clear boundary: once the pre-clear segment is excluded, the
// surviving fold starts strictly after ClearFloorSeq and never claims the cleared range.
func TestLogicalBackgroundFoldStartsAfterClearFloor(t *testing.T) {
	floor := 3
	frozenEnd := 3
	conv := &db.LogicalConversation{
		MachineID: "server", SessionID: "logical-clear", History: "logical:h2",
		ClearFloorSeq: &floor, ClearFloorOrdinal: 2,
		Segments: []logwire.Segment{
			{ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "old", SourceHistory: "h-old", Offset: 0, FrozenEnd: &frozenEnd, State: "retired"},
			{ID: "seg-2", Ordinal: 2, MachineID: "server", SessionID: "live", SourceHistory: "h-new", Offset: 3, State: "active"},
		},
	}
	host := narrowPageHost{fakeHost: fakeHost{platformtest.NewBase(t)}, pages: map[string]string{
		"live": logicalPageJSON("h-new", 0, 3, logicalBackgroundRound()),
	}}
	stored := *conv
	st := &narrowLogicalStore{conv: &stored}
	component := New(host, nil)
	page, err := component.Page(t.Context(), st, conv, durablehistory.Params{FoldClasses: "patrol_followup"})
	if err != nil {
		t.Fatal(err)
	}
	got := logicalFoldAnchors(page.Items)
	want := [][2]int{{4, 6}}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("fold anchors = %v, want %v (items %+v)", got, want, page.Items)
	}
	if page.ClearFloorSeq == nil || *page.ClearFloorSeq != floor {
		t.Fatalf("clear floor = %v, want %d", page.ClearFloorSeq, floor)
	}
	if len(page.TimelineEntries) != 1 || page.TimelineEntries[0].Anchor.Seq != 4 ||
		page.TimelineEntries[0].Anchor.ThroughSeq != 6 {
		t.Fatalf("post-clear timeline entries = %+v", page.TimelineEntries)
	}
}

func TestLogicalTimelineBeforePageWithholdsTruncatedTail(t *testing.T) {
	conv := &db.LogicalConversation{
		MachineID: "server", SessionID: "logical-before", History: "logical:h3",
		Segments: []logwire.Segment{
			{ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "live", SourceHistory: "h-live", Offset: 0, State: "active"},
		},
	}
	host := narrowPageHost{fakeHost: fakeHost{platformtest.NewBase(t)}, pages: map[string]string{
		"live": logicalPageJSON("h-live", 0, 3, logicalBackgroundRound()),
	}}
	stored := *conv
	st := &narrowLogicalStore{conv: &stored}
	component := New(host, nil)
	before := 4
	page, err := component.Page(t.Context(), st, conv, durablehistory.Params{Before: &before, FoldClasses: "patrol_followup"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.TimelineEntries) != 0 || len(logicalFoldAnchors(page.Items)) != 0 {
		t.Fatalf("before page published a truncated final round: entries=%+v items=%+v", page.TimelineEntries, page.Items)
	}

	page, err = component.Page(t.Context(), st, conv, durablehistory.Params{FoldClasses: "patrol_followup"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.TimelineEntries) != 1 || len(logicalFoldAnchors(page.Items)) != 1 {
		t.Fatalf("latest logical page lost its complete round: entries=%+v items=%+v", page.TimelineEntries, page.Items)
	}
}

// TestWithPendingInteractionsResolvesLiveCardIDs proves the root-injected fleet callback reaches the background
// fold's O(1) active set without a database or a host interface method.
func TestWithPendingInteractionsResolvesLiveCardIDs(t *testing.T) {
	var gotMachine, gotSession string
	c := New(nil, nil, WithPendingInteractions(func(machine, sid string) []proto.Interaction {
		gotMachine, gotSession = machine, sid
		return []proto.Interaction{{ToolUseID: "ask-7"}, {ToolUseID: "ask-7"}, {ToolUseID: "ask-8"}}
	}))
	ids := c.backgroundPendingIDs("pc", "logical-1")
	if gotMachine != "pc" || gotSession != "logical-1" {
		t.Fatalf("callback args=%q,%q want pc,logical-1", gotMachine, gotSession)
	}
	if len(ids) != 2 || ids[0] != "ask-7" || ids[1] != "ask-8" {
		t.Fatalf("ids=%v want [ask-7 ask-8]", ids)
	}
	if ids := New(nil, nil).backgroundPendingIDs("pc", "logical-1"); ids != nil {
		t.Fatalf("without injection ids=%v want nil", ids)
	}
}

// TestWithOpenPlanIDsResolvesOpenPlanIDs proves the root-injected open-plan reader reaches the logical background
// fold's O(1) active set.
func TestWithOpenPlanIDsResolvesOpenPlanIDs(t *testing.T) {
	var gotMachine, gotSession string
	c := New(nil, nil, WithOpenPlanIDs(func(_ context.Context, machine, sid string) []string {
		gotMachine, gotSession = machine, sid
		return []string{"plan-9"}
	}))
	ids := c.backgroundOpenPlanIDs(context.Background(), "pc", "logical-1")
	if gotMachine != "pc" || gotSession != "logical-1" {
		t.Fatalf("callback args=%q,%q want pc,logical-1", gotMachine, gotSession)
	}
	if len(ids) != 1 || ids[0] != "plan-9" {
		t.Fatalf("ids=%v want [plan-9]", ids)
	}
	if ids := New(nil, nil).backgroundOpenPlanIDs(context.Background(), "pc", "logical-1"); ids != nil {
		t.Fatalf("without injection ids=%v want nil", ids)
	}
}
