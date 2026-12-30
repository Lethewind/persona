package compaction

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/textfmt"
)

func TestCompactCheckpoint(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "room.jsonl")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	write := func(id, role, s string) {
		if err := json.NewEncoder(f).Encode(map[string]any{"sessionId": id, "type": role, "message": map[string]any{"content": s}}); err != nil {
			t.Fatal(err)
		}
	}
	write("other", "user", "must exclude")
	write("room", "user", "Which design?\nCorrection: must fit 20 MB.")
	write("room", "assistant", "docs/file.md:32 measured 18 MB\nRejected A because of cost\nVerify B?")
	write("room", "user", "unrelated fragment?")
	f.WriteString(`{"type":"assistant","sessionId":"room","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"docs/plan.md","offset":45}}]}}` + "\n")
	f.Close()
	for p, want := range map[CompactionProfile]int{Delivery(): 4096, Discussion(): 10240} {
		if p.Budget() != want || !Capture(t.Context(), dir, "room", file, p) {
			t.Fatal(p)
		}
		raw := Load(dir, "room")
		block := Restore(raw, p)
		if !utf8.ValidString(block) || len(block) > want || strings.Contains(block, "fragment") || strings.Contains(block, "exclude") || Load(dir, "other") != "" {
			t.Fatal(block)
		}
		for _, s := range []string{"docs/plan.md:45", "Which design", "Correction", "20 MB", "docs/file.md:32", "Rejected A", "Verify B"} {
			if !strings.Contains(block, s) {
				t.Fatal(s, block)
			}
		}
		if Capture(t.Context(), dir, "room", file+"missing", p) || Restore(strings.Repeat("界", want), p) != "" {
			t.Fatal("accepted invalid checkpoint")
		}
	}
}

func TestCompactLastSummary(t *testing.T) {
	jsonl := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"第一个问题"}}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"旧的摘要"}}`,
		`{"type":"system","subtype":"compact_boundary"}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"text","text":"示例摘要"}]}}`,
		`{"type":"user","message":{"role":"user","content":"之后的问题"}}`,
	}, "\n")
	summary, at := LastSummary(strings.NewReader(jsonl))
	if summary != "示例摘要" || at != 4 {
		t.Fatalf("claude: %q at %d", summary, at)
	}
	if summary, at := LastSummary(strings.NewReader(`{"type":"compacted","payload":{"message":"Codex 的摘要"}}`)); summary != "Codex 的摘要" || at != 1 {
		t.Fatalf("codex: %q at %d", summary, at)
	}
	if summary, at := LastSummary(strings.NewReader(`{"type":"user","message":{"role":"user","content":"x"}}`)); summary != "" || at != 0 {
		t.Fatalf("never compacted: %q at %d", summary, at)
	}

}

func TestCompactUTF8Limits(t *testing.T) {
	for _, p := range []CompactionProfile{Delivery(), Discussion()} {
		limit := p.Budget()
		exact := strings.Repeat("界", limit/3) + strings.Repeat("a", limit%3)
		if got := textfmt.ClipHandoffSummaryBytes(exact, limit); got != exact {
			t.Fatal("changed a summary at the byte limit")
		}
		got := textfmt.ClipHandoffSummaryBytes(exact+"界", limit)
		if len(got) > limit || !utf8.ValidString(got) {
			t.Fatalf("%v clipped to %d bytes", p, len(got))
		}
	}
}

func TestCompactProfileWire(t *testing.T) {
	for _, p := range []CompactionProfile{Delivery(), Discussion()} {
		b, err := json.Marshal(p)
		var decoded CompactionProfile
		if err != nil || json.Unmarshal(b, &decoded) != nil || decoded != p {
			t.Fatalf("round trip %q", b)
		}
	}
	p := Delivery()
	if json.Unmarshal([]byte(`"future"`), &p) != nil || p.Known() {
		t.Fatal("unknown profile selected a real policy")
	}
}

func TestAssistantCodexCapacity(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want int
	}{
		{[]string{"-c", "model_context_window=128000"}, 128000},
		{[]string{"--config=model_context_window=200_000"}, 200000},
		{[]string{"model_context_window=1000000\n[profiles.small]\nmodel_context_window=128000 # cap\n"}, 128000},
		{[]string{"-c", "model_auto_compact_token_limit=200000"}, 0},
		{[]string{"-c", "model_context_window=99999999999999999999"}, 0},
		{[]string{"-c", "model_context_window=99999999999999999999", "-c", "model_context_window=128000"}, 128000},
	} {
		if got := CodexCapacity(tt.args); got != tt.want {
			t.Fatalf("%q: %d, want %d", tt.args, got, tt.want)
		}
	}
}

func TestContextLimitOverflow(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want int
	}{
		{"99999999999999999999", 0},
		{"9223372036854775808", 0},
		{"-1", 0},
		{"", 0},
		{"abc", 0},
		{"128000", 128000},
		{" 128000 ", 128000},
	} {
		if got := ContextLimit(tt.in); got != tt.want {
			t.Fatalf("ContextLimit(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}

	if got := CodexCapacity([]string{"-c", "model_context_window=99999999999999999999"}); got != 0 {
		t.Fatalf("CodexCapacity(overflow only) = %d, want 0", got)
	}
	if got := CodexCapacity([]string{"model_context_window=9223372036854775808\n[profiles.small]\nmodel_context_window=128000\n"}); got != 128000 {
		t.Fatalf("CodexCapacity(overflow + 128000) = %d, want 128000", got)
	}
}
