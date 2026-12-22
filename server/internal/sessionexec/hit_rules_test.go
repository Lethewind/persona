package sessionexec

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestSearchItemsForHitsFindsMatchInTruncatedTextTail(t *testing.T) {
	// Exceeds transcript pageTextLen (24 KiB) so LoadedItems truncates user Text and sets FullSize > 0.
	longPrompt := strings.Repeat("filler words for prefix ", 1600) + "unique_tail_marker_9271"
	line := fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:01Z","message":{"role":"user","content":%q}}`+"\n", longPrompt)
	p := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(p)
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	items, _ := f.LoadedItems()
	if len(items) != 1 || items[0].FullSize == 0 {
		t.Fatalf("expected 1 truncated item with FullSize > 0, got len=%d", len(items))
	}
	if strings.Contains(items[0].Text, "unique_tail_marker_9271") {
		t.Fatal("test setup failed: marker should lie past pageTextLen truncation cutoff")
	}

	hits, more, totalBytes := SearchItemsForHits(f, items, []string{"unique_tail_marker_9271"}, false, 3)
	if len(hits) != 1 || more != 0 || totalBytes != len(hits[0].Snippet) {
		t.Fatalf("got hits=%d more=%d totalBytes=%d, want 1 hit in truncated tail", len(hits), more, totalBytes)
	}
	if !strings.Contains(hits[0].Snippet, "unique_tail_marker_9271") {
		t.Fatalf("snippet %q does not contain tail marker", hits[0].Snippet)
	}
}

func TestSearchItemsForHitsFindsMatchInTruncatedToolResultTail(t *testing.T) {
	// Exceeds transcript pageOutputLen (4 KiB) so LoadedItems truncates tool_result Text and sets FullSize > 0.
	longOut := strings.Repeat("stdout line prefix\n", 350) + "tool_tail_needle_8312"
	content := fmt.Sprintf(`{"type":"assistant","uuid":"a1","timestamp":"2026-11-10T10:00:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"echo hi"}}]}}`+"\n"+
		`{"type":"user","uuid":"u1","parentUuid":"a1","timestamp":"2026-11-10T10:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":%q}]}}`+"\n", longOut)
	p := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(p)
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	items, _ := f.LoadedItems()
	var cutFound bool
	for _, it := range items {
		if it.Kind == proto.KindToolResult && it.FullSize > 0 && !strings.Contains(it.Text, "tool_tail_needle_8312") {
			cutFound = true
		}
	}
	if !cutFound {
		t.Fatalf("test setup failed: expected truncated tool_result without tail needle, got %+v", items)
	}

	if hits, _, _ := SearchItemsForHits(f, items, []string{"tool_tail_needle_8312"}, false, 3); len(hits) != 0 {
		t.Fatalf("includeTools=false returned %d hits, want 0", len(hits))
	}
	hits, more, totalBytes := SearchItemsForHits(f, items, []string{"tool_tail_needle_8312"}, true, 3)
	if len(hits) != 1 || more != 0 || totalBytes != len(hits[0].Snippet) {
		t.Fatalf("got hits=%d more=%d totalBytes=%d, want 1 tool_result tail hit", len(hits), more, totalBytes)
	}
	if hits[0].Role != "tool" || !strings.Contains(hits[0].Snippet, "tool_tail_needle_8312") {
		t.Fatalf("unexpected hit: %+v", hits[0])
	}
}

func TestSearchItemsForHitsMoreExcludesRedactedOnlyMatches(t *testing.T) {
	redactedText := "Authorization: Bearer secretneedle998877665544332211"
	sanitized, err := transcript.SanitizeShareText(redactedText)
	if err != nil {
		t.Fatalf("SanitizeShareText failed: %v", err)
	}
	if strings.Contains(strings.ToLower(sanitized), "secretneedle998877665544332211") {
		t.Fatalf("test setup failed: SanitizeShareText did not redact bearer token: %q", sanitized)
	}

	// Items are oldest-to-newest; SearchItemsForHits scans newest-first.
	items := []proto.Item{
		{ID: "older#0", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: redactedText},
		{ID: "newer#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "plain note mentioning secretneedle998877665544332211"},
	}
	hits, more, _ := SearchItemsForHits(nil, items, []string{"secretneedle998877665544332211"}, false, 1)
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want 1", len(hits))
	}
	if more != 0 {
		t.Fatalf("more = %d, want 0 (redacted-only older item must not be counted)", more)
	}
}

func TestSearchItemsForHitsNilFileCutItemFailsClosed(t *testing.T) {
	items := []proto.Item{
		{ID: "cut#0", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "needle in cut copy", FullSize: 30000},
	}
	hits, more, totalBytes := SearchItemsForHits(nil, items, []string{"needle"}, false, 3)
	if len(hits) != 0 || more != 0 || totalBytes != 0 {
		t.Fatalf("got hits=%d more=%d totalBytes=%d, want 0 on nil transcript.File", len(hits), more, totalBytes)
	}
}
