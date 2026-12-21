//go:build !node_shard || node_agy

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A node with many Antigravity conversations (hundreds on a long-lived computer) sweeps every one of them on each
// one-second list rebuild. These fixtures reproduce that scale.

const agyScaleConversations = 463

// TestAgyTranscriptMetaSweepStaysCached pins that a list rebuild over more conversations than the old cache held
// reads each unchanged transcript once, not on every rebuild: the second sweep must answer from the cache. The files
// are rewritten in place with the same size and time, so only a re-read could see the new content.
func TestAgyTranscriptMetaSweepStaysCached(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, ids := agyScaleNode(t, agyScaleConversations, 6)
	first := make([]int, len(ids))
	for i, id := range ids {
		meta, ok := n.agyTranscriptMeta(id)
		if !ok || meta.OutputTokens() == 0 {
			t.Fatalf("conversation %d unread: %+v", i, meta)
		}
		first[i] = int(meta.ContextTokens())
	}
	// Same size, same modification time, different token counts.
	replaced := strings.ReplaceAll(agyScaleTranscript(6, "A"), `"cache_read_tokens":100,`, `"cache_read_tokens":900,`)
	for _, id := range ids {
		file := filepath.Join(n.agyDataRoot(), "brain", id, agyTranscriptPath)
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(replaced), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range ids {
		meta, ok := n.agyTranscriptMeta(id)
		if !ok || int(meta.ContextTokens()) != first[i] {
			t.Fatalf("conversation %d of %d was read again on the second sweep (context %d, was %d)", i, len(ids), meta.ContextTokens(), first[i])
		}
	}
}

// BenchmarkAgyTranscriptMetaSweep is one list rebuild's metadata pass over a computer's Antigravity conversations,
// after the first rebuild warmed the cache.
func BenchmarkAgyTranscriptMetaSweep(b *testing.B) {
	b.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, ids := agyScaleNode(b, agyScaleConversations, 300)
	for _, id := range ids {
		n.agyTranscriptMeta(id)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, id := range ids {
			if _, ok := n.agyTranscriptMeta(id); !ok {
				b.Fatal("unread")
			}
		}
	}
}

// BenchmarkAgyTranscriptParse is one cache miss: a whole transcript of system messages, tool output and planner
// turns read into its summary and background work.
func BenchmarkAgyTranscriptParse(b *testing.B) {
	raw := []byte(agyScaleTranscript(300, "A"))
	id := agyScaleID(1)
	now := time.Now()
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		steps, _ := parseAgySteps(raw, id)
		_ = extractAgyUsage(steps)
		_ = agyBackgroundAt(steps, id, "", nil, now)
	}
}
