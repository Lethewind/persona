//go:build !node_shard || node_claude

package node

import (
	"os"
	"path/filepath"
	"testing"
)

// TestClaudeTranscriptIndexMatchesGlob ensures the pass-wide id index returns
// exactly the per-root literal glob set for an id across several project roots,
// including multiple copies and a file whose project directory is a symlink.
func TestClaudeTranscriptIndexMatchesGlob(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	projects := filepath.Join(home, ".claude", "projects")
	const id = "0bd545f1-681d-4d98-bf5a-000000000001"
	write := func(rel string) {
		p := filepath.Join(projects, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("-work-a/" + id + ".jsonl")
	write("-work-b/" + id + ".jsonl")
	write("-work-a/other.jsonl")
	write("-work-c/other.jsonl")
	if err := os.Symlink(filepath.Join(projects, "-work-b"), filepath.Join(projects, "-work-linked")); err != nil {
		t.Skipf("symlinks: %v", err)
	}

	n := &Node{home: home, dir: filepath.Join(home, "node"), paths: map[string]string{}, cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return map[int]procEnv{} }

	pass := newCodexListPass()
	idx := n.claudeTranscriptIndexIn(pass)
	got := idx[id]
	want := n.globProjects("*", id+".jsonl")
	if len(got) != len(want) {
		t.Fatalf("index %d copies %v, glob %d %v", len(got), got, len(want), want)
	}
	wantSet := map[string]bool{}
	for _, p := range want {
		wantSet[p] = true
	}
	for _, p := range got {
		if !wantSet[p] {
			t.Fatalf("index path %q not in glob %v", p, want)
		}
	}

	// The index is built once and reused.
	if n.claudeTranscriptIndexIn(pass) == nil {
		t.Fatal("index not cached on pass")
	}
}

// With a pass, findOwnTranscriptPath resolves through the index and agrees with
// the uncached path for an id present in the roots.
func TestFindOwnTranscriptPathUsesIndex(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n, _ := listNode(t)
	id := listID(4242)
	dir := filepath.Join(n.home, ".claude", "projects", "-work-x")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	uncached := n.findOwnTranscriptPath(id, nil)
	if uncached == "" {
		t.Fatal("uncached lookup found nothing")
	}
	// The first lookup populated the node-level path cache; drop it so the pass
	// lookup reaches the index path.
	n.mu.Lock()
	delete(n.paths, id)
	delete(n.pathsAt, id)
	n.mu.Unlock()
	pass := newCodexListPass()
	cached := n.findOwnTranscriptPath(id, pass)
	if cached != uncached {
		t.Fatalf("pass/index lookup %q != uncached %q", cached, uncached)
	}
	if pass.claudeTranscriptIndex == nil {
		t.Fatal("expected the pass index to be built")
	}
}
