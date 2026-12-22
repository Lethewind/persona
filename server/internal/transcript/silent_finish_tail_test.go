package transcript

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestFoldBackgroundFoldsSilentSupervisionTrailingGenerationError(t *testing.T) {
	base := time.Date(2026, 12, 21, 11, 20, 0, 0, time.UTC)
	items := []proto.Item{
		{
			ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: base,
			Source: &proto.MessageSource{Kind: proto.SourceSupervision},
			Text:   "<persona-supervision level=\"triage\" />\ncheck task",
		},
		{
			ID: "call1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(time.Second),
			ToolName:  "mcp__persona__supervision_finish",
			ToolUseID: "sf-1",
			ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Task is healthy."}`),
		},
		{
			ID: "res1", Seq: 3, Role: "user", Kind: proto.KindToolResult, TS: base.Add(2 * time.Second),
			ToolUseID: "sf-1",
			Text:      `{"level":"triage","summary":"Task is healthy.","visibility":"silent"}`,
		},
		{
			ID: "err1", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: base.Add(3 * time.Second),
			IsError: true,
			Text:    "API Error: response encountered a generation error",
		},
		{
			ID: "int1", Seq: 5, Role: "system", Kind: proto.KindNotice, TS: base.Add(4 * time.Second),
			Text: InterruptedNotice,
		},
	}

	if !CompletedSilentSupervisionRound(items) {
		t.Fatal("CompletedSilentSupervisionRound = false, want true")
	}

	folded := FoldBackground(items, BackgroundFoldOptions{})
	if len(folded) != 1 || folded[0].Kind != proto.KindFold {
		t.Fatalf("expected silent supervision round with trailing generation error to fold into 1 KindFold item, got %+v", folded)
	}
}

func TestFoldBackgroundKeepsInterruptBeforeSilentFinishOpen(t *testing.T) {
	base := time.Date(2026, 12, 21, 11, 20, 0, 0, time.UTC)
	items := []proto.Item{
		{
			ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: base,
			Source: &proto.MessageSource{Kind: proto.SourceSupervision},
			Text:   "<persona-supervision level=\"triage\" />\ncheck task",
		},
		{
			ID: "int0", Seq: 2, Role: "system", Kind: proto.KindNotice, TS: base.Add(time.Second),
			Text: InterruptedNotice,
		},
		{
			ID: "call1", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(2 * time.Second),
			ToolName:  "mcp__persona__supervision_finish",
			ToolUseID: "sf-1",
			ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Task is healthy."}`),
		},
		{
			ID: "res1", Seq: 4, Role: "user", Kind: proto.KindToolResult, TS: base.Add(3 * time.Second),
			ToolUseID: "sf-1",
			Text:      `{"level":"triage","summary":"Task is healthy.","visibility":"silent"}`,
		},
	}

	if CompletedSilentSupervisionRound(items) {
		t.Fatal("CompletedSilentSupervisionRound = true when InterruptedNotice preceded silent finish, want false")
	}
	folded := FoldBackground(items, BackgroundFoldOptions{})
	if len(folded) == 1 && folded[0].Kind == proto.KindFold {
		t.Fatalf("expected interrupt before silent finish to stay visible, got folded %+v", folded)
	}
}

func TestAssessTurnResumeTreatsSilentFinishPlusTrailingNoiseAsAnswered(t *testing.T) {
	base := time.Date(2026, 12, 21, 11, 20, 0, 0, time.UTC)
	relayID := "relay-0c311b816475ce7277945ad4"
	items := []proto.Item{
		{
			ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: base,
			Text: "<persona-context kind=\"message-source\" title=\"\">\n{\"kind\":\"supervision\",\"relay_id\":\"" + relayID + "\"}\n</persona-context>\ncheck task",
		},
		{
			ID: "call1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(time.Second),
			ToolName:  "mcp__persona__supervision_finish",
			ToolUseID: "sf-1",
			ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Done."}`),
		},
		{
			ID: "res1", Seq: 3, Role: "user", Kind: proto.KindToolResult, TS: base.Add(2 * time.Second),
			ToolUseID: "sf-1",
			Text:      `{"level":"triage","summary":"Done.","visibility":"silent"}`,
		},
		{
			ID: "err1", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: base.Add(3 * time.Second),
			IsError: true,
			Text:    "API Error: response encountered a generation error",
		},
		{
			ID: "int1", Seq: 5, Role: "system", Kind: proto.KindNotice, TS: base.Add(4 * time.Second),
			Text: InterruptedNotice,
		},
	}

	_, reason := AssessTurnResume(items, false, SystemTurnClientIDPrefix+relayID)
	if reason != TurnResumeAlreadyAnswered {
		t.Fatalf("AssessTurnResume reason = %q, want %q", reason, TurnResumeAlreadyAnswered)
	}
}
