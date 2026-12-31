//go:build !node_shard || node_assistant

package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

func TestWithIdleProcessRejectsReplacedGeneration(t *testing.T) {
	n := codexTestNode(t)
	old := testProc(agentexec.ProcessStart{ID: agentexec.SessionID(testThread), Agent: "codex"})
	n.mu.Lock()
	n.processes.Register(testThread, "", old)
	n.mu.Unlock()

	var commits int
	commit := func() { commits++ }
	d := w122SegmentDeps{n}

	// The same generation commits once.
	if !d.WithIdleProcess(testThread, old, commit) {
		t.Fatal("idle owning process rejected")
	}
	if commits != 1 {
		t.Fatalf("commits = %d, want 1", commits)
	}

	// A replacement under the same id makes the held pointer stale: no second commit.
	replacement := testProc(agentexec.ProcessStart{ID: agentexec.SessionID(testThread), Agent: "codex"})
	n.mu.Lock()
	n.processes.Register(testThread, "", replacement)
	n.mu.Unlock()
	if d.WithIdleProcess(testThread, old, commit) {
		t.Fatal("replaced generation still committed")
	}
	if commits != 1 {
		t.Fatalf("commit ran %d times after replacement, want 1", commits)
	}
}
