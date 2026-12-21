//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A launcher that exits before reading the message (its node socket gone: "no persona node") lost it: the send says
// so with what it printed, instead of answering ok and leaving the message at "Delivering" for good.
func TestAssistantSendFailsWhenTheLauncherDoesNotStart(t *testing.T) {
	fakeClaudeHome(t, "printf '\\033[31mERROR\\033[0m: gitstatus failed\\n\\n' >&2\necho 'personad launch opus: no persona node: dial unix node.sock: connect: connection refused' >&2\nexit 1\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	_, err := n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "", "")
	if err == nil {
		t.Fatal("a launcher that did not start answered ok")
	}
	if msg := err.Error(); !strings.Contains(msg, "没有启动起来") || !strings.Contains(msg, "no persona node") || strings.Contains(msg, "\x1b") {
		t.Fatalf("error: %q", msg)
	}
	n.mu.Lock()
	left := n.processes.Count()
	n.mu.Unlock()
	if left != 0 {
		t.Fatal("the dead process is still kept")
	}
}

// One that starts answers as before, as soon as its first line comes out.
func TestAssistantSendReturnsOnceTheProcessStarted(t *testing.T) {
	fakeClaudeHome(t, `case " $* " in *" auth status "*) echo '{"loggedIn":true}'; exit 0 ;; esac
read line
echo '{"type":"system","subtype":"init"}'
sleep 30
`)
	n := codexTestNode(t)
	withFakeHub(t, n)
	start := time.Now()
	id, err := n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) >= assistantStartWait {
		t.Fatalf("waited the whole start wait (%v) for a process that started", time.Since(start))
	}
	n.stopAssistant(id)
}

// A conversation's process read its directory's CLAUDE.md when it started: once the hub writes a new one (new prompts
// after an upgrade), the next message resumes it in a fresh process; while it is unchanged the process is kept.
func TestAssistantSendRestartsForNewInstructions(t *testing.T) {
	fakeClaudeHome(t, "echo '{\"type\":\"system\",\"subtype\":\"init\"}'\nwhile read line; do echo '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"ok\"}'; done\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	cwd := t.TempDir()
	md := filepath.Join(cwd, "CLAUDE.md")
	if err := os.WriteFile(md, []byte("stacked_bar"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id, err := n.assistantSend(ctx, "", cwd, "claude", "hello", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { n.stopAssistant(id) }()
	proc := func() *assistantProc {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.processes.Session(id)
	}
	idle := func(p *assistantProc) {
		t.Helper()
		waitFor(t, "the turn to end", func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return !p.busy
		})
	}
	first := proc()
	idle(first)
	if _, err := n.assistantSend(ctx, id, "", "", "again", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if proc() != first {
		t.Fatal("restarted with the same CLAUDE.md")
	}
	idle(first)
	if err := os.WriteFile(md, []byte("ring"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := n.assistantSend(ctx, id, "", "", "today's calories", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if p := proc(); p == first || p == nil || p.instructions != instructionsDigest(cwd) {
		t.Fatal("kept the process that read the old CLAUDE.md")
	}
}
