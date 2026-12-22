//go:build !node_shard || node_codex

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexContextSampleSurvivesBoundedTailReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeFile(t, path, `{"type":"session_meta","payload":{"id":"example","cwd":"/example"}}`+"\n")
	appendLine := func(s string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(s + "\n")
		ce := f.Close()
		if err != nil || ce != nil {
			t.Fatalf("append %v close %v", err, ce)
		}
	}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	sample := func(total, input int, when time.Time) {
		appendLine(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":%d},"last_token_usage":{"input_tokens":%d},"model_context_window":1000000}}}`, when.Format(time.RFC3339), total, input))
	}
	var prev quickMeta
	check := func(tokens int, when time.Time) {
		t.Helper()
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		prev = readQuickMetaSince(path, st, prev)
		var row proto.Session
		setContext(&row, prev)
		if int(row.ContextTokens) != tokens || !row.ContextSampleTime().Equal(when) {
			t.Fatalf("tokens=%d sample=%v, want %d/%v", row.ContextTokens, row.ContextSampleTime(), tokens, when)
		}
		if row.PromptCache() != nil {
			t.Fatal("Codex request sample became a Claude prompt cache")
		}
	}
	sample(100000, 90000, at)
	check(90000, at)
	// Move the measured request out of the bounded metadata tail.
	pad := `{"type":"event_msg","payload":{"type":"debug","padding":"` + strings.Repeat("x", int(quickTail)+1024) + `"}}`
	appendLine(pad)
	check(90000, at)
	sample(100000, 90000, at.Add(time.Minute))
	check(90000, at)
	sample(200000, 90000, at.Add(2*time.Minute))
	check(90000, at.Add(2*time.Minute))
	appendLine(`{"timestamp":"2026-12-01T09:03:00Z","type":"event_msg","payload":{"type":"context_compacted"}}`)
	check(0, time.Time{})
	appendLine(pad)
	check(0, time.Time{})
	sample(200000, 90000, at.Add(4*time.Minute))
	check(0, time.Time{})
	sample(300000, 80000, at.Add(5*time.Minute))
	check(80000, at.Add(5*time.Minute))
	st, _ := os.Stat(path)
	cold := readQuickMeta(path, st)
	if !cold.contextAt.Equal(prev.contextAt) || cold.contextTokens != prev.contextTokens {
		t.Fatal("cold and warm request samples differ")
	}
}
