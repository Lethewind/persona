//go:build !node_shard || node_claude

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pruneVirtualPrompt is a user row Claude Code writes itself (a summary line, a tool note): no turn starts there.

// quote is JSON string quoting for the fixtures.

// writePruneFile writes lines as a transcript file and returns its path.

// A single-step refusal behind a clean turn is cut back to that turn, with a 0600 backup next to it whose name is no
// *.jsonl (the projects scan would take it for a session).

// A failed turn can be several steps: its tool call and result, a virtual user line and the CLI's informational rows
// are the turn's like its prompt, and go with it.

// A session that already accumulated refused turns heals all the way back to its last clean one.

// A queue-operation line right before a prompt is that prompt's: it is cut with the refused turn it led into.

// A refused first turn has no clean turn to resume to: the file goes, its copy stays.

// A fallback model's 404 and "Prompt is too long" are no refusals to resume past; a safeguards word is.

// The safeguard refusal's older words are a refusal; anything else in a fallback turn is the fallback's own.

// healClaudeRefusalTranscript clears what the file held for the caches, and a removed first-turn file leaves no path.
func TestHealClearsTheCaches(t *testing.T) {
	n := assistantNode(t)
	path := writePruneFile(t, append(refusalTurnLines("one"), pruningLine("summary", `"s":"x"`)))
	n.paths[pruneID] = path
	n.metas[path] = quickMeta{}
	pruned, hasClean := n.healClaudeRefusalTranscript(pruneID)
	if !pruned || hasClean {
		t.Fatalf("pruned=%v hasClean=%v", pruned, hasClean)
	}
	n.mu.Lock()
	_, hasPath := n.paths[pruneID]
	_, hasMeta := n.metas[path]
	n.mu.Unlock()
	if hasPath || hasMeta {
		t.Fatalf("the caches still hold the removed transcript: path=%v meta=%v", hasPath, hasMeta)
	}
	if got := n.transcriptPath(pruneID); got != "" {
		t.Fatalf("the removed transcript still resolves to %q", got)
	}
}

// A kept refusal leaves everything alone.
func TestHealLeavesACleanSession(t *testing.T) {
	n := assistantNode(t)
	path := writePruneFile(t, cleanTurn("one"))
	n.paths[pruneID] = path
	n.metas[path] = quickMeta{}
	if pruned, _ := n.healClaudeRefusalTranscript(pruneID); pruned {
		t.Fatal("a clean session was pruned")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.metas[path]; !ok {
		t.Fatal("a clean session's meta was cleared")
	}
	if n.paths[pruneID] != path {
		t.Fatal("a clean session's path was cleared")
	}
}

// The send heals before it resumes: a warm but idle process still holds the refused turn (and writes its own
// sessions/<pid>.json lock file), so it is stopped first and the next message starts cold on clean history.
func TestAssistantSendHealsTheRefusalAndRestartsTheProcess(t *testing.T) {
	f := cliTest(t)
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "first", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	old := f.proc(id)
	if old == nil || old.cmd == nil || old.cmd.Process == nil {
		t.Fatal("no process for the first message")
	}
	// Real claude -p writes sessions/<pid>.json while warm; stopping old before pruning prevents self-blocking.
	writeClaudeSession(t, f.n.home, old.cmd.Process.Pid, id, "sdk-cli")
	path := filepath.Join(f.dir, id+".jsonl")
	lines := append([]string{}, cleanTurn("kept")...)
	lines = append(lines, refusalTurnLines("refused")...)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.n.mu.Lock()
	f.n.paths[id] = path
	f.n.metas[path] = quickMeta{}
	f.n.mu.Unlock()
	if _, err := f.n.assistantSend(context.Background(), id, "", "claude", "second", nil, "", "", cliExec()); err != nil {
		t.Fatal(err)
	}
	if got := f.proc(id); got == nil || got == old {
		t.Fatal("the process that held the refused turn was not replaced")
	}
	if got := readPruneFile(t, path); got != strings.Join(cleanTurn("kept"), "\n")+"\n" {
		t.Fatalf("the refused turn was not pruned:\n%s", got)
	}
	if _, err := os.Stat(path + refusalBackupSuffix); err != nil {
		t.Fatalf("no backup: %v", err)
	}
	f.idle(t, id)
}

// Immediate model-switch recovery sends only prompts.RenderModelRetry(), which asks the fallback model to finish "the
// request above": that resend must keep the refused turn in the transcript so the fallback model still sees the prompt.
func TestAssistantRecoveryResendKeepsRefusedTurnForFallbackModel(t *testing.T) {
	f := cliTest(t)
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "first", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	path := filepath.Join(f.dir, id+".jsonl")
	lines := append([]string{}, cleanTurn("kept")...)
	lines = append(lines, refusalTurnLines("original-refused-request")...)
	wantBefore := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(wantBefore), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := &assistantTurnRecovery{retried: map[string]bool{}, used: map[string]bool{}, running: true}
	f.n.mu.Lock()
	f.n.paths[id] = path
	f.n.recoveryReg().Set(id, rec)
	f.n.mu.Unlock()

	rctx := withAssistantRecovery(context.Background(), rec, false)
	nextExec := cliExec()
	nextExec.Model = "fallback-model"
	if _, err := f.n.assistantSend(rctx, id, "", "claude", "continue the request above", nil, "", "", nextExec); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if got := readPruneFile(t, path); !strings.Contains(got, "original-refused-request") {
		t.Fatalf("recovery resend pruned the prompt the fallback model needed:\n%s", got)
	}
}

// Transcripts larger than the 512 KiB tail peek fast-return when clean and still prune accurately when ending on a refusal.
