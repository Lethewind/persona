package transcript

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

func bgUser(seq int, text string, src *proto.MessageSource) proto.Item {
	it := proto.Item{ID: "u" + itoaSeq(seq), Seq: seq, TS: time.Unix(1700000000+int64(seq), 0), Role: "user", Kind: proto.KindText, Text: text}
	if src != nil {
		it.Source = src
	}
	return it
}

func bgAssistantText(seq int, text string) proto.Item {
	return proto.Item{ID: "a" + itoaSeq(seq), Seq: seq, TS: time.Unix(1700000000+int64(seq), 0), Role: "assistant", Kind: proto.KindText, Text: text}
}

func bgCall(seq int, id, name string, input string) proto.Item {
	return proto.Item{ID: "c" + itoaSeq(seq), Seq: seq, TS: time.Unix(1700000000+int64(seq), 0), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: name, ToolInput: json.RawMessage(input)}
}

func bgResult(seq int, id, text string) proto.Item {
	return proto.Item{ID: "r" + itoaSeq(seq), Seq: seq, TS: time.Unix(1700000000+int64(seq), 0), Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: text}
}

func itoaSeq(n int) string {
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

func patrolRound(base int, n int) []proto.Item {
	src := &proto.MessageSource{Kind: proto.SourcePatrol, Title: "routine patrol"}
	// Parsed patrol rows carry the followup injected marker, which keeps IsPagePrompt false.
	opening := bgUser(base, "patrol prompt", src)
	opening.Injected = &proto.Injected{Kind: proto.InjectedFollowup, State: "daily", Line: "patrol"}
	return []proto.Item{
		opening,
		bgAssistantText(base+1, "patrol checked things"),
		bgCall(base+2, "call-"+itoaSeq(n), "Bash", `{"command":"date"}`),
		bgResult(base+3, "call-"+itoaSeq(n), "ok"),
	}
}

// TestFoldBackgroundCompresses29PatrolRounds: the headline #35466 scenario — 29 heterogeneous patrol rounds between
// two real human exchanges each collapse to their own scope=background placeholder with Rounds=1 and exact anchors,
// so a standalone timeline card or section marker between any two rounds can keep its position (#37330).
func TestFoldBackgroundCompresses29PatrolRounds(t *testing.T) {
	items := []proto.Item{bgUser(1, "hello owner", nil), bgAssistantText(2, "hi there")}
	seq := 10
	for i := 0; i < 29; i++ {
		round := patrolRound(seq, i)
		items = append(items, round...)
		seq += 4
	}
	items = append(items, bgUser(seq, "second real question", nil), bgAssistantText(seq+1, "second answer"))

	got := FoldBackground(items, BackgroundFoldOptions{})
	var folds []proto.Item
	realUsers := 0
	for _, it := range got {
		if it.Kind == proto.KindFold {
			folds = append(folds, it)
		}
		if IsPagePrompt(it) {
			realUsers++
		}
	}
	if len(folds) != 29 {
		t.Fatalf("want one fold per patrol round (29), got %d", len(folds))
	}
	for i, fold := range folds {
		base := 10 + 4*i
		f := fold.Fold
		if f == nil || f.Scope != proto.FoldScopeBackground {
			t.Fatalf("fold %d scope = %+v", i, f)
		}
		if f.Rounds != 1 || f.Items != 4 {
			t.Fatalf("fold %d counts = rounds %d items %d, want 1/4", i, f.Rounds, f.Items)
		}
		if fold.ID != "fold:u"+itoaSeq(base) || fold.Seq != base || !fold.TS.Equal(time.Unix(1700000000+int64(base), 0)) {
			t.Fatalf("fold %d start anchor = %q seq %d ts %v", i, fold.ID, fold.Seq, fold.TS)
		}
		if f.ThroughSeq != base+3 || f.ThroughID != "r"+itoaSeq(base+3) || !f.Until.Equal(time.Unix(1700000000+int64(base+3), 0)) {
			t.Fatalf("fold %d end anchor = seq %d id %q until %v, want %d/r%s", i, f.ThroughSeq, f.ThroughID, f.Until, base+3, itoaSeq(base+3))
		}
		if len(f.Categories) != 1 || f.Categories[0].Kind != proto.FoldCategoryPatrol || f.Categories[0].Count != 1 {
			t.Fatalf("fold %d categories = %+v", i, f.Categories)
		}
		if i > 0 && folds[i-1].Fold.ThroughSeq >= fold.Seq {
			t.Fatalf("fold anchors are not strictly ordered at %d: previous through %d, next seq %d", i, folds[i-1].Fold.ThroughSeq, fold.Seq)
		}
	}
	if realUsers != 2 {
		t.Fatalf("both real user prompts must survive, got %d", realUsers)
	}
	if len(items) < 100 {
		t.Fatalf("fixture should hold >100 raw items, got %d", len(items))
	}
}

func TestFoldBackgroundIncompleteAnchorsKeepOnlyThatRoundRaw(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(round []proto.Item)
	}{
		{"missing start timestamp", func(round []proto.Item) { round[0].TS = time.Time{} }},
		{"zero start sequence", func(round []proto.Item) { round[0].Seq = 0 }},
		{"negative start sequence", func(round []proto.Item) { round[0].Seq = -1 }},
		{"end before start", func(round []proto.Item) { round[len(round)-1].Seq = round[0].Seq - 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			invalid := patrolRound(10, 0)
			tc.mutate(invalid)
			valid := patrolRound(20, 1)
			items := append(append([]proto.Item(nil), invalid...), valid...)
			got := FoldBackground(items, BackgroundFoldOptions{})
			if len(got) != len(invalid)+1 {
				t.Fatalf("want %d raw items plus one fold, got %d: %+v", len(invalid)+1, len(got), got)
			}
			for i := range invalid {
				if got[i].ID != invalid[i].ID || got[i].Seq != invalid[i].Seq || !got[i].TS.Equal(invalid[i].TS) || got[i].Kind == proto.KindFold {
					t.Fatalf("invalid round item %d was not preserved: got %+v want %+v", i, got[i], invalid[i])
				}
			}
			fold := got[len(invalid)]
			if fold.Kind != proto.KindFold || fold.Seq != 20 || fold.Fold == nil || fold.Fold.ThroughSeq != 23 || fold.Fold.Rounds != 1 {
				t.Fatalf("neighbouring valid round must still fold independently: %+v", fold)
			}
		})
	}
}

func TestFoldBackgroundHeterogeneousCategories(t *testing.T) {
	// Each background round ends on a paired tool call/result, so its one-line paragraph is intermediate rather
	// than a substantive final reply (which the fail-closed rule keeps visible, #35466 review #4).
	toolTail := func(seq int, id string) []proto.Item {
		return []proto.Item{
			bgCall(seq, id, "Bash", `{"command":"ok"}`),
			bgResult(seq+1, id, "ok"),
		}
	}
	items := []proto.Item{
		bgUser(1, "q1", nil), bgAssistantText(2, "a1"),
		bgUser(10, "supervise me", &proto.MessageSource{Kind: proto.SourceSupervision}),
		bgAssistantText(11, "supervised"),
	}
	items = append(items, toolTail(12, "sup-1")...)
	items = append(items,
		bgUser(20, "relay from peer", &proto.MessageSource{Kind: proto.SourceConversation}),
		bgAssistantText(21, "relayed"),
	)
	items = append(items, toolTail(22, "relay-1")...)
	items = append(items,
		bgUser(30, "scheduled", &proto.MessageSource{Kind: proto.SourceScheduledTask}),
		bgAssistantText(31, "done"),
	)
	items = append(items, toolTail(32, "sched-1")...)
	items = append(items,
		bgUser(40, "patrol", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "p"}),
		bgAssistantText(41, "patrolled"),
	)
	items = append(items, toolTail(42, "patrol-1")...)
	items = append(items, bgUser(50, "q2", nil), bgAssistantText(51, "a2"))
	got := FoldBackground(items, BackgroundFoldOptions{})
	if len(got) != 8 { // q1,a1 + four one-round folds + q2,a2
		t.Fatalf("want 8 items (2 exchanges + 4 folds), got %d: %+v", len(got), got)
	}
	want := []struct {
		seq, through int
		category     proto.FoldBackgroundCategory
	}{
		{10, 13, proto.FoldCategorySupervision},
		{20, 23, proto.FoldCategoryConversation},
		{30, 33, proto.FoldCategoryScheduledTask},
		{40, 43, proto.FoldCategoryPatrol},
	}
	for i, w := range want {
		fold := got[2+i]
		if fold.Kind != proto.KindFold || fold.Seq != w.seq || fold.Fold == nil {
			t.Fatalf("fold %d = %+v", i, fold)
		}
		f := fold.Fold
		if f.Rounds != 1 || f.ThroughSeq != w.through || len(f.Categories) != 1 ||
			f.Categories[0].Kind != w.category || f.Categories[0].Count != 1 {
			t.Fatalf("fold %d anchors/categories = seq %d through %d rounds %d categories %+v", i, fold.Seq, f.ThroughSeq, f.Rounds, f.Categories)
		}
	}
}

func TestFoldBackgroundHardBoundariesNeverFold(t *testing.T) {
	patrolOpening := func() proto.Item {
		return bgUser(10, "patrol", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "p"})
	}
	cases := []struct {
		name  string
		items []proto.Item
	}{
		{"terminal error notice", []proto.Item{
			patrolOpening(), bgAssistantText(11, "ok"),
			{ID: "err", Seq: 12, Role: "assistant", Kind: proto.KindNotice, Text: "API 错误：boom"},
		}},
		{"interrupted notice", []proto.Item{
			patrolOpening(), bgAssistantText(11, "ok"),
			{ID: "int", Seq: 12, Role: "assistant", Kind: proto.KindNotice, Text: InterruptedNotice},
		}},
		{"model refusal", []proto.Item{
			patrolOpening(), bgAssistantText(11, "ok"),
			{ID: "ref", Seq: 12, Role: "assistant", Kind: proto.KindNotice, ModelRefusal: &proto.ModelRefusal{Text: "no"}},
		}},
		{"urgent call", []proto.Item{
			patrolOpening(), bgCall(11, "urg", "urgent_call", `{}`), bgResult(12, "urg", "ringing"),
		}},
		{"owner quoted push", []proto.Item{
			bgUser(10, "quoted", &proto.MessageSource{Kind: proto.SourceConversation, OwnerQuoted: true}),
			bgAssistantText(11, "relayed"),
		}},
		{"owner subscribed push", []proto.Item{
			bgUser(10, "sub", &proto.MessageSource{Kind: proto.SourceNotice, OwnerSubscribed: true}),
			bgAssistantText(11, "notified"),
		}},
		{"user visibility supervision finish", []proto.Item{
			bgUser(10, "sup", &proto.MessageSource{Kind: proto.SourceSupervision}),
			bgCall(11, "fin", "mcp__persona__supervision_finish", `{"visibility":"user"}`),
			bgResult(12, "fin", `{"visibility":"user"}`),
		}},
		{"supervision user marker", []proto.Item{
			patrolOpening(),
			{ID: "su", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "x", SupervisionUser: true},
		}},
		{"notify user owner quote argument", []proto.Item{
			patrolOpening(),
			bgCall(11, "n1", "mcp__persona__notify_user", `{"owner_quote":"the owner said this"}`),
			bgResult(12, "n1", "sent"),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FoldBackground(tc.items, BackgroundFoldOptions{})
			if len(got) != len(tc.items) {
				t.Fatalf("protected round must survive whole: in=%d out=%d: %+v", len(tc.items), len(got), got)
			}
			for _, it := range got {
				if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
					t.Fatalf("hard boundary round was folded: %+v", it.Fold)
				}
			}
		})
	}
}

func TestFoldBackgroundActivePendingApprovalNeverFolds(t *testing.T) {
	items := []proto.Item{
		bgUser(10, "review me", &proto.MessageSource{Kind: proto.SourceSupervision}),
		bgCall(11, "ask-1", "mcp__persona__ask_user", `{}`),
		bgResult(12, "ask-1", "asked"),
	}
	// The tool use id is in the active pending set: never fold.
	got := FoldBackground(items, BackgroundFoldOptions{activePendingToolUseIDs: []string{"ask-1"}})
	if len(got) != len(items) {
		t.Fatalf("active pending round must stay whole: %d vs %d", len(got), len(items))
	}
	// Without the pending id (settled historical approval), it folds as settled_approval.
	got = FoldBackground(items, BackgroundFoldOptions{})
	if len(got) != 1 || got[0].Fold == nil || got[0].Fold.Categories[0].Kind != proto.FoldCategorySettledApproval {
		t.Fatalf("settled approval should fold: %+v", got)
	}
}

func TestFoldBackgroundUnpairedCallIsLiveBoundary(t *testing.T) {
	items := []proto.Item{
		bgUser(10, "patrol", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "p"}),
		bgCall(11, "running", "Bash", `{}`), // no result: still running
	}
	got := FoldBackground(items, BackgroundFoldOptions{})
	for _, it := range got {
		if it.Kind == proto.KindFold {
			t.Fatalf("unpaired live call must not fold: %+v", it)
		}
	}
	// TailLive protects a finished-looking but still-live last round.
	paired := []proto.Item{
		bgUser(10, "patrol", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "p"}),
		bgAssistantText(11, "still typing"),
	}
	if got := FoldBackground(paired, BackgroundFoldOptions{tailLive: true}); len(got) != 2 {
		t.Fatalf("TailLive must keep the tail round whole: %+v", got)
	}
}

func TestFoldBackgroundSettledApprovalFolds(t *testing.T) {
	items := []proto.Item{
		bgUser(10, "review", &proto.MessageSource{Kind: proto.SourceSupervision}),
		bgCall(11, "rev", "task_review", `{"verdict":"accepted"}`),
		bgResult(12, "rev", `{"background":true,"message":"accepted"}`),
	}
	got := FoldBackground(items, BackgroundFoldOptions{})
	if len(got) != 1 || got[0].Fold == nil {
		t.Fatalf("settled internal review must fold: %+v", got)
	}
	if got[0].Fold.Categories[0].Kind != proto.FoldCategorySettledApproval {
		t.Fatalf("category = %+v", got[0].Fold.Categories)
	}
}

func TestFoldBackgroundKeepsIndependentAnchorsForAdjacentRuns(t *testing.T) {
	// Background rounds end on a paired tool call/result so the earlier one-line paragraph is intermediate; a bare
	// non-narration final answer is a protected owner-visible reply (#35466 review #4).
	items := []proto.Item{
		bgUser(1, "real one", nil), bgAssistantText(2, "answer"),
		bgUser(10, "p1", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "p"}),
		bgAssistantText(11, "x"), bgCall(12, "p1c", "Bash", `{"command":"a"}`), bgResult(13, "p1c", "ok"),
		bgUser(20, "p2", &proto.MessageSource{Kind: proto.SourceFollowup, Title: "follow"}),
		bgAssistantText(21, "y"), bgCall(22, "p2c", "Bash", `{"command":"b"}`), bgResult(23, "p2c", "ok"),
		bgUser(30, "real two", nil), bgAssistantText(31, "answer2"),
		bgUser(40, "p3", &proto.MessageSource{Kind: proto.SourceConversation}),
		bgAssistantText(41, "z"), bgCall(42, "p3c", "Bash", `{"command":"c"}`), bgResult(43, "p3c", "ok"),
	}
	got := FoldBackground(items, BackgroundFoldOptions{})
	// real1, answer, fold(p1), fold(p2), real2, answer2, fold(p3)
	if len(got) != 7 {
		t.Fatalf("want 7 items, got %d: %+v", len(got), got)
	}
	for _, tc := range []struct {
		index        int
		seq, through int
	}{
		{2, 10, 13},
		{3, 20, 23},
		{6, 40, 43},
	} {
		it := got[tc.index]
		if it.Kind != proto.KindFold || it.Fold == nil || it.Fold.Rounds != 1 || it.Seq != tc.seq || it.Fold.ThroughSeq != tc.through {
			t.Fatalf("index %d = %+v, want one-round fold seq %d through %d", tc.index, it, tc.seq, tc.through)
		}
	}
	// A standalone card or fresh-section marker has no transcript row of its own. Its logical boundary can sit in the
	// open interval after A's through_seq and before B's start; the two anchors keep it between them.
	const markerAfterSeq = 13
	if got[2].Fold.ThroughSeq > markerAfterSeq || markerAfterSeq >= got[3].Seq {
		t.Fatalf("marker after seq %d is not between A(%d..%d) and B(seq %d)", markerAfterSeq, got[2].Seq, got[2].Fold.ThroughSeq, got[3].Seq)
	}
}

func TestScanBackgroundTurnWindowCapped(t *testing.T) {
	// One real prompt far older than a huge newest background tail. Scanning backwards hits rawLimit inside the
	// tail before reaching the prompt: the caller safely closes with a summary + has_more instead of scanning all.
	var items []proto.Item
	items = append(items, bgUser(1, "old real", nil))
	for i := 0; i < 3000; i++ {
		items = append(items, bgAssistantText(100+i, "work"))
	}
	start, seen, capped := ScanBackgroundTurnWindow(items, 2, 500)
	if !capped || seen != 0 {
		t.Fatalf("want capped with 0 prompts, got start=%d seen=%d capped=%v", start, seen, capped)
	}
	if start == 0 {
		t.Fatal("cap must leave a non-zero start")
	}
}

func TestBackgroundTurnPageCapClosesWithFold(t *testing.T) {
	var items []proto.Item
	items = append(items, bgUser(1, "old real", nil), bgAssistantText(2, "answer"))
	for i := 0; i < 3000; i++ {
		items = append(items, bgAssistantText(100+i, "work"))
	}
	page, seen, capped := BackgroundTurnPage(items, 2, 500, BackgroundFoldOptions{})
	if !capped || seen != 0 {
		t.Fatalf("want capped no prompt, seen=%d capped=%v", seen, capped)
	}
	if len(page) == 0 {
		t.Fatal("capped scan must still return the bounded window for the summary")
	}
}

func TestBackgroundTurnPage29PatrolsOneRequest(t *testing.T) {
	items := []proto.Item{bgUser(1, "q1", nil), bgAssistantText(2, "a1")}
	seq := 10
	for i := 0; i < 29; i++ {
		items = append(items, patrolRound(seq, i)...)
		seq += 4
	}
	items = append(items, bgUser(seq, "q2", nil), bgAssistantText(seq+1, "a2"))
	// turns=2 must bring back both real exchanges plus one independent placeholder per patrol round.
	page, seen, capped := BackgroundTurnPage(items, 2, 10000, BackgroundFoldOptions{})
	if capped {
		t.Fatal("scan should not cap within 10000 raw items")
	}
	if seen != 2 {
		t.Fatalf("seen prompts=%d want 2", seen)
	}
	var folds, users, rounds int
	for _, it := range page {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			folds++
			rounds += it.Fold.Rounds
		}
		if IsPagePrompt(it) {
			users++
		}
	}
	if folds != 29 || rounds != 29 || users != 2 {
		t.Fatalf("page folds=%d rounds=%d users=%d, items=%d", folds, rounds, users, len(page))
	}
}

func TestFoldBackgroundIdempotentAndDoesNotMutate(t *testing.T) {
	items := []proto.Item{
		bgUser(1, "q", nil),
		bgUser(10, "p", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "p"}),
		bgAssistantText(11, "x"),
	}
	original := append([]proto.Item(nil), items...)
	got := FoldBackground(items, BackgroundFoldOptions{})
	again := FoldBackground(got, BackgroundFoldOptions{})
	if len(again) != len(got) {
		t.Fatalf("not idempotent: %d -> %d", len(got), len(again))
	}
	for i := range items {
		if items[i].Text != original[i].Text || items[i].Seq != original[i].Seq {
			t.Fatal("input mutated")
		}
	}
}

func TestFoldNodePageReadsRawParamsAndComposesWork(t *testing.T) {
	close := func(seq int) proto.Item {
		return proto.Item{ID: "d" + itoaSeq(seq), Seq: seq, Kind: "turn_duration",
			TurnDuration: &proto.TurnDuration{DurationMS: 10, Source: "test"}}
	}
	items := []proto.Item{
		bgUser(1, "real q", nil), bgAssistantText(2, "real a"), close(3),
		bgUser(10, "p", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "p"}),
		bgAssistantText(11, "x"), bgCall(12, "np", "Bash", `{"command":"date"}`), bgResult(13, "np", "ok"), close(14),
	}
	raw := json.RawMessage(`{"turns":2,"fold_background":true,"fold_work":true}`)
	got := FoldNodePage(NewFile(""), items, raw, true, 0, nil)
	var bg int
	for _, it := range got {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			bg++
		}
	}
	if bg != 1 {
		t.Fatalf("raw params must enable background fold, got %+v", got)
	}
	// Without the flag the helper keeps the legacy FoldWork path and no background placeholder.
	plain := FoldNodePage(NewFile(""), items, json.RawMessage(`{"turns":2,"fold_work":true}`), true, 0, nil)
	for _, it := range plain {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			t.Fatal("background fold must not run without fold_background")
		}
	}
	if limit := TurnPageRawLimit(json.RawMessage(`{"fold_background":true}`)); limit != BackgroundRawScanLimit {
		t.Fatalf("raw limit = %d want %d", limit, BackgroundRawScanLimit)
	}
	if limit := TurnPageRawLimit(json.RawMessage(`{}`)); limit != 2000 {
		t.Fatalf("default raw limit = %d want 2000", limit)
	}
}

func TestFoldBackgroundJSONShape(t *testing.T) {
	items := []proto.Item{
		bgUser(10, "p", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "p"}),
		bgAssistantText(11, "x"),
		bgCall(12, "j1", "Bash", `{"command":"date"}`), bgResult(13, "j1", "ok"),
	}
	got := FoldBackground(items, BackgroundFoldOptions{})
	if len(got) != 1 || got[0].Kind != proto.KindFold {
		t.Fatalf("tool-terminated patrol round should fold to one placeholder: %+v", got)
	}
	raw, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{`"scope":"background"`, `"rounds":1`, `"categories":[{"kind":"patrol","count":1}]`} {
		if !strings.Contains(s, want) {
			t.Fatalf("JSON %s missing %s", s, want)
		}
	}
}

func TestPendingToolUseIDsFromInteractions(t *testing.T) {
	got := PendingToolUseIDsFromInteractions([]proto.Interaction{
		{ToolUseID: "ask-1"},
		{ToolUseID: "ask-1"}, // duplicate live card (fleet + review mirror)
		{ToolUseID: "ask-2"},
		{ToolUseID: ""}, // card without a tool-use id contributes nothing
	})
	want := []string{"ask-1", "ask-2"}
	if len(got) != len(want) {
		t.Fatalf("ids=%v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ids=%v want %v (order preserved)", got, want)
		}
	}
	if PendingToolUseIDsFromInteractions(nil) != nil {
		t.Fatal("nil interactions must yield nil ids")
	}
}

// The five tests below pin the high-confidence boundary defects ma-review found on top of PR #35970
// (Refs #35466, Refs #28869). Each states both the protected (positive) and the still-foldable (negative) side.

// Defect 1 (P1): taskPlanReceiptID must read the production plain-text "Plan <id> needs the user's Start" receipt,
// not only JSON plan_id/id, so an open plan protects its tool-terminated background round.
func TestFoldBackgroundTaskPlanReceiptPlainTextID(t *testing.T) {
	const plainStart = "Plan plan-start-7 needs the user's Start on its card; nothing has started through this call.\n"
	receiptID := func(text string) string {
		r := bgResult(12, "p1", text)
		return taskPlanReceiptID(&r)
	}

	t.Run("plain text id", func(t *testing.T) {
		if got := receiptID(plainStart); got != "plan-start-7" {
			t.Fatalf("plain-text plan id = %q want plan-start-7", got)
		}
	})

	t.Run("plain text id after timestamp headers", func(t *testing.T) {
		text := "Created At: 2026-12-20T01:00:00Z\nCompleted At: 2026-12-20T01:00:01Z\nOutput:\n" + plainStart
		if got := receiptID(text); got != "plan-start-7" {
			t.Fatalf("headed plain-text plan id = %q want plan-start-7", got)
		}
	})

	t.Run("json plan_id still wins", func(t *testing.T) {
		if got := receiptID(`{"plan_id":"plan-json-1","state":"open"}`); got != "plan-json-1" {
			t.Fatalf("json plan id = %q want plan-json-1", got)
		}
	})

	t.Run("json id fallback", func(t *testing.T) {
		if got := receiptID(`{"id":"plan-id-fallback"}`); got != "plan-id-fallback" {
			t.Fatalf("json id = %q want plan-id-fallback", got)
		}
	})

	t.Run("plain prose without Start receipt yields empty", func(t *testing.T) {
		if got := receiptID("Plan the next step carefully."); got != "" {
			t.Fatalf("non-receipt prose id = %q want empty", got)
		}
	})

	t.Run("nil result yields empty", func(t *testing.T) {
		if got := taskPlanReceiptID(nil); got != "" {
			t.Fatalf("nil result id = %q want empty", got)
		}
	})

	planRound := func(receipt string) []proto.Item {
		return reviewToolRound(reviewSupervisionOpening(), "plan-plain", "task_plan",
			`{"plan_id":"plan-start-7"}`, receipt)
	}

	t.Run("plain text receipt matching active plan protects", func(t *testing.T) {
		opts := BackgroundFoldOptions{}.WithActivePlanIDs([]string{"plan-start-7"})
		assertNoBackgroundFold(t, "plain Start receipt", FoldBackground(planRound(plainStart), opts))
	})

	t.Run("plain text receipt with inactive plan still folds", func(t *testing.T) {
		opts := BackgroundFoldOptions{}.WithActivePlanIDs([]string{"plan-other"})
		if got := FoldBackground(planRound(plainStart), opts); countBackgroundFolds(got) != 1 {
			t.Fatalf("inactive plain-text plan should fold: %+v", got)
		}
	})

	t.Run("plain text receipt without active set folds", func(t *testing.T) {
		if got := FoldBackground(planRound(plainStart), BackgroundFoldOptions{}); countBackgroundFolds(got) != 1 {
			t.Fatalf("no active plan set should fold: %+v", got)
		}
	})
}

// Defect 2 (P1): parked/rework task_review verdicts stay visible when the receipt shows the server converted the
// postponement/rework into an owner decision; a genuinely internal parked/rework receipt still folds.
func TestFoldBackgroundParkedReworkEscalation(t *testing.T) {
	escalatedReceipts := map[string]string{
		"postpone ask phrase":   "The owner was asked whether to postpone it until tomorrow.",
		"waits for user phrase": "The rework now waits for the user to pick a candidate.",
		"owner_action json":     `{"verdict":"parked","owner_action":true}`,
		"needs_user json":       `{"needs_user":true}`,
		"legacy candidate text": "Rework started on the next model candidate.",
	}
	for _, verdict := range []string{"parked", "rework"} {
		for label, receipt := range escalatedReceipts {
			t.Run(verdict+"/"+label+" protected", func(t *testing.T) {
				input := fmt.Sprintf(`{"verdict":%q}`, verdict)
				items := reviewToolRound(reviewSupervisionOpening(), "rv-escal", "task_review", input, receipt)
				assertNoBackgroundFold(t, verdict+"/"+label, FoldBackground(items, BackgroundFoldOptions{}))
			})
		}
	}

	internalReceipts := map[string]string{
		"background json": `{"background":true,"verdict":"parked"}`,
		"plain internal":  "parked internally without contacting the owner",
	}
	for _, verdict := range []string{"parked", "rework"} {
		for label, receipt := range internalReceipts {
			t.Run(verdict+"/"+label+" still folds", func(t *testing.T) {
				input := fmt.Sprintf(`{"verdict":%q}`, verdict)
				items := reviewToolRound(reviewSupervisionOpening(), "rv-internal", "task_review", input, receipt)
				got := FoldBackground(items, BackgroundFoldOptions{})
				if countBackgroundFolds(got) != 1 {
					t.Fatalf("internal %s/%s should fold: %+v", verdict, label, got)
				}
			})
		}
	}

	// Direct helper pins the escalation gate independently of classification.
	res := bgResult(12, "rv", "The owner was asked whether to postpone it.")
	if !taskReviewIsOwnerFacing(json.RawMessage(`{"verdict":"parked"}`), &res) {
		t.Fatal("parked with postpone-ask receipt must be owner-facing")
	}
	internal := bgResult(12, "rv", `{"background":true}`)
	if taskReviewIsOwnerFacing(json.RawMessage(`{"verdict":"rework"}`), &internal) {
		t.Fatal("rework with an internal background receipt must not be owner-facing")
	}
}

// Defect 3 (P1): a queued level=user supervision injection or an owner-quoted/subscribed row that also parses as an
// injection block is an independent protected boundary; a non-user automated injection stays absorbed.
func TestFoldBackgroundQueuedUserLevelAndOwnerInjections(t *testing.T) {
	queued := func() proto.Item {
		return proto.Item{ID: "q", Seq: 20, TS: reviewTS(20), Role: "user", Kind: proto.KindText,
			Text: "queued supervision", Queued: true}
	}

	t.Run("isQueuedOwnerInput precedence", func(t *testing.T) {
		cases := []struct {
			name string
			mut  func(*proto.Item)
			want bool
		}{
			{"level user injection", func(it *proto.Item) {
				it.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise", Level: "user"}
			}, true},
			{"owner quoted with injection block", func(it *proto.Item) {
				it.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise", Level: ""}
				it.Source = &proto.MessageSource{Kind: proto.SourceConversation, OwnerQuoted: true}
			}, true},
			{"owner subscribed with injection block", func(it *proto.Item) {
				it.Injected = &proto.Injected{Kind: proto.InjectedTaskNotice, State: "needs"}
				it.Source = &proto.MessageSource{Kind: proto.SourceNotice, OwnerSubscribed: true}
			}, true},
			{"non-user triage injection absorbed", func(it *proto.Item) {
				it.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise", Level: "triage"}
			}, false},
			{"unmarked injection absorbed", func(it *proto.Item) {
				it.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise"}
			}, false},
			{"plain owner text boundary", func(it *proto.Item) {}, true},
			{"automated patrol source absorbed", func(it *proto.Item) {
				it.Source = &proto.MessageSource{Kind: proto.SourcePatrol, Title: "p"}
			}, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				it := queued()
				tc.mut(&it)
				if got := isQueuedOwnerInput(it); got != tc.want {
					t.Fatalf("isQueuedOwnerInput = %v want %v", got, tc.want)
				}
			})
		}
	})

	toolTerminated := reviewToolRound(reviewSupervisionOpening(), "bg1", "Bash", `{"command":"date"}`, "ok")

	t.Run("level user queued injection survives the tool-terminated round", func(t *testing.T) {
		q := queued()
		q.Text = "Supervision needs your decision"
		q.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise", Level: "user", Line: "decide"}
		got := FoldBackground(append(append([]proto.Item{}, toolTerminated...), q), BackgroundFoldOptions{})
		if countBackgroundFolds(got) != 1 {
			t.Fatalf("prefix should fold once and the user injection stay raw: %+v", got)
		}
		found := false
		for _, it := range got {
			if it.Kind != proto.KindFold && it.Text == "Supervision needs your decision" {
				found = true
			}
		}
		if !found {
			t.Fatalf("level=user queued injection must survive raw: %+v", got)
		}
	})

	t.Run("owner quoted queued injection survives", func(t *testing.T) {
		q := queued()
		q.Text = "the owner's own words"
		q.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise"}
		q.Source = &proto.MessageSource{Kind: proto.SourceConversation, OwnerQuoted: true}
		got := FoldBackground(append(append([]proto.Item{}, toolTerminated...), q), BackgroundFoldOptions{})
		if countBackgroundFolds(got) != 1 {
			t.Fatalf("prefix should fold once and the owner quote stay raw: %+v", got)
		}
		found := false
		for _, it := range got {
			if it.Kind != proto.KindFold && it.Text == "the owner's own words" {
				found = true
			}
		}
		if !found {
			t.Fatalf("owner-quoted queued injection must survive raw: %+v", got)
		}
	})

	t.Run("non-user queued injection stays absorbed", func(t *testing.T) {
		q := queued()
		q.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise", Level: "triage"}
		got := FoldBackground(append(append([]proto.Item{}, toolTerminated...), q), BackgroundFoldOptions{})
		if countBackgroundFolds(got) != 1 || len(got) != 1 {
			t.Fatalf("automated queued injection must be absorbed into one fold: %+v", got)
		}
	})
}

// Defect 4 (P2): historical dotted Persona names (persona.<tool>, jarvis.<tool>) normalize to bare names via the
// shared PersonaToolCall logic, so task_plan (and the other owner tools) are not skipped.
func TestFoldBackgroundDottedPersonaToolNames(t *testing.T) {
	t.Run("foldToolBareName normalization", func(t *testing.T) {
		cases := []struct {
			name string
			want string
		}{
			{"persona.task_plan", "task_plan"},
			{"jarvis.task_plan", "task_plan"},
			{"persona.task_review", "task_review"},
			{"jarvis.notify_user", "notify_user"},
			{"persona.ask_escalate", "ask_escalate"},
			{"mcp__persona__task_plan", "task_plan"},
			{"mcp__jarvis__task_plan", "task_plan"},
			{"task_plan", "task_plan"},
			{"other-server.task_plan", ""}, // a dotted name on another server is not Persona's tool
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := foldToolBareName(proto.Item{ToolName: tc.name}); got != tc.want {
					t.Fatalf("foldToolBareName(%q) = %q want %q", tc.name, got, tc.want)
				}
			})
		}
	})

	t.Run("dispatch envelope with dotted inner name", func(t *testing.T) {
		env, err := json.Marshal(map[string]any{
			"name":      "persona.task_plan",
			"arguments": map[string]any{"plan_id": "plan-env-dot"},
		})
		if err != nil {
			t.Fatal(err)
		}
		use := proto.Item{ToolName: compat.FoldCallTool, ToolInput: env}
		if got := foldToolBareName(use); got != "task_plan" {
			t.Fatalf("envelope dotted inner name = %q want task_plan", got)
		}
	})

	t.Run("dotted task_plan receipt protects active plan", func(t *testing.T) {
		for _, name := range []string{"persona.task_plan", "jarvis.task_plan"} {
			items := []proto.Item{
				reviewSupervisionOpening(),
				bgCall(11, "pd", name, `{}`),
				bgResult(12, "pd", `{"plan_id":"plan-dotted-1"}`),
			}
			opts := BackgroundFoldOptions{}.WithActivePlanIDs([]string{"plan-dotted-1"})
			assertNoBackgroundFold(t, name, FoldBackground(items, opts))
		}
	})

	t.Run("dotted non-Persona task_plan does not protect", func(t *testing.T) {
		items := []proto.Item{
			reviewSupervisionOpening(),
			bgCall(11, "pd", "other.task_plan", `{}`),
			bgResult(12, "pd", `{"plan_id":"plan-dotted-1"}`),
		}
		opts := BackgroundFoldOptions{}.WithActivePlanIDs([]string{"plan-dotted-1"})
		if got := FoldBackground(items, opts); countBackgroundFolds(got) != 1 {
			t.Fatalf("other-server dotted name must not be treated as Persona task_plan: %+v", got)
		}
	})

	t.Run("dotted owner tools still grade as owner-facing", func(t *testing.T) {
		cases := []struct {
			name   string
			tool   string
			input  string
			result string
		}{
			{"task_review", "persona.task_review", `{"verdict":"needs_user"}`, `{}`},
			{"notify_user", "jarvis.notify_user", `{"message":"ring"}`, `{"sent":true}`},
			{"ask_escalate", "persona.ask_escalate", `{}`, `{"background":false}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				items := reviewToolRound(reviewSupervisionOpening(), "dot-"+tc.name, tc.tool, tc.input, tc.result)
				assertNoBackgroundFold(t, tc.tool, FoldBackground(items, BackgroundFoldOptions{}))
			})
		}
	})
}

// Defect 5 (P2): an incomplete/truncated/non-JSON task_review input (including Stored.Complete=false) fails closed
// and keeps the round visible; a complete valid internal review still folds.
func TestFoldBackgroundIncompleteTaskReviewFailsClosed(t *testing.T) {
	t.Run("helper unmarshal failures fail closed", func(t *testing.T) {
		result := bgResult(12, "rv", `{"background":true}`)
		for _, input := range []json.RawMessage{
			nil,
			json.RawMessage(``),
			json.RawMessage(`{"verdict":"parked"`), // truncated
			json.RawMessage(`not json`),
			json.RawMessage(`[1,2,3]`), // valid JSON but not an object
		} {
			if !taskReviewIsOwnerFacing(input, &result) {
				t.Fatalf("input %q must fail closed (owner-facing)", string(input))
			}
		}
	})

	t.Run("helper valid internal review still folds", func(t *testing.T) {
		result := bgResult(12, "rv", `{"background":true}`)
		if taskReviewIsOwnerFacing(json.RawMessage(`{"verdict":"accepted"}`), &result) {
			t.Fatal("complete accepted background review must not be owner-facing")
		}
	})

	t.Run("Stored.Complete=false oversized call protects", func(t *testing.T) {
		use := bgCall(11, "inc1", "task_review", `{"verdict":"accepted"}`)
		use.Stored = &proto.StoredItem{Complete: false, SourceBytes: 900000}
		items := []proto.Item{
			reviewSupervisionOpening(),
			use,
			bgResult(12, "inc1", `{"background":true}`),
		}
		assertNoBackgroundFold(t, "stored incomplete", FoldBackground(items, BackgroundFoldOptions{}))
	})

	t.Run("Stored.Complete=false protects even with an error result", func(t *testing.T) {
		use := bgCall(11, "inc1e", "task_review", `{"verdict":"accepted"}`)
		use.Stored = &proto.StoredItem{Complete: false, SourceBytes: 900000}
		errResult := bgResult(12, "inc1e", "tool failed")
		errResult.IsError = true
		items := []proto.Item{reviewSupervisionOpening(), use, errResult}
		assertNoBackgroundFold(t, "stored incomplete + error", FoldBackground(items, BackgroundFoldOptions{}))
	})

	t.Run("truncated JSON arguments protect", func(t *testing.T) {
		items := reviewToolRound(reviewSupervisionOpening(), "inc2", "task_review",
			`{"verdict":"parked`, `{"background":true}`)
		assertNoBackgroundFold(t, "truncated input", FoldBackground(items, BackgroundFoldOptions{}))
	})

	t.Run("missing arguments protect", func(t *testing.T) {
		items := reviewToolRound(reviewSupervisionOpening(), "inc3", "task_review",
			``, `{"background":true}`)
		assertNoBackgroundFold(t, "empty input", FoldBackground(items, BackgroundFoldOptions{}))
	})

	t.Run("complete parked internal review still folds", func(t *testing.T) {
		items := reviewToolRound(reviewSupervisionOpening(), "inc4", "task_review",
			`{"verdict":"parked"}`, `{"background":true}`)
		if got := FoldBackground(items, BackgroundFoldOptions{}); countBackgroundFolds(got) != 1 {
			t.Fatalf("complete internal parked review should fold: %+v", got)
		}
	})
}

// TestFoldBackgroundPlanAUnifiedBoundary pins the product decision for #36137: every non-user round without an active
// owner-action requirement is background activity and collapses into one contiguous group. In particular a routine
// autonomous task_review accepted closeout (with a Chinese prose conclusion and no background marker) and a settled /
// auto-dispatched task_plan summary must not split the run. Only a genuinely open Start card, an explicit owner
// decision/confirm, or a blocking error keeps a round visible.
func TestFoldBackgroundPlanAUnifiedBoundary(t *testing.T) {
	// acceptanceCloseout mirrors the production autonomous review: verdict accepted, no user_check, a plain Chinese
	// receipt and a Chinese closing paragraph. It must fold despite the prose conclusion and missing background flag.
	acceptanceCloseout := func(base int) []proto.Item {
		return []proto.Item{
			bgUser(base, "supervise the finished task", &proto.MessageSource{Kind: proto.SourceSupervision}),
			bgCall(base+1, "review-close-"+itoaSeq(base), "task_review", `{"verdict":"accepted","summary":"all checks pass"}`),
			bgResult(base+2, "review-close-"+itoaSeq(base), "验收通过，任务已自主关单。"),
			bgAssistantText(base+3, "已完成验收并关闭任务，无需你操作。"),
		}
	}

	// dispatchedPlanSummary mirrors the settled dispatch strip: the plan was auto-started and all tasks completed, so
	// its receipt names a plan that is no longer in the active Start set, followed by the "Dispatched N — N completed"
	// summary prose.
	dispatchedPlanSummary := func(base int) []proto.Item {
		return []proto.Item{
			bgUser(base, "dispatch the plan", &proto.MessageSource{Kind: proto.SourceSupervision}),
			bgCall(base+1, "plan-dispatch-"+itoaSeq(base), "task_plan", `{"plan_id":"plan-done-1"}`),
			bgResult(base+2, "plan-dispatch-"+itoaSeq(base), `{"plan_id":"plan-done-1","state":"completed","dispatched":3}`),
			bgAssistantText(base+3, "Dispatched 3 tasks — 3 completed."),
		}
	}

	patrol := func(base int) []proto.Item { return patrolRound(base, base/10) }
	followup := func(base int) []proto.Item {
		return []proto.Item{
			bgUser(base, "scheduled follow-up", &proto.MessageSource{Kind: proto.SourceFollowup, Title: "daily follow-up"}),
			bgAssistantText(base+1, "follow-up report ready"),
			bgCall(base+2, "fu-"+itoaSeq(base), "Bash", `{"command":"date"}`),
			bgResult(base+3, "fu-"+itoaSeq(base), "ok"),
		}
	}
	relay := func(base int) []proto.Item {
		return []proto.Item{
			bgUser(base, "relay result", &proto.MessageSource{Kind: proto.SourceConversation}),
			bgAssistantText(base+1, "the other conversation finished its research"),
		}
	}

	build := func() []proto.Item {
		items := []proto.Item{bgUser(1, "real question", nil), bgAssistantText(2, "real answer")}
		seq := 10
		for _, round := range [][]proto.Item{patrol(seq), acceptanceCloseout(seq + 10), dispatchedPlanSummary(seq + 20), followup(seq + 30), relay(seq + 40)} {
			items = append(items, round...)
			seq += 50
		}
		return append(items, bgUser(seq+1, "next real question", nil), bgAssistantText(seq+2, "next answer"))
	}

	t.Run("all settled non-user rounds keep one ordered anchor each", func(t *testing.T) {
		got := FoldBackground(build(), BackgroundFoldOptions{})
		if n := countBackgroundFolds(got); n != 5 {
			t.Fatalf("want five independent background folds, got %d: %+v", n, got)
		}
		for i := 0; i < 5; i++ {
			fold := got[2+i]
			if fold.Kind != proto.KindFold || fold.Fold == nil || fold.Fold.Rounds != 1 {
				t.Fatalf("slot %d must be a one-round fold, got %+v", 2+i, fold)
			}
			if i > 0 && got[1+i].Fold.ThroughSeq >= fold.Seq {
				t.Fatalf("fold %d crosses the next anchor: previous through %d, seq %d", i, got[1+i].Fold.ThroughSeq, fold.Seq)
			}
		}
		// Both real exchanges survive verbatim around the folds.
		users := 0
		for _, it := range got {
			if IsPagePrompt(it) {
				users++
			}
		}
		if users != 2 {
			t.Fatalf("both real user turns must survive, got %d", users)
		}
	})

	t.Run("an open Start card splits the run and stays raw", func(t *testing.T) {
		// The dispatched summary's plan id is now active (the card is awaiting Start), so that round is a hard
		// boundary: patrol and acceptance stay separate anchors, the plan round survives raw, then follow-up and relay
		// keep their own anchors.
		opts := BackgroundFoldOptions{}.WithActivePlanIDs([]string{"plan-done-1"})
		got := FoldBackground(build(), opts)
		if n := countBackgroundFolds(got); n != 4 {
			t.Fatalf("want four folds around the open Start round, got %d: %+v", n, got)
		}
		openPlanRaw := false
		for _, it := range got {
			if it.Kind == proto.KindToolUse && foldToolBareName(it) == "task_plan" {
				openPlanRaw = true
			}
		}
		if !openPlanRaw {
			t.Fatalf("the active task_plan call must survive raw: %+v", got)
		}
	})

	t.Run("accepted with user_check stays visible even without an error", func(t *testing.T) {
		items := []proto.Item{
			bgUser(10, "supervise", &proto.MessageSource{Kind: proto.SourceSupervision}),
			bgCall(11, "uc-1", "task_review", `{"verdict":"accepted","user_check":true}`),
			bgResult(12, "uc-1", `{"background":true}`),
			bgAssistantText(13, "Please confirm the acceptance."),
		}
		assertNoBackgroundFold(t, "accepted user_check", FoldBackground(items, BackgroundFoldOptions{}))
	})

	t.Run("needs_user review stays visible", func(t *testing.T) {
		items := acceptanceCloseout(10)
		// Rewrite the verdict to needs_user by rebuilding the call.
		items[1] = bgCall(11, "review-close-10", "task_review", `{"verdict":"needs_user"}`)
		assertNoBackgroundFold(t, "needs_user", FoldBackground(items, BackgroundFoldOptions{}))
	})

	t.Run("blocking terminal error still splits and protects", func(t *testing.T) {
		// The terminal error is its own background round (opening + error notice), so it separates the two patrol runs
		// instead of being absorbed into one contiguous fold.
		errorRound := []proto.Item{
			bgUser(30, "supervision tick", &proto.MessageSource{Kind: proto.SourceSupervision}),
			{ID: "err", Seq: 31, Role: "assistant", Kind: proto.KindNotice, Text: APIErrorPrefix + " boom"},
		}
		items := []proto.Item{
			bgUser(1, "q", nil), bgAssistantText(2, "a"),
		}
		items = append(items, patrol(10)...)
		items = append(items, errorRound...)
		items = append(items, patrol(40)...)
		got := FoldBackground(items, BackgroundFoldOptions{})
		if n := countBackgroundFolds(got); n != 2 {
			t.Fatalf("terminal error must split patrol runs into two folds, got %d: %+v", n, got)
		}
	})
}
