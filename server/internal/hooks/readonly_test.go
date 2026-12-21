package hooks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

func TestReadonlyDecisionScriptedOLReadCorrection(t *testing.T) {
	turns := NewTurns(nil)
	in := hookwire.Input{SessionID: "sess-ol", ToolName: "Bash", ToolUseID: "u-ol"}
	verdict := readonlycmd.Verdict{Code: "deny_shell_syntax", Subject: "ol"}
	ctx := i18n.With(context.Background(), i18n.En)
	reply, blocked := turns.ReadonlyDecision(ctx, in, verdict, func(context.Context, string, json.RawMessage) {})
	if !blocked || reply == nil || reply.Decision.Decision != "deny" {
		t.Fatalf("reply = %+v, blocked = %v; want deny", reply, blocked)
	}
	if !strings.Contains(reply.Decision.Reason, "literal-path") || !strings.Contains(reply.Decision.Reason, "command substitution") {
		t.Fatalf("missing scripted-query correction: %q", reply.Decision.Reason)
	}
}

func TestReadonlyDecisionPowerShellCopyAndCrossBatchStop(t *testing.T) {
	turns := NewTurns(nil)
	dir := t.TempDir()
	transcript := filepath.Join(dir, "sess-1.jsonl")
	writeTranscript := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeTranscript(`{"type":"assistant","message":{"id":"msg-1","content":[{"type":"tool_use","id":"u1"},{"type":"tool_use","id":"u2"}]}}`)

	reported := make(chan json.RawMessage, 2)
	report := func(_ context.Context, _ string, args json.RawMessage) {
		reported <- args
	}
	verdict := readonlycmd.Verdict{Allowed: false, Code: "write_denied", Subject: "PowerShell"}

	ctx := i18n.With(context.Background(), i18n.En)
	// Two sibling PowerShell calls in one message: neither stops, both get PowerShell-specific guidance.
	for _, useID := range []string{"u1", "u2"} {
		in := hookwire.Input{SessionID: "sess-1", ToolName: "PowerShell", ToolUseID: hookwire.ToolUseID(useID), TranscriptPath: transcript}
		reply, blocked := turns.ReadonlyDecision(ctx, in, verdict, report)
		if !blocked || reply == nil {
			t.Fatalf("%s: expected blocked reply", useID)
		}
		if reply.Continue != nil {
			t.Fatalf("%s: same-batch sibling must not stop turn", useID)
		}
		if !strings.Contains(reply.Decision.Reason, "PowerShell is not available") {
			t.Fatalf("%s: expected PowerShell-specific copy, got %q", useID, reply.Decision.Reason)
		}
	}

	// Next assistant message retrying PowerShell does NOT kill the turn (Continue stays nil)
	// while still sending one advisory supervisor alert.
	writeTranscript(
		`{"type":"assistant","message":{"id":"msg-1","content":[{"type":"tool_use","id":"u1"},{"type":"tool_use","id":"u2"}]}}`,
		`{"type":"assistant","message":{"id":"msg-2","content":[{"type":"tool_use","id":"u3"}]}}`,
	)
	in := hookwire.Input{SessionID: "sess-1", ToolName: "PowerShell", ToolUseID: "u3", TranscriptPath: transcript}
	reply, blocked := turns.ReadonlyDecision(context.Background(), in, verdict, report)
	if !blocked || reply == nil || reply.Continue != nil {
		t.Fatalf("expected non-killing denial on cross-batch retry, got %+v", reply)
	}
	select {
	case raw := <-reported:
		var details assistantwire.ReadonlyStopDetails
		if err := json.Unmarshal(raw, &details); err != nil {
			t.Fatal(err)
		}
		if details.Tool != assistantwire.ReadonlyStopToolPowerShell || details.Reason != assistantwire.ReadonlyStopReasonWriteDenied {
			t.Fatalf("unexpected alert payload: %+v", details)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for supervisor alert")
	}

	// PostToolUseFailure resets the streak so a later refusal starts fresh.
	turns.Record(nodeclient.Request{}, hookwire.Input{SessionID: "sess-1", HookEventName: "PostToolUseFailure"}, time.Now())
	writeTranscript(
		`{"type":"assistant","message":{"id":"msg-2","content":[{"type":"tool_use","id":"u3"}]}}`,
		`{"type":"assistant","message":{"id":"msg-3","content":[{"type":"tool_use","id":"u4"}]}}`,
	)
	in4 := hookwire.Input{SessionID: "sess-1", ToolName: "PowerShell", ToolUseID: "u4", TranscriptPath: transcript}
	reply4, _ := turns.ReadonlyDecision(context.Background(), in4, verdict, report)
	if reply4.Continue != nil {
		t.Fatalf("refusal after PostToolUseFailure should not stop immediately: %+v", reply4)
	}
}
