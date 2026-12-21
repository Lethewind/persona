//go:build !node_shard || node_assistant

package node

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Empty assistant starts (e.g. clients that create the conversation before sending turn 1) have no transcript file
// yet. assistantSessions must still publish their persisted/acknowledged permission mode and effort so follow-up
// sends do not see an empty effort and clear it.
func TestAssistantSessionsPublishesEffortBeforeTranscriptExists(t *testing.T) {
	const id = "21747000-aaaa-4bbb-8ccc-000000021747"
	n := assistantNode(t)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(n.home, ".claude"))

	cwd := t.TempDir()
	n.persistModesIn(id, cwd, proto.ModeBypass, "xhigh")
	n.persistAssistantSendMetadata(id, "gw", cwd, modelExecution{
		Model:       "claude-opus-5-5[1m]",
		Effort:      "xhigh",
		UseEffort:   true,
		Fingerprint: "fp-xhigh",
	}, false, false, false)

	n.mu.Lock()
	n.processes.Register(id, "", &assistantProc{
		id:         id,
		cwd:        cwd,
		launcher:   "gw",
		agent:      "claude",
		cmd:        &exec.Cmd{},
		exited:     make(chan struct{}),
		lastActive: time.Now(),
	})
	n.mu.Unlock()

	if path := n.transcriptPath(id); path != "" {
		t.Fatalf("expected no transcript file before first user turn, got %q", path)
	}

	var got proto.Session
	found := false
	for _, s := range n.assistantSessions() {
		if s.SessionID == id {
			got, found = s, true
			break
		}
	}
	if !found {
		t.Fatalf("session %s missing from assistantSessions()", id)
	}
	if got.Status != proto.StatusIdle {
		t.Fatalf("assistantSessions before transcript: status=%q, want %q", got.Status, proto.StatusIdle)
	}
	if got.Effort != "xhigh" {
		t.Fatalf("assistantSessions before transcript: effort=%q, want xhigh", got.Effort)
	}
	if got.PermissionMode != proto.ModeBypass {
		t.Fatalf("assistantSessions before transcript: permission_mode=%q, want %q", got.PermissionMode, proto.ModeBypass)
	}

	// Once the transcript exists, assistantSessions still combines transcript metadata with currentModes.
	path := writeAssistantTranscript(t, n.home, id)
	if err := os.WriteFile(path, []byte(`{"type":"user","uuid":"u1","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	found = false
	for _, s := range n.assistantSessions() {
		if s.SessionID == id {
			got, found = s, true
			break
		}
	}
	if !found {
		t.Fatalf("session %s missing after transcript creation", id)
	}
	if got.Effort != "xhigh" || got.PermissionMode != proto.ModeBypass {
		t.Fatalf("assistantSessions with transcript: effort=%q mode=%q, want xhigh / %s", got.Effort, got.PermissionMode, proto.ModeBypass)
	}
}
