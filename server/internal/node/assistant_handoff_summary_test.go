//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// mixedLanguageHandoffSummary is the shape that slipped between the two ceilings: more than 12,000 runes but
// still below the shared 24 KiB byte budget. Each repeated unit is 14 runes and 22 UTF-8 bytes.
func mixedLanguageHandoffSummary() string {
	return "<summary>\n## Decisions\n" +
		strings.Repeat("决定继续 decision ", 1050) + // i18n-ignore: multilingual UTF-8 budget fixture.
		"\n## Active Tasks\n- Keep the final section intact.\n" +
		"\n## Next Steps\n- UNIQUE_NODE_RUNE_GATE_TAIL\n</summary>"
}

func writeClaudeCompactTranscript(t *testing.T, id, summary string) string {
	t.Helper()
	line, err := json.Marshal(map[string]any{
		"type":             "user",
		"isCompactSummary": true,
		"message": map[string]any{
			"role":    "user",
			"content": summary,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), id+".jsonl")
	if err := os.WriteFile(path, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAssistantHandoffPreservesMixedLanguageSummaryAboveRuneGate(t *testing.T) {
	summary := mixedLanguageHandoffSummary()
	if runes := utf8.RuneCountInString(summary); runes <= 12000 {
		t.Fatalf("fixture must exceed the old 12,000-rune gate, got %d runes", runes)
	}
	if len(summary) >= textfmt.HandoffSummaryMaxBytes {
		t.Fatalf("fixture must stay below 24 KiB, got %d bytes", len(summary))
	}
	t.Logf("mixed-language summary: %d runes, %d bytes", utf8.RuneCountInString(summary), len(summary))

	const id = "11111111-2222-3333-4444-555555555555"
	path := writeClaudeCompactTranscript(t, id, summary)
	n := assistantNode(t)
	n.state.put(id, sessionState{IsMain: true})
	n.paths[id] = path
	n.pathsAt = map[string]time.Time{id: time.Now()}
	n.files[id] = transcript.NewFile(path)

	handoff, err := n.assistantHandoff(context.Background(), id, false)
	if err != nil {
		t.Fatal(err)
	}
	if handoff.Summary != summary {
		t.Fatalf("node transcript handoff changed the summary: got %d runes / %d bytes, want %d / %d",
			utf8.RuneCountInString(handoff.Summary), len(handoff.Summary), utf8.RuneCountInString(summary), len(summary))
	}
	if !strings.HasSuffix(handoff.Summary, "</summary>") || !strings.Contains(handoff.Summary, "UNIQUE_NODE_RUNE_GATE_TAIL") {
		t.Fatal("node handoff lost the closing summary tail")
	}

	launcher, model, bounded, _, partial := segmentrotate.BoundHandoff("claude", "test-model", handoff.Summary, nil, false)
	if partial {
		t.Fatal("a summary inside the 24 KiB ceiling must not be marked partial")
	}
	if bounded != summary {
		t.Fatalf("BoundHandoff changed the intact summary: got %d bytes, want %d", len(bounded), len(summary))
	}
	if !strings.HasSuffix(bounded, "</summary>") {
		t.Fatal("BoundHandoff lost the closing </summary> tag")
	}

	rendered := segmentrotate.RenderBoundedHandoff("en", launcher, model, bounded, nil, "", false, "continue")
	if !strings.Contains(rendered, summary) {
		t.Fatal("RenderBoundedHandoff did not carry the complete summary into the context block")
	}
	if strings.Contains(rendered, "Some history is unavailable.") {
		t.Fatal("rendered handoff marked an intact in-budget summary as partial")
	}
	if !strings.HasSuffix(rendered, "\ncontinue") {
		t.Fatal("rendered handoff altered the user's message")
	}
}

func TestAssistantHandoffReferenceOnly(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := assistantNode(t)
	path := writeClaudeCompactTranscript(t, id, "Not requested")
	n.state.put(id, sessionState{IsMain: true})
	n.paths[id] = path
	n.pathsAt = map[string]time.Time{id: time.Now()}
	check := func(want string) {
		t.Helper()
		raw, err := nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": id, "reference_only": true})
		if err != nil {
			t.Fatal(err)
		}
		var h Handoff
		if err := json.Unmarshal(raw, &h); err != nil || h.NativeSessionID != id || h.TranscriptPath != want || h.Summary != "" || len(h.Recent) != 0 {
			t.Fatalf("reference = %s, err = %v", raw, err)
		}
	}
	check(path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestAssistantHandoffCodexThread(t *testing.T) {
	n, _ := testNode(t)
	n.codices = newCodexRegistry()
	const thread = "11111111-2222-4333-8444-555555555555"
	home := t.TempDir()
	writeMetaRollout(t, home, thread, `{"id":"`+thread+`","cwd":"/work/app","source":"cli"}`, time.Now())
	path := rolloutPath(home, thread)
	id := n.registerCodex(home, thread, path)
	native, got := n.handoffReference(id)
	if id == thread || native != thread || path == "" || got != path {
		t.Fatalf("key %q resolved to (%q, %q), want (%q, %q)", id, native, got, thread, path)
	}
}
