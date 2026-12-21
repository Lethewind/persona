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

// Deltas and the result stream through; the modes go as control requests claude answers.
func TestAssistantStreamsAndControlRequests(t *testing.T) {
	f := cliTest(t)
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "acceptEdits", "high", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	cliWait(t, "the delta", func() bool {
		f.fh.mu.Lock()
		defer f.fh.mu.Unlock()
		for _, d := range f.fh.deltas {
			if d == "hello" {
				return true
			}
		}
		return false
	})
	in := f.file("stdin.jsonl")
	if !strings.Contains(in, `"subtype":"set_permission_mode"`) || !strings.Contains(in, `"mode":"acceptEdits"`) ||
		!strings.Contains(in, `"subtype":"apply_flag_settings"`) || !strings.Contains(in, `"effortLevel":"high"`) {
		t.Fatalf("control requests: %s", in)
	}
	if logs := f.log.String(); strings.Contains(logs, "control request failed") {
		t.Fatalf("log: %s", logs)
	}
	if argv := f.file("cli-argv"); !strings.Contains(argv, "--input-format stream-json") || !strings.Contains(argv, "--session-id "+id) {
		t.Fatalf("claude args: %s", argv)
	}
}

// Interrupting stops claude (its process group).
func TestAssistantInterruptStopsTheProcess(t *testing.T) {
	f := cliTest(t)
	if err := os.WriteFile(filepath.Join(f.dir, "hold"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	p := f.proc(id)
	cliWait(t, "the turn", func() bool { return strings.Contains(f.file("stdin.jsonl"), `"type":"user"`) })
	if err := f.n.assistantInterrupt(id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("claude is still running")
	}
	if f.proc(id) != nil {
		t.Fatal("the stopped process is still registered")
	}
}
