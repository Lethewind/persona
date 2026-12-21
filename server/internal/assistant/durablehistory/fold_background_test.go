package durablehistory

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func bgClose(seq int) proto.Item {
	return proto.Item{ID: "d" + itoaTest(seq), Seq: seq, Kind: "turn_duration", TS: time.Unix(1700000000+int64(seq), 0),
		TurnDuration: &proto.TurnDuration{DurationMS: 100, Source: "test"}}
}

func bgSourceUser(seq int, text string, kind string) proto.Item {
	return proto.Item{ID: "u" + itoaTest(seq), Seq: seq, TS: time.Unix(1700000000+int64(seq), 0),
		Role: "user", Kind: proto.KindText, Text: text,
		Source: &proto.MessageSource{Kind: kind, Title: "routine"}}
}

func bgText(seq int, text string) proto.Item {
	return proto.Item{ID: "a" + itoaTest(seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: text}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// TestFinalizeItemsBackgroundThenWork proves the two folds compose cleanly: each background round becomes its own
// scope=background placeholder without nested work folds, while ordinary real turns still get FoldWork.
func TestFinalizeItemsBackgroundThenWork(t *testing.T) {
	toolUse := func(seq int, id, name string) proto.Item {
		return proto.Item{ID: "c" + itoaTest(seq), Seq: seq, Role: "assistant", Kind: proto.KindToolUse,
			ToolUseID: id, ToolName: name, ToolInput: []byte(`{"command":"date"}`)}
	}
	toolResult := func(seq int, id string) proto.Item {
		return proto.Item{ID: "r" + itoaTest(seq), Seq: seq, Role: "user", Kind: proto.KindToolResult,
			ToolUseID: id, Text: "ok"}
	}
	// The background rounds end on a paired tool call/result; a bare substantive final answer is a protected
	// owner-visible reply and must not be folded (review #4).
	items := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "real question"},
		bgText(2, "real answer"),
		bgClose(3),
		bgSourceUser(10, "patrol", proto.SourcePatrol),
		bgText(11, "patrol checked"),
		toolUse(12, "p1", "Bash"), toolResult(13, "p1"), bgClose(14),
		bgSourceUser(20, "relay", proto.SourceConversation),
		bgText(21, "relay checked"),
		toolUse(22, "r1", "Bash"), toolResult(23, "r1"), bgClose(24),
	}
	p := Params{FoldWork: true, FoldBackground: true, Turns: 2}
	got := FinalizeItems(items, p)
	type anchor struct {
		seq, through int
		id           string
	}
	var folds []anchor
	for _, it := range got {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			if it.Fold.Rounds != 1 {
				t.Fatalf("Rounds=%d want 1", it.Fold.Rounds)
			}
			folds = append(folds, anchor{it.Seq, it.Fold.ThroughSeq, it.Fold.ThroughID})
		}
	}
	if len(folds) != 2 || folds[0] != (anchor{10, 14, "d14"}) || folds[1] != (anchor{20, 24, "d24"}) {
		t.Fatalf("ordered per-round anchors = %+v, want [10..14 d14] [20..24 d24] (items %+v)", folds, got)
	}
	// Raw input must remain untouched (persistence stores originals).
	if len(items) != 13 || items[2].Kind != "turn_duration" || items[3].Kind != proto.KindText {
		t.Fatal("FinalizeItems mutated its input")
	}
}

// TestFinalizeItemsBackgroundInactiveDefaultsKeepsOldBehavior ensures omitting the flag changes nothing.
func TestFinalizeItemsBackgroundInactiveKeepsOldBehavior(t *testing.T) {
	items := []proto.Item{
		bgSourceUser(10, "patrol", proto.SourcePatrol),
		bgText(11, "patrol answer"),
	}
	got := FinalizeItems(items, Params{FoldWork: true})
	for _, it := range got {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			t.Fatalf("background fold without flag: %+v", it.Fold)
		}
	}
}

// TestFinalizeItemsBackgroundReadScopes keeps raw, strict and after/range reads unfolded. Only latest/backward pages
// (including before_seq pagination) may compress; their sequence and clear-floor semantics stay unchanged (#37330).
func TestFinalizeItemsBackgroundReadScopes(t *testing.T) {
	after, through, before := 9, 14, 15
	items := []proto.Item{
		bgSourceUser(10, "patrol", proto.SourcePatrol),
		bgText(11, "patrol answer"),
		bgClose(12),
	}
	cases := []struct {
		name  string
		p     Params
		folds int
	}{
		{"raw without option", Params{}, 0},
		{"strict", Params{FoldBackground: true, Strict: true}, 0},
		{"after_seq", Params{FoldBackground: true, After: &after}, 0},
		{"from_seq through_seq", Params{FoldBackground: true, Through: &through}, 0},
		{"before_seq pagination", Params{FoldBackground: true, Before: &before}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FinalizeItems(items, tc.p)
			if n := countDHBackgroundFolds(got); n != tc.folds {
				t.Fatalf("folds=%d want %d (items %+v)", n, tc.folds, got)
			}
			if tc.folds == 0 && len(got) != len(items) {
				t.Fatalf("unfolded read changed item count: %d want %d", len(got), len(items))
			}
		})
	}
}

// TestFinalizeItemsBackgroundRespectsPendingIDs verifies the manager-provided active set reaches the pure fold.
func TestFinalizeItemsBackgroundRespectsPendingIDs(t *testing.T) {
	items := []proto.Item{
		bgSourceUser(10, "review", proto.SourceSupervision),
		{ID: "c11", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "ask-9", ToolName: "ask_user"},
		{ID: "r12", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "ask-9", Text: "asked"},
		bgClose(13),
	}
	got := FinalizeItems(items, Params{FoldBackground: true, PendingToolUseIDs: []string{"ask-9"}})
	for _, it := range got {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			t.Fatalf("active pending card must not fold: %+v", it.Fold)
		}
	}
}

// TestFinalizeItemsBackgroundRespectsActivePlanIDs proves an open task plan's plan_id reaches the pure fold and keeps
// its Start card visible; a plan id outside the active set still folds (review #8).
func TestFinalizeItemsBackgroundRespectsActivePlanIDs(t *testing.T) {
	items := []proto.Item{
		bgSourceUser(10, "supervise", proto.SourceSupervision),
		{ID: "c11", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "plan-1", ToolName: "task_plan",
			ToolInput: []byte(`{"plan_id":"plan-open-1"}`)},
		{ID: "r12", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "plan-1",
			Text: `{"plan_id":"plan-open-1","state":"open"}`},
		bgClose(13),
	}
	protected := FinalizeItems(items, Params{FoldBackground: true, ActivePlanIDs: []string{"plan-open-1"}})
	for _, it := range protected {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			t.Fatalf("open plan card must not fold: %+v", it.Fold)
		}
	}
	folded := FinalizeItems(items, Params{FoldBackground: true, ActivePlanIDs: []string{"plan-other"}})
	if got := countDHBackgroundFolds(folded); got != 1 {
		t.Fatalf("non-active plan receipt should fold, folds=%d: %+v", got, folded)
	}
}

func countDHBackgroundFolds(items []proto.Item) int {
	n := 0
	for _, it := range items {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			n++
		}
	}
	return n
}

// TestApplyBackgroundActiveBoundariesUnionsCallerAndLiveSets proves pending cards and open plans follow the same
// additive rule: a partial caller list cannot suppress the manager's authoritative live boundary (#37329).
func TestApplyBackgroundActiveBoundariesUnionsCallerAndLiveSets(t *testing.T) {
	c := New(nil,
		WithPendingInteractions(func(machine, sid string) []proto.Interaction {
			return []proto.Interaction{{ToolUseID: "live-pending"}}
		}),
		WithOpenPlanIDs(func(_ context.Context, machine, sid string) []string {
			return []string{"live-plan"}
		}),
	)
	p := Params{
		FoldBackground:    true,
		PendingToolUseIDs: []string{"caller-pending"},
		ActivePlanIDs:     []string{"caller-plan"},
	}
	c.applyBackgroundActiveBoundaries(context.Background(), "pc", "s1", &p)
	wantPending := []string{"caller-pending", "live-pending"}
	wantPlans := []string{"caller-plan", "live-plan"}
	if len(p.PendingToolUseIDs) != len(wantPending) || p.PendingToolUseIDs[0] != wantPending[0] || p.PendingToolUseIDs[1] != wantPending[1] {
		t.Fatalf("pending ids = %v, want %v", p.PendingToolUseIDs, wantPending)
	}
	if len(p.ActivePlanIDs) != len(wantPlans) || p.ActivePlanIDs[0] != wantPlans[0] || p.ActivePlanIDs[1] != wantPlans[1] {
		t.Fatalf("plan ids = %v, want %v", p.ActivePlanIDs, wantPlans)
	}

	off := Params{PendingToolUseIDs: []string{"caller-pending"}}
	c.applyBackgroundActiveBoundaries(context.Background(), "pc", "s1", &off)
	if len(off.PendingToolUseIDs) != 1 || off.PendingToolUseIDs[0] != "caller-pending" || len(off.ActivePlanIDs) != 0 {
		t.Fatalf("fold disabled must leave params untouched: %+v", off)
	}
}

// TestWithOpenPlanIDsResolvesOpenPlanIDs proves the root-injected plan reader reaches the fold O(1) set.
func TestWithOpenPlanIDsResolvesOpenPlanIDs(t *testing.T) {
	var gotMachine, gotSession string
	c := New(nil, WithOpenPlanIDs(func(_ context.Context, machine, sid string) []string {
		gotMachine, gotSession = machine, sid
		return []string{"plan-1", "plan-2"}
	}))
	ids := c.backgroundOpenPlanIDs(context.Background(), "pc", "s1")
	if gotMachine != "pc" || gotSession != "s1" {
		t.Fatalf("callback args=%q,%q want pc,s1", gotMachine, gotSession)
	}
	if len(ids) != 2 || ids[0] != "plan-1" || ids[1] != "plan-2" {
		t.Fatalf("ids=%v want [plan-1 plan-2]", ids)
	}
	if ids := New(nil).backgroundOpenPlanIDs(context.Background(), "pc", "s1"); ids != nil {
		t.Fatalf("without injection ids=%v want nil", ids)
	}
}

// TestWithPendingInteractionsResolvesLiveCardIDs proves the root-injected fleet callback reaches the fold's O(1)
// active set without a database or a host interface method.
func TestWithPendingInteractionsResolvesLiveCardIDs(t *testing.T) {
	var gotMachine, gotSession string
	c := New(nil, WithPendingInteractions(func(machine, sid string) []proto.Interaction {
		gotMachine, gotSession = machine, sid
		return []proto.Interaction{{ToolUseID: "ask-1"}, {ToolUseID: "ask-1"}, {ToolUseID: "ask-2"}}
	}))
	ids := c.backgroundPendingIDs("pc", "s1")
	if gotMachine != "pc" || gotSession != "s1" {
		t.Fatalf("callback args=%q,%q want pc,s1", gotMachine, gotSession)
	}
	if len(ids) != 2 || ids[0] != "ask-1" || ids[1] != "ask-2" {
		t.Fatalf("ids=%v want [ask-1 ask-2]", ids)
	}
	if ids := New(nil).backgroundPendingIDs("pc", "s1"); ids != nil {
		t.Fatalf("without injection ids=%v want nil", ids)
	}
}
