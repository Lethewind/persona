package transcript

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLatestTurnOriginLongSingleTurnAndColdPrefix(t *testing.T) {
	defer func(w int64) { windowBytes = w }(windowBytes)

	var lines strings.Builder
	appendLine := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(b)
		lines.WriteByte('\n')
	}

	// Earlier completed turn.
	appendLine(map[string]any{"type": "user", "uuid": "u-old", "message": map[string]any{"role": "user", "content": "Earlier question"}})
	appendLine(map[string]any{"type": "assistant", "uuid": "a-old", "parentUuid": "u-old", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "Earlier answer"}}}})

	// Long active owner turn: >2,100 items across multiple compactions and a queued owner interjection.
	appendLine(map[string]any{"type": "user", "uuid": "u-long", "parentUuid": "a-old", "message": map[string]any{"role": "user", "content": "Ship all completed PRs quickly"}})
	parent := "u-long"
	for i := 0; i < 1100; i++ {
		if i == 300 || i == 700 {
			cid := fmt.Sprintf("compact-%d", i)
			sid := fmt.Sprintf("summary-%d", i)
			appendLine(map[string]any{"type": "system", "uuid": cid, "parentUuid": parent, "subtype": "compact_boundary", "compactMetadata": map[string]any{"trigger": "auto", "preTokens": 180000}})
			appendLine(map[string]any{"type": "user", "uuid": sid, "parentUuid": cid, "isCompactSummary": true, "message": map[string]any{"role": "user", "content": "Compacted context summary"}})
			parent = sid
		}
		if i == 500 {
			qid := "q-owner-1"
			appendLine(map[string]any{
				"type":       "attachment",
				"uuid":       qid,
				"parentUuid": parent,
				"attachment": map[string]any{
					"type":        "queued_command",
					"commandMode": "prompt",
					"origin":      map[string]any{"kind": "human"},
					"prompt":      "Also check CI status",
				},
			})
			parent = qid
		}
		aid := fmt.Sprintf("a-%d", i)
		tid := fmt.Sprintf("t-%d", i)
		callID := fmt.Sprintf("toolu_%d", i)
		appendLine(map[string]any{
			"type": "assistant", "uuid": aid, "parentUuid": parent,
			"message": map[string]any{"role": "assistant", "content": []map[string]any{
				{"type": "tool_use", "id": callID, "name": "Bash", "input": map[string]any{"command": fmt.Sprintf("echo step-%d", i)}},
			}},
		})
		appendLine(map[string]any{
			"type": "user", "uuid": tid, "parentUuid": aid,
			"message": map[string]any{"role": "user", "content": []map[string]any{
				{"type": "tool_result", "tool_use_id": callID, "content": "ok"},
			}},
		})
		parent = tid
	}

	raw := []byte(lines.String())
	for _, tc := range []struct {
		name   string
		window int64
	}{
		{"in_memory_full", 1 << 26},
		{"cold_windowed_prefix", int64(len(raw) / 5)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			windowBytes = tc.window
			path := filepath.Join(t.TempDir(), "long.jsonl")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			f := NewFile(path)
			if _, err := f.Refresh(); err != nil {
				t.Fatal(err)
			}
			// PageTurns with 2,000-item cap drops the opening user message outside the page.
			page, more, _ := f.PageTurns(0, 1, 2000)
			if len(page) != 2000 || !more {
				t.Fatalf("PageTurns = len %d more=%v, want capped 2000 with more=true", len(page), more)
			}
			if page[0].Role == "user" && page[0].Kind == proto.KindText && strings.Contains(page[0].Text, "Ship all completed PRs") {
				t.Fatalf("expected opening user prompt to be outside the 2000-item page window")
			}

			origin := f.LatestTurnOrigin()
			if origin == nil || !origin.Complete || origin.Opening == nil {
				t.Fatalf("LatestTurnOrigin = %+v, want Complete with Opening", origin)
			}
			if origin.Opening.Text != "Ship all completed PRs quickly" {
				t.Fatalf("Opening.Text = %q, want owner prompt", origin.Opening.Text)
			}
			if len(origin.UserItems) != 2 {
				t.Fatalf("len(UserItems) = %d (%+v), want 2 (opener + queued owner prompt)", len(origin.UserItems), origin.UserItems)
			}
			if origin.UserItems[0].Text != "Ship all completed PRs quickly" || origin.UserItems[0].Queued {
				t.Fatalf("UserItems[0] = %+v, want unqueued opener", origin.UserItems[0])
			}
			if origin.UserItems[1].Text != "Also check CI status" || !origin.UserItems[1].Queued {
				t.Fatalf("UserItems[1] = %+v, want queued owner interjection", origin.UserItems[1])
			}
		})
	}
}

func TestLatestTurnOriginCapturesMidTurnNonOwnerAndPatrol(t *testing.T) {
	patrolText := prompts.MessageSourceText("Run scheduled check", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Nightly"})

	t.Run("long_patrol_turn", func(t *testing.T) {
		items := make([]proto.Item, 0, 2100)
		items = append(items, proto.Item{ID: "p1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: patrolText})
		for i := 0; i < 2050; i++ {
			items = append(items, proto.Item{ID: fmt.Sprintf("a%d#0", i), Seq: i + 2, Role: "assistant", Kind: proto.KindText, Text: "step"})
		}
		origin := ExtractTurnOrigin(items, true)
		if origin == nil || !origin.Complete || origin.Opening == nil {
			t.Fatalf("origin = %+v, want complete patrol origin", origin)
		}
		if src := prompts.ItemSource(*origin.Opening); src == nil || src.Kind != proto.SourcePatrol {
			t.Fatalf("opening source = %+v, want patrol", src)
		}
	})

	t.Run("mid_turn_queued_peer_preserved_in_user_items", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Owner prompt", ClientMsgID: "c1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Working"},
			{ID: "peer#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Peer note", From: "other-agent", Queued: true},
		}
		origin := ExtractTurnOrigin(items, true)
		if origin == nil || !origin.Complete || len(origin.UserItems) != 2 {
			t.Fatalf("origin = %+v, want 2 user items (owner + peer)", origin)
		}
		if origin.UserItems[1].From != "other-agent" {
			t.Fatalf("UserItems[1] = %+v, want peer From", origin.UserItems[1])
		}
	})

	t.Run("mid_turn_non_user_wake_becomes_turn_opener", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Owner prompt"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Done"},
			{ID: "w1#0", Seq: 3, Role: "system", Kind: proto.KindNotice, Text: "/loop fired", Wake: true},
			{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Loop step"},
		}
		origin := ExtractTurnOrigin(items, true)
		if origin == nil || !origin.Complete || origin.Opening == nil || !origin.Opening.Wake {
			t.Fatalf("origin = %+v, want wake opener", origin)
		}
	})

	t.Run("missing_opener_fails_closed", func(t *testing.T) {
		items := []proto.Item{
			{ID: "a1#0", Seq: 50, Role: "assistant", Kind: proto.KindText, Text: "Working"},
			{ID: "t1#0", Seq: 51, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
		}
		origin := ExtractTurnOrigin(items, false)
		if origin == nil || origin.Complete {
			t.Fatalf("origin = %+v, want Complete=false", origin)
		}
	})

	t.Run("excessive_user_items_fails_closed", func(t *testing.T) {
		items := make([]proto.Item, 0, turnOriginMaxUserItems+5)
		items = append(items, proto.Item{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Open"})
		for i := 1; i <= turnOriginMaxUserItems+2; i++ {
			items = append(items, proto.Item{ID: fmt.Sprintf("q%d#0", i), Seq: i + 1, Role: "user", Kind: proto.KindText, Text: "queued", Queued: true})
		}
		origin := ExtractTurnOrigin(items, true)
		if origin == nil || origin.Complete {
			t.Fatalf("origin = %+v, want Complete=false when user items exceed cap", origin)
		}
	})

	t.Run("mid_turn_non_user_task_notice_preserved_in_user_items", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Owner prompt", ClientMsgID: "c1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Working"},
			{ID: "sub#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_1", Text: "sync subagent", Task: &proto.TaskNote{Kind: "agent", ToolUseID: "toolu_1", Status: "completed", SyncResult: true}},
			{ID: "k1#0", Seq: 4, Role: "system", Kind: proto.KindNotice, Text: "Background shell finished", Task: &proto.TaskNote{Kind: "shell", Status: "completed"}},
		}
		origin := ExtractTurnOrigin(items, true)
		if origin == nil || !origin.Complete || !origin.AllRoleProvenance || len(origin.UserItems) != 2 {
			t.Fatalf("origin = %+v, want complete AllRoleProvenance with 2 user items (owner + non-user task notice)", origin)
		}
		if origin.UserItems[1].Task == nil || origin.UserItems[1].Role != "system" {
			t.Fatalf("UserItems[1] = %+v, want system Task notice", origin.UserItems[1])
		}
	})

	t.Run("queued_background_subagent_tool_result_preserved_in_user_items", func(t *testing.T) {
		var meta Meta
		for i, line := range subagentLaunch() {
			ParseLine(i+1, []byte(line), &meta)
		}
		peer := ParseLine(4, []byte(subagentPeerLine("queued-bg", "agent-review", "Background findings.", true, true)), &meta)
		if len(peer) != 1 || peer[0].Wake || peer[0].Task == nil || peer[0].Task.SyncResult {
			t.Fatalf("queued peer = %+v, want non-wake tool_result with SyncResult=false", peer)
		}
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Owner prompt", ClientMsgID: "c1"},
			peer[0],
		}
		origin := ExtractTurnOrigin(items, true)
		if origin == nil || !origin.Complete || !origin.AllRoleProvenance || len(origin.UserItems) != 2 {
			t.Fatalf("origin = %+v, want queued background subagent tool_result preserved in UserItems", origin)
		}
	})

	t.Run("queued_wake_tool_result_preserved_in_user_items", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Owner prompt", ClientMsgID: "c1"},
			{ID: "w1#0", Seq: 2, Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_bg", Wake: true, Queued: true, Task: &proto.TaskNote{Kind: "agent", TaskID: "bg1"}, Text: "bg subagent wake"},
		}
		origin := ExtractTurnOrigin(items, true)
		if origin == nil || !origin.Complete || !origin.AllRoleProvenance || len(origin.UserItems) != 2 || !origin.UserItems[1].Wake {
			t.Fatalf("origin = %+v, want complete AllRoleProvenance preserving queued wake tool_result", origin)
		}
	})

	t.Run("coalesced_multipart_opening_entry_preserved", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Earlier"},
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Owner prompt", ClientMsgID: "c1"},
			{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
			{ID: "u1#2", Seq: 10, Role: "user", Kind: proto.KindText, Text: patrolText},
		}
		origin := ExtractTurnOrigin(items, false)
		if origin == nil || !origin.Complete || origin.Opening == nil || origin.Opening.ID != "u1#0" || len(origin.UserItems) != 2 {
			t.Fatalf("origin = %+v, want coalesced opening u1#0 with both user items", origin)
		}
	})
}
