//go:build !node_shard || node_codex

package node

import (
	"path/filepath"
	"testing"
)

// A Codex thread spawned by a headless assistant may work in its parent's Space directory and must remain listed so
// the manager can fold it under the conversation; an unrelated thread in that directory stays hidden (#29846).
func TestCodexAssistantChildEligibility(t *testing.T) {
	n, home := testNode(t)
	cwd := filepath.Join(home, ".persona", "tracks", "example-space")
	if n.codexAgentEligible("thread-1", "", cwd, nil) {
		t.Fatal("an ordinary assistant-directory Codex thread was listed")
	}
	if !n.codexAgentEligible("thread-2", "", cwd, nil, true) {
		t.Fatal("a verified assistant child was excluded")
	}
}

func TestAssistantCodexParentRecognizesAHeadlessProcess(t *testing.T) {
	n, _ := testNode(t)
	const parent = "parent-thread"
	if n.assistantCodexParent("/home/example/.codex", parent, nil) {
		t.Fatal("an unknown parent was recognized")
	}
	n.mu.Lock()
	n.processes.Register(parent, "", &assistantProc{id: parent})
	n.mu.Unlock()
	if !n.assistantCodexParent("/home/example/.codex", parent, nil) {
		t.Fatal("the headless assistant parent was not recognized")
	}
}
