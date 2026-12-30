//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestRuntimeUserInputsDrainsPagesAndDeduplicates(t *testing.T) {
	n := &Node{}
	calls := []int{}
	index, err := n.runtimeUserInputs(context.Background(), "synthetic", 0, false, func(params any) (json.RawMessage, error) {
		p := params.(map[string]any)
		before, _ := p["before_seq"].(int)
		calls = append(calls, before)
		if p["lazy_images"] != true || p["limit"] != 500 {
			t.Fatalf("params %v", p)
		}
		items := []proto.Item{
			{ID: "reply-a2#0", Seq: 18, Role: "assistant", Kind: proto.KindText, Text: "- Next step is clear."},
			{ID: "input-b#0", Seq: 20, Role: "user", Kind: proto.KindImage},
			{ID: "input-b#1", Seq: 20, Role: "user", Kind: proto.KindImage},
			{ID: "reply-b#0", Seq: 21, Role: "assistant", Kind: proto.KindText, Text: "The images arrived."},
		}
		more := true
		if before == 18 {
			items = []proto.Item{
				{ID: "input-a#0", Seq: 5, Role: "user", Kind: proto.KindText, Text: "<USER_REQUEST>\n> Skip this\nCheck the run\n</USER_REQUEST>", Queued: true},
				{ID: "reply-a1#0", Seq: 10, Role: "assistant", Kind: proto.KindText, Text: "**Run passed.**"},
				{ID: "result#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "check", Text: "Raw tool output"},
				{ID: "reply-a2#0", Seq: 18, Role: "assistant", Kind: proto.KindText, Text: "- Next step is clear."},
			}
			more = false
		}
		out, e := json.Marshal(map[string]any{"items": items, "has_more": more, "history": "fixture-history"})
		return out, e
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []proto.UserInputPosition{
		{ID: "input-a#0", Seq: 5, Preview: "Check the run", Answer: "Run passed. Next step is clear."},
		{ID: "input-b#0", Seq: 20, Attachments: 2, Answer: "The images arrived."},
	}
	if index.Total != len(want) || !reflect.DeepEqual(index.Inputs, want) || !reflect.DeepEqual(calls, []int{0, 18}) {
		t.Fatalf("index %+v calls %v", index, calls)
	}
}

func TestRuntimeUserInputsBoundsFrozenHistory(t *testing.T) {
	n := &Node{}
	index, err := n.runtimeUserInputs(t.Context(), "synthetic", 9, false, func(params any) (json.RawMessage, error) {
		if p := params.(map[string]any); p["before_seq"] != 9 {
			t.Fatalf("unbounded source request: %v", p)
		}
		items := []proto.Item{
			{ID: "input#0", Seq: 7, Role: "user", Kind: proto.KindText, Text: "A question"},
			{ID: "reply#0", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Visible reply."},
			{ID: "late#0", Seq: 9, Role: "assistant", Kind: proto.KindText, Text: "Private retired reply."},
		}
		return json.Marshal(map[string]any{"items": items, "has_more": false, "history": "fixture"})
	})
	want := []proto.UserInputPosition{{ID: "input#0", Seq: 7, Preview: "A question", Answer: "Visible reply."}}
	if err != nil || index.Total != len(want) || !reflect.DeepEqual(index.Inputs, want) {
		t.Fatalf("frozen index = %+v, %v", index, err)
	}
}

func TestRuntimeUserInputsRefusesPartialOrRewrittenTotals(t *testing.T) {
	for _, scenario := range []string{"empty", "stuck", "rewrite", "compact_has_more", "compact_second_page"} {
		t.Run(scenario, func(t *testing.T) {
			n := &Node{}
			calls := 0
			_, err := n.runtimeUserInputs(context.Background(), "synthetic", 0, false, func(any) (json.RawMessage, error) {
				calls++
				history := "first"
				if scenario == "rewrite" && calls > 1 {
					history = "second"
				}
				items := []proto.Item{{ID: "input#0", Seq: 20, Role: "user", Kind: proto.KindText, Text: "Synthetic"}}
				if scenario == "empty" {
					items = nil
				}
				resp := map[string]any{"items": items, "has_more": true, "history": history}
				switch scenario {
				case "compact_has_more":
					resp["user_inputs_compact"] = true
					resp["has_more"] = true
				case "compact_second_page":
					if calls == 1 {
						resp["items"] = []proto.Item{{ID: "input-2#0", Seq: 20, Role: "user", Kind: proto.KindText, Text: "p2"}}
						resp["has_more"] = true
					} else {
						resp["items"] = []proto.Item{{ID: "input-1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "p1"}}
						resp["has_more"] = false
						resp["user_inputs_compact"] = true
					}
				}
				return json.Marshal(resp)
			})
			if err == nil {
				t.Fatal("incomplete or invalid compact index reported a total")
			}
			if scenario == "compact_has_more" && calls != 1 {
				t.Fatalf("compact_has_more should fail closed on page 1, made %d calls", calls)
			}
		})
	}
}

// buildHighlightFixture builds a realistic multi-page transcript covering user turns, /loop,
// wake boundaries, supervision rounds (silent vs promoted), decision tools, supervision tools,
// pending tools, starred items, heavy irrelevant tools, and an explicit-ClientMsgID user item.
func buildHighlightFixture(t0 time.Time) (items []proto.Item, pendingIDs, starredIDs []string) {
	heavyText := strings.Repeat("bash output line\n", 400)
	items = []proto.Item{
		// Turn 1: regular human prompt + owner-answered AskUserQuestion + heavy Bash noise
		{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "investigate latency"},
		{ID: "t1-bash-use", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "bash-1", ToolInput: json.RawMessage(`{"command":"ls"}`)},
		{ID: "t1-bash-res", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "bash-1", Text: heavyText},
		{ID: "t1-ask-use", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "AskUserQuestion", ToolUseID: "dec-1"},
		{ID: "t1-ask-res", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "dec-1", Text: "Use option B"},
		{ID: "a1#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Done with option B."},

		// Turn 2: /loop scheduled task with a pending tool (needs_you -> included as OriginScheduledTask)
		{ID: "u2#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "/loop check status"},
		{ID: "t2-pend-use", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "pend-1"},
		{ID: "a2#0", Seq: 12, Role: "assistant", Kind: proto.KindText, Text: "Waiting for permission."},

		// Turn 3: wake boundary prevents post-wake decision from attaching to turn 3
		{ID: "u3#0", Seq: 15, Role: "user", Kind: proto.KindText, Text: "quick check"},
		{ID: "a3#0", Seq: 16, Role: "assistant", Kind: proto.KindText, Text: "All good."},
		{ID: "w3#0", Seq: 17, Role: "system", Kind: proto.KindText, Wake: true, Text: "background wake"},
		{ID: "t3-postwake-use", Seq: 18, Role: "assistant", Kind: proto.KindToolUse, ToolName: "AskUserQuestion", ToolUseID: "dec-postwake"},
		{ID: "t3-postwake-res", Seq: 19, Role: "user", Kind: proto.KindToolResult, ToolUseID: "dec-postwake", Text: "Answered after wake"},

		// Turn 4: silent supervision round with task_review accepted+background + supervision_finish silent -> excluded
		{ID: "u4#0", Seq: 22, Role: "user", Kind: proto.KindText, Text: "supervise check", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{ID: "t4-rev-use", Seq: 23, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__task_review", ToolUseID: "rev-silent", ToolInput: json.RawMessage(`{"verdict":"accepted","user_check":false}`)},
		{ID: "t4-rev-res", Seq: 24, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rev-silent", Text: `{"background":true}`},
		{ID: "t4-fin-use", Seq: 25, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__supervision_finish", ToolUseID: "fin-silent"},
		{ID: "t4-fin-res", Seq: 26, Role: "user", Kind: proto.KindToolResult, ToolUseID: "fin-silent", Text: `{"visibility":"silent"}`},

		// Turn 5: promoted supervision round (notify_user + owner-answered mcp_persona_ask_user) -> included with decision mark
		{ID: "u5#0", Seq: 30, Role: "user", Kind: proto.KindText, Text: "supervise escalate", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{ID: "t5-notify-use", Seq: 31, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__notify_user", ToolUseID: "not-1"},
		{ID: "t5-notify-res", Seq: 32, Role: "user", Kind: proto.KindToolResult, ToolUseID: "not-1", Text: `{"ok":true}`},
		{ID: "t5-ask-use", Seq: 33, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp_persona_ask_user", ToolUseID: "ask-owner"},
		{ID: "t5-ask-res", Seq: 34, Role: "user", Kind: proto.KindToolResult, ToolUseID: "ask-owner", Text: "The user answered: proceed"},

		// Turn 6: supervision round promoted via task_review verdict=needs_user + starred ordinary assistant item
		{ID: "u6#0", Seq: 38, Role: "user", Kind: proto.KindText, Text: "supervise review", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{ID: "t6-rev-use", Seq: 39, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__task_review", ToolUseID: "rev-user", ToolInput: json.RawMessage(`{"verdict":"needs_user","user_check":true}`)},
		{ID: "t6-rev-res", Seq: 40, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rev-user", Text: `{"ok":true}`},
		{ID: "a6-star#0", Seq: 41, Role: "assistant", Kind: proto.KindText, Text: "Important finding to star."},

		// Turn 7: human user block with Fold.SupervisionUser=true (must stay human, not ignored!) + dismissed ExitPlanMode + starred Bash result
		{ID: "u7#0", Seq: 45, Role: "user", Kind: proto.KindText, Text: "plan deployment", Fold: &proto.Fold{SupervisionUser: true}},
		{ID: "t7-plan-use", Seq: 46, Role: "assistant", Kind: proto.KindToolUse, ToolName: "ExitPlanMode", ToolUseID: "plan-dismissed"},
		{ID: "t7-plan-res", Seq: 47, Role: "user", Kind: proto.KindToolResult, ToolUseID: "plan-dismissed", Text: `{"dismiss":true,"reason":"cancelled"}`},
		{ID: "t7-bash-use", Seq: 48, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "bash-straddle"},
		{ID: "t7-bash-res", Seq: 49, Role: "user", Kind: proto.KindToolResult, ToolUseID: "bash-straddle", Text: heavyText},

		// Turn 8: supervision_user round promoted via non-user injected supervise+user
		{ID: "u8#0", Seq: 52, Role: "user", Kind: proto.KindText, Text: "auto round", SupervisionUser: true},
		{ID: "a8-prom#0", Seq: 53, Role: "assistant", Kind: proto.KindText, Text: "note", Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "supervise", Level: "user"}},
		{ID: "t8-orphan-res", Seq: 54, Role: "user", Kind: proto.KindToolResult, ToolUseID: "never-existed", Text: heavyText},
		{ID: "t8-orphan-star", Seq: 55, Role: "user", Kind: proto.KindToolResult, ToolUseID: "never-existed-2", Text: heavyText},

		// Turn 9: runtime carries explicit ClientMsgID (without Source); read-only echo lookup attaches SourceSupervision
		{ID: "u9#0", Seq: 60, TS: t0.Add(time.Second), Role: "user", Kind: proto.KindText, Text: "supervision echoed prompt", ClientMsgID: "cmsg-sup-9"},
		{ID: "a9#0", Seq: 61, Role: "assistant", Kind: proto.KindText, Text: "echo reply"},

		// Turn 10: human image turn + stray item at seq >= before_seq when before_seq=68
		{ID: "u10#0", Seq: 65, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}},
		{ID: "a10#0", Seq: 66, Role: "assistant", Kind: proto.KindText, Text: "saw screenshot"},
		{ID: "u11-late#0", Seq: 68, Role: "user", Kind: proto.KindText, Text: "after before_seq cutoff"},
	}
	pendingIDs = []string{"pend-1"}
	starredIDs = []string{"a6-star#0", "t7-bash-res", "t8-orphan-star"}
	return items, pendingIDs, starredIDs
}

// buildCompactNavEvents simulates what a compact_events-capable companion emits: all user blocks,
// wake/supervision markers, starred items, pending/decision/supervision tool_uses and their results.
func buildCompactNavEvents(items []proto.Item, pendingIDs, starredIDs []string) []proto.Item {
	pending := map[string]bool{}
	for _, id := range pendingIDs {
		pending[id] = true
	}
	starred := map[string]bool{}
	for _, id := range starredIDs {
		starred[id] = true
	}
	relevantUse := map[string]bool{}
	for _, it := range items {
		if it.Kind != proto.KindToolUse || it.ToolUseID == "" {
			continue
		}
		if it.ToolName == "AskUserQuestion" || it.ToolName == "ExitPlanMode" || transcript.ToolUseMayAffectSupervision(it) {
			relevantUse[it.ToolUseID] = true
		}
	}
	var out []proto.Item
	for _, it := range items {
		isUser := it.Role == "user" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) && it.ToolUseID == ""
		if isUser || it.Wake || it.SupervisionUser || (it.Fold != nil && it.Fold.SupervisionUser) ||
			(it.Injected != nil && it.Injected.State == "supervise" && it.Injected.Level == "user") ||
			starred[it.ID] ||
			(it.Kind == proto.KindToolUse && (relevantUse[it.ToolUseID] || pending[it.ToolUseID])) ||
			(it.Kind == proto.KindToolResult && relevantUse[it.ToolUseID]) {
			out = append(out, it)
		}
	}
	return out
}

func TestRuntimeUserInputsCompactEventsSingleRPCMatchesFullScan(t *testing.T) {
	t0 := time.Now().Truncate(time.Second)
	fullItems, pendingIDs, starredIDs := buildHighlightFixture(t0)

	const sid = "agy-compact-test"
	setupEcho := func(n *Node) {
		n.echoes.Expect(transcriptindex.EchoRecord{
			SessionID:   sid,
			ClientMsgID: "cmsg-sup-9",
			Source:      &proto.MessageSource{Kind: proto.SourceSupervision},
			Text:        "supervision echoed prompt",
			SentAt:      t0.Add(time.Second),
			AfterSeq:    55,
			In:          transcriptindex.EchoInRuntime,
		})
	}

	// Ground truth: legacy multi-page full scan (page size 7 -> 6 pages).
	legacyNode := &Node{}
	setupEcho(legacyNode)
	var legacyCalls int
	legacyIndex, err := legacyNode.runtimeUserInputsWithHighlights(t.Context(), sid, 68, true, pendingIDs, starredIDs, func(rawParams any) (json.RawMessage, error) {
		legacyCalls++
		p := rawParams.(map[string]any)
		before, _ := p["before_seq"].(int)
		var eligible []proto.Item
		for _, it := range fullItems {
			if before <= 0 || it.Seq < before {
				eligible = append(eligible, it)
			}
		}
		const pageSize = 7
		start := max(0, len(eligible)-pageSize)
		return json.Marshal(map[string]any{
			"items":    eligible[start:],
			"has_more": start > 0,
			"history":  "hist-v1",
		})
	})
	if err != nil {
		t.Fatalf("legacy multi-page scan failed: %v", err)
	}
	if legacyCalls < 4 {
		t.Fatalf("expected multi-page legacy scan, got %d calls", legacyCalls)
	}

	compactEvents := buildCompactNavEvents(fullItems, pendingIDs, starredIDs)

	compactNode := &Node{}

	setupEcho(compactNode)
	var compactCalls int
	var gotParams map[string]any
	compactIndex, err := compactNode.runtimeUserInputsWithHighlights(t.Context(), sid, 68, true, pendingIDs, starredIDs, func(rawParams any) (json.RawMessage, error) {
		compactCalls++
		gotParams = rawParams.(map[string]any)
		return json.Marshal(map[string]any{
			"items":               compactEvents,
			"has_more":            false,
			"history":             "hist-v1",
			"user_inputs_compact": true,
		})
	})
	if err != nil {
		t.Fatalf("compact scan failed: %v", err)
	}
	if compactCalls != 1 {
		t.Fatalf("compact_events companion took %d RPCs, want 1", compactCalls)
	}
	if gotParams["session_id"] != sid || gotParams["limit"] != 500 || gotParams["lazy_images"] != true ||
		gotParams["before_seq"] != 68 || gotParams["user_inputs"] != true || gotParams["compact_events"] != true ||
		gotParams["meta_only"] != true || gotParams["highlights"] != true {
		t.Fatalf("unexpected first-page compact wire params: %#v", gotParams)
	}
	if !reflect.DeepEqual(gotParams["pending_tool_use_ids"], pendingIDs) || !reflect.DeepEqual(gotParams["starred_item_ids"], starredIDs) {
		t.Fatalf("missing highlight ID sets in wire params: %#v", gotParams)
	}

	if !reflect.DeepEqual(compactIndex, legacyIndex) {
		t.Fatalf("compact index != legacy index:\ncompact: %+v\nlegacy:  %+v", compactIndex, legacyIndex)
	}
	for _, pos := range compactIndex.Inputs {
		if pos.ID == "u9#0" {
			t.Fatalf("echo-tagged supervision turn u9#0 should have been classified as supervision (excluded with no marks): %+v", compactIndex.Inputs)
		}
		if pos.ID == "u11-late#0" {
			t.Fatalf("item at before_seq cutoff leaked into compact index: %+v", compactIndex.Inputs)
		}
		if pos.ID == "u4#0" {
			t.Fatalf("silent supervision turn u4#0 must stay excluded: %+v", compactIndex.Inputs)
		}
	}

	// Verify meta_only=true, highlights=false also works in 1 RPC and omits pending/starred keys.
	var metaCalls int
	var metaParams map[string]any
	metaNode := &Node{}
	metaIdx, err := metaNode.runtimeUserInputs(t.Context(), sid, 68, true, func(rawParams any) (json.RawMessage, error) {
		metaCalls++
		metaParams = rawParams.(map[string]any)
		return json.Marshal(map[string]any{
			"items":               compactEvents,
			"has_more":            false,
			"history":             "hist-v1",
			"user_inputs_compact": true,
		})
	})
	if err != nil || metaCalls != 1 {
		t.Fatalf("meta_only compact call failed: calls=%d err=%v", metaCalls, err)
	}
	if metaParams["compact_events"] != true || metaParams["meta_only"] != true || metaParams["highlights"] != false {
		t.Fatalf("unexpected meta_only wire params: %#v", metaParams)
	}
	if _, has := metaParams["pending_tool_use_ids"]; has {
		t.Fatalf("pending_tool_use_ids must be omitted when highlights=false: %#v", metaParams)
	}
	if metaIdx.Total == 0 {
		t.Fatalf("expected non-empty meta_only index: %+v", metaIdx)
	}
}

// Regression test for P1-2: compact_events responses omit CompactNotice and may omit TS/FullSize,
// so compact reads MUST stay strictly read-only on n.echoes — never fuzzy-matching historical
// duplicate-text turns on unwatched (AfterSeq==0) sessions, never mutating r.Line/r.Scanned, and
// still applying Source via exact ClientMsgID or already-matched echo lines.
func TestRuntimeUserInputsCompactReadOnlyEchoNeverCorruptsUnwatchedHistory(t *testing.T) {
	const sid = "agy-unwatched-echo"
	n := &Node{}
	now := time.Now()

	// Unwatched session (AfterSeq == 0): pending duplicate-text supervision send + pending /compact send.
	n.echoes.Expect(transcriptindex.EchoRecord{
		SessionID:   sid,
		ClientMsgID: "m-new",
		Source:      &proto.MessageSource{Kind: proto.SourceSupervision},
		Text:        "continue",
		SentAt:      now,
		AfterSeq:    0,
		In:          transcriptindex.EchoInRuntime,
	})
	n.echoes.Expect(transcriptindex.EchoRecord{
		SessionID:   sid,
		ClientMsgID: "m-compact",
		Text:        "/compact",
		SentAt:      now,
		AfterSeq:    0,
		In:          transcriptindex.EchoInRuntime,
	})
	// Also seed an already-bound echo line from earlier normal paging.
	n.echoes.Expect(transcriptindex.EchoRecord{
		SessionID:   sid,
		ClientMsgID: "m-bound",
		Source:      &proto.MessageSource{Kind: proto.SourceSupervision},
		Text:        "prior auto",
		SentAt:      now.Add(-time.Minute),
		AfterSeq:    0,
		Line:        "u-bound",
		In:          transcriptindex.EchoInRuntime,
	})

	// Compact response has:
	// - old human "continue" at seq=3 with zero TS and no ClientMsgID (MUST stay human, MUST NOT be bound!)
	// - previously bound line "u-bound#0" at seq=10 (MUST still get SourceSupervision via read-only tag)
	// - explicit ClientMsgID="m-new" at seq=20 without Source (MUST get SourceSupervision via exact ClientMsgID lookup)
	compactItems := []proto.Item{
		{ID: "u-old#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "continue"},
		{ID: "u-bound#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "prior auto"},
		{ID: "u-new#0", Seq: 20, Role: "user", Kind: proto.KindText, Text: "continue", ClientMsgID: "m-new"},
	}

	idx, err := n.runtimeUserInputsWithHighlights(t.Context(), sid, 0, true, nil, nil, func(any) (json.RawMessage, error) {
		return json.Marshal(map[string]any{
			"items":               compactItems,
			"has_more":            false,
			"history":             "h-ro",
			"user_inputs_compact": true,
		})
	})
	if err != nil {
		t.Fatalf("compact read failed: %v", err)
	}

	// Only u-old#0 (seq=3) should appear as a genuine human turn; u-bound#0 and u-new#0 are
	// classified as unmarked supervision rounds (excluded), proving exact read-only tagging worked.
	want := []proto.UserInputPosition{{ID: "u-old#0", Seq: 3}}
	if idx.Total != 1 || !reflect.DeepEqual(idx.Inputs, want) {
		t.Fatalf("compact read misclassified turns: got %+v, want %+v", idx.Inputs, want)
	}

	// Verify echo state was NOT mutated: m-new and m-compact must remain unbound with Scanned == 0.
	recNew, ok := n.echoes.Record(sid, "m-new")
	if !ok || recNew.Line != "" || recNew.Scanned != 0 {
		t.Fatalf("compact read mutated m-new echo state: Line=%q Scanned=%d", recNew.Line, recNew.Scanned)
	}
	recCompact, ok := n.echoes.Record(sid, "m-compact")
	if !ok || recCompact.Line != "" || recCompact.Scanned != 0 {
		t.Fatalf("compact read advanced /compact echo Scanned=%d Line=%q", recCompact.Scanned, recCompact.Line)
	}
}

func TestRuntimeUserInputsLegacyFallbackStreamingHighlightsEquivalence(t *testing.T) {
	t0 := time.Now().Truncate(time.Second)
	fullItems, pendingIDs, starredIDs := buildHighlightFixture(t0)
	windowItems := fullItems[:len(fullItems)-1]

	// Force tiny pages (5 items) so tool_use/tool_result pairs straddle page boundaries.
	const pageSize = 5
	var observedParams []map[string]any
	n := &Node{}
	gotIndex, err := n.runtimeUserInputsWithHighlights(t.Context(), "legacy-rt", 68, true, pendingIDs, starredIDs, func(rawParams any) (json.RawMessage, error) {
		p := rawParams.(map[string]any)
		cp := make(map[string]any, len(p))
		for k, v := range p {
			cp[k] = v
		}
		observedParams = append(observedParams, cp)

		before, _ := p["before_seq"].(int)
		var eligible []proto.Item
		for _, it := range fullItems {
			if before <= 0 || it.Seq < before {
				eligible = append(eligible, it)
			}
		}
		start := max(0, len(eligible)-pageSize)
		return json.Marshal(map[string]any{
			"items":    eligible[start:],
			"has_more": start > 0,
			"history":  "legacy-h1",
		})
	})
	if err != nil {
		t.Fatalf("legacy fallback scan failed: %v", err)
	}

	wantPages := (len(windowItems) + pageSize - 1) / pageSize
	if len(observedParams) != wantPages {
		t.Fatalf("legacy fallback made %d RPCs, want %d (zero wasted probe)", len(observedParams), wantPages)
	}
	if observedParams[0]["compact_events"] != true || observedParams[0]["user_inputs"] != true {
		t.Fatalf("first page must advertise compact_events/user_inputs: %#v", observedParams[0])
	}
	for i := 1; i < len(observedParams); i++ {
		for _, forbidden := range []string{"compact_events", "user_inputs", "meta_only", "highlights", "pending_tool_use_ids", "starred_item_ids"} {
			if _, present := observedParams[i][forbidden]; present {
				t.Fatalf("page %d must not send %q on legacy fallback: %#v", i+1, forbidden, observedParams[i])
			}
		}
	}

	wantPositions := transcript.UserInputPositionsWithHighlights(windowItems, true, pendingIDs, starredIDs)
	wantIndex := proto.UserInputIndex{Total: len(wantPositions), Inputs: wantPositions, History: "legacy-h1"}
	if !reflect.DeepEqual(gotIndex, wantIndex) {
		t.Fatalf("streaming legacy fallback != unfiltered full scan:\ngot:  %+v\nwant: %+v", gotIndex, wantIndex)
	}
}

func TestRuntimeUserInputsSingleflightCoalescesIsolatesCancelAndInvalidates(t *testing.T) {
	t.Run("coalesce_caller_cancel_isolation_and_clone", func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{}, 4)
		release := make(chan struct{})
		rtCtxCanceled := make(chan struct{}, 1)

		h := newPipeRuntimeConn(t, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			if method != "session.items" {
				return nil, errors.New("unexpected method: " + method)
			}
			calls.Add(1)
			started <- struct{}{}
			select {
			case <-release:
				return map[string]any{
					"items": []proto.Item{
						{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"},
						{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "world"},
					},
					"has_more":            false,
					"history":             "sf-h1",
					"user_inputs_compact": true,
				}, nil
			case <-ctx.Done():
				rtCtxCanceled <- struct{}{}
				return nil, ctx.Err()
			}
		})

		n := &Node{}

		pA := json.RawMessage(`{"session_id":"agy-sf-1","user_inputs":true,"meta_only":true,"highlights":true,"starred_item_ids":["a1#0","x"],"pending_tool_use_ids":["p1","p2"]}`)
		pB := json.RawMessage(`{"session_id":"agy-sf-1","user_inputs":true,"meta_only":true,"highlights":true,"starred_item_ids":["x","a1#0",""],"pending_tool_use_ids":["p2","p1"]}`)
		pC := json.RawMessage(`{"session_id":"agy-sf-1","user_inputs":true,"meta_only":true,"highlights":true,"starred_item_ids":["a1#0","x"],"pending_tool_use_ids":["p1","p2","p1"]}`)

		type result struct {
			idx proto.UserInputIndex
			err error
		}
		callOne := func(ctx context.Context, raw json.RawMessage, ch chan<- result) {
			res, err, handled := n.runtimeHandle(ctx, h, "session.items", raw)
			if !handled {
				ch <- result{err: errors.New("not handled")}
				return
			}
			idx, _ := res.(proto.UserInputIndex)
			ch <- result{idx: idx, err: err}
		}

		ctxA, cancelA := context.WithCancel(context.Background())
		defer cancelA()
		resA := make(chan result, 1)
		resB := make(chan result, 1)
		resC := make(chan result, 1)

		go callOne(ctxA, pA, resA)
		<-started
		go callOne(context.Background(), pB, resB)
		go callOne(context.Background(), pC, resC)

		key := runtimeUserInputsFlightKey{
			conn:       h,
			sessionID:  "agy-sf-1",
			metaOnly:   true,
			highlights: true,
			pendingKey: transcriptindex.CanonicalIDSetKey([]string{"p1", "p2"}),
			starredKey: transcriptindex.CanonicalIDSetKey([]string{"a1#0", "x"}),
		}
		for n.runtimeUserInputsFlights.fg.Waiters(key) != 3 {
			runtime.Gosched()
		}

		cancelA()
		gotA := <-resA
		if !errors.Is(gotA.err, context.Canceled) {
			t.Fatalf("caller A err = %v, want context.Canceled", gotA.err)
		}
		select {
		case <-rtCtxCanceled:
			t.Fatal("underlying runtime RPC was canceled while peers B and C were waiting")
		default:
		}

		close(release)
		gotB := <-resB
		gotC := <-resC
		if gotB.err != nil || gotC.err != nil {
			t.Fatalf("peer errors: B=%v C=%v", gotB.err, gotC.err)
		}
		if calls.Load() != 1 {
			t.Fatalf("runtime RPC count = %d, want 1", calls.Load())
		}
		if !reflect.DeepEqual(gotB.idx, gotC.idx) || gotB.idx.Total != 1 || len(gotB.idx.Inputs[0].Marks) != 1 || gotB.idx.Inputs[0].Marks[0] != proto.MarkStarred {
			t.Fatalf("unexpected coalesced index: B=%+v C=%+v", gotB.idx, gotC.idx)
		}

		gotB.idx.Inputs[0].Marks[0] = "mutated"
		if gotC.idx.Inputs[0].Marks[0] != proto.MarkStarred {
			t.Fatal("mutating caller B's index mutated caller C's copy")
		}

		resAfter, errAfter, handled := n.runtimeHandle(context.Background(), h, "session.items", pA)
		if !handled || errAfter != nil || resAfter.(proto.UserInputIndex).Total != 1 {
			t.Fatalf("post-flight call failed: handled=%v err=%v res=%+v", handled, errAfter, resAfter)
		}
		if calls.Load() != 2 {
			t.Fatalf("post-flight RPC count = %d, want 2", calls.Load())
		}
	})

	t.Run("all_waiters_cancel_aborts_flight_watch_and_send_invalidate", func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{}, 2)
		flightCanceled := make(chan struct{}, 1)

		n := &Node{runtimes: newRuntimeRegistry()}

		h := n.runtimes.add(nil)
		h.ready = true
		h.acceptHello(runtimeHello{Runtime: "agy"})
		n.runtimes.claim(h, "agy-sf-2")
		if !n.runtimes.owns(h, "agy-sf-2") {
			t.Fatal("test setup: runtime registry must own agy-sf-2")
		}

		key := runtimeUserInputsFlightKey{
			conn:       h,
			sessionID:  "agy-sf-2",
			metaOnly:   true,
			highlights: true,
		}
		runBlocked := func(ctx context.Context) (proto.UserInputIndex, error) {
			calls.Add(1)
			started <- struct{}{}
			<-ctx.Done()
			flightCanceled <- struct{}{}
			return proto.UserInputIndex{}, ctx.Err()
		}

		ctx1, cancel1 := context.WithCancel(context.Background())
		ctx2, cancel2 := context.WithCancel(context.Background())
		err1 := make(chan error, 1)
		err2 := make(chan error, 1)

		go func() { _, err := n.runtimeUserInputsFlights.do(ctx1, key, runBlocked); err1 <- err }()
		<-started
		go func() { _, err := n.runtimeUserInputsFlights.do(ctx2, key, runBlocked); err2 <- err }()

		for n.runtimeUserInputsFlights.fg.Waiters(key) != 2 {
			runtime.Gosched()
		}

		cancel1()
		if err := <-err1; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter 1 err = %v", err)
		}
		select {
		case <-flightCanceled:
			t.Fatal("flight canceled while waiter 2 still active")
		default:
		}

		cancel2()
		if err := <-err2; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter 2 err = %v", err)
		}
		<-flightCanceled
		if calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", calls.Load())
		}

		// Live watch push (session.items event) invalidates in-flight nav read so post-push reads start fresh.
		started1 := make(chan struct{}, 1)
		release1 := make(chan struct{})
		started2 := make(chan struct{}, 1)
		release2 := make(chan struct{})
		var gen atomic.Int32

		runBarrier := func(ctx context.Context) (proto.UserInputIndex, error) {
			g := gen.Add(1)
			if g == 1 {
				started1 <- struct{}{}
				<-release1
				return proto.UserInputIndex{History: "gen-1"}, nil
			}
			started2 <- struct{}{}
			<-release2
			return proto.UserInputIndex{History: "gen-2"}, nil
		}

		var wg sync.WaitGroup
		out1 := make(chan proto.UserInputIndex, 1)
		out2 := make(chan proto.UserInputIndex, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			idx, err := n.runtimeUserInputsFlights.do(context.Background(), key, runBarrier)
			if err != nil {
				t.Errorf("read 1 err: %v", err)
			}
			out1 <- idx
		}()
		<-started1

		n.runtimeEvent(h, "session.items", json.RawMessage(`{"session_id":"agy-sf-2","items":[{"id":"u2","seq":2}],"history":"gen-2"}`))

		wg.Add(1)
		go func() {
			defer wg.Done()
			idx, err := n.runtimeUserInputsFlights.do(context.Background(), key, runBarrier)
			if err != nil {
				t.Errorf("read 2 err: %v", err)
			}
			out2 <- idx
		}()
		<-started2

		close(release1)
		close(release2)
		wg.Wait()

		if got := (<-out1).History; got != "gen-1" {
			t.Fatalf("pre-push reader got history %q, want gen-1", got)
		}
		if got := (<-out2).History; got != "gen-2" {
			t.Fatalf("post-push reader got history %q, want gen-2", got)
		}

		// session.send and session.interrupt invalidate in-flight user_inputs flights too.
		sendStarted, sendRelease := make(chan struct{}, 1), make(chan struct{})
		var sendReadCalls atomic.Int32
		hSend := newPipeRuntimeConn(t, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			if method == "session.send" || method == "session.interrupt" {
				return map[string]any{"ok": true}, nil
			}
			if sendReadCalls.Add(1) == 1 {
				sendStarted <- struct{}{}
				<-sendRelease
				return map[string]any{"items": []proto.Item{}, "has_more": false, "history": "pre-send", "user_inputs_compact": true}, nil
			}
			return map[string]any{"items": []proto.Item{{ID: "u-new#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "after send"}}, "has_more": false, "history": "post-send", "user_inputs_compact": true}, nil
		})
		hSend.hello.Caps.Send, hSend.hello.Caps.Interrupt = true, true
		nSend := &Node{runtimes: newRuntimeRegistry(), state: newState()}
		if _, _, err := nSend.runtimes.registerHello(hSend, hSend.hello, nil, nil); err != nil {
			t.Fatal(err)
		}
		navParams := json.RawMessage(`{"session_id":"agy-sf-send","user_inputs":true,"meta_only":true,"highlights":true}`)

		preOut := make(chan proto.UserInputIndex, 1)
		go func() {
			res, err, _ := nSend.runtimeHandle(context.Background(), hSend, "session.items", navParams)
			if err != nil {
				t.Errorf("pre-send nav err: %v", err)
			}
			idx, _ := res.(proto.UserInputIndex)
			preOut <- idx
		}()
		<-sendStarted

		if _, err, handled := nSend.runtimeHandle(context.Background(), hSend, "session.send", json.RawMessage(`{"session_id":"agy-sf-send","text":"hello"}`)); !handled || err != nil {
			t.Fatalf("session.send failed: handled=%v err=%v", handled, err)
		}
		postRes, postErr, handled := nSend.runtimeHandle(context.Background(), hSend, "session.items", navParams)
		if !handled || postErr != nil {
			t.Fatalf("post-send nav read failed: handled=%v err=%v", handled, postErr)
		}
		if got := postRes.(proto.UserInputIndex); got.History != "post-send" || got.Total != 1 {
			t.Fatalf("post-send nav read coalesced with stale flight: %+v", got)
		}
		close(sendRelease)
		if got := <-preOut; got.History != "pre-send" {
			t.Fatalf("pre-send nav read got %+v, want pre-send", got)
		}
	})
}
