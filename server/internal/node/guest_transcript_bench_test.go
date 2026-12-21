//go:build !node_shard || node_assistant

package node

import (
	"fmt"
	"path/filepath"
	"testing"
)

func BenchmarkGuestTranscriptPath(b *testing.B) {
	n, home := testNode(b)
	b.Setenv("PERSONA_HOME", n.dir)

	paths := make([]string, 0, 200)
	for i := range 190 {
		project := projectName(filepath.Join(home, fmt.Sprintf("Ordinary-Project-%d", i)))
		paths = append(paths, filepath.Join("projects", project, "session.jsonl"))
	}
	for i := range 5 {
		guest := projectName(filepath.Join(n.dir, "guest", fmt.Sprintf("sub-%d", i)))
		uuid := fmt.Sprintf("abcdef01-2345-6789-abcd-%012d", i)
		meeting := projectName(filepath.Join(n.dir, "guest-meeting", uuid, "Nested"))
		paths = append(paths, filepath.Join("projects", guest, "session.jsonl"), filepath.Join("projects", meeting, "session.jsonl"))
	}

	b.ReportAllocs()
	for b.Loop() {
		pass := newCodexListPass()
		for _, src := range paths {
			n.isGuestTranscriptPathIn(src, pass)
		}
	}
}
