//go:build !node_shard || node_assistant

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/transcript"
)

// usageLine is an assistant reply of a Claude Code transcript with the given usage.
func usageLine(t *testing.T, id string, input int, sidechain bool, text string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "assistant", "isSidechain": sidechain, "uuid": id,
		"message": map[string]any{"id": "msg_" + id, "role": "assistant", "model": "claude-opus-5-5",
			"content": []map[string]any{{"type": "text", "text": text}},
			"usage": map[string]any{"input_tokens": input, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 25,
				"iterations": []map[string]any{{"input_tokens": input}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// A transcript the way a gateway left it (#3300): zeros on the turn's replies, the turn's sum on the last one, then
// Claude Code's own refusals (synthetic, usage 0).
func gatewayTranscript(t *testing.T) string {
	user := `{"type":"user","message":{"role":"user","content":"整理一下这周的事"}}` + "\n"
	refusal := `{"type":"assistant","isApiErrorMessage":true,"message":{"model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0},"content":[{"type":"text","text":"Prompt is too long · automatic compaction failed: no assistant message in summarization response"}]}}` + "\n"
	return user +
		usageLine(t, "a1", 0, false, "先查一下") +
		usageLine(t, "s1", 1_706_464, true, "a subagent's own") + // not the conversation's context: left alone
		usageLine(t, "a2", 1_706_464, false, `quoted: \"input_tokens\": 9999999`) +
		user + refusal
}

// replyLine is an assistant reply whose usage has one count, input tokens, so a long text puts it where a test wants.
// It is shared by the model-switch and network-tunnel tests in the root package.
func replyLine(t *testing.T, id string, input int, text string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "assistant", "uuid": id, "message": map[string]any{"role": "assistant",
		"content": []map[string]any{{"type": "text", "text": text}}, "usage": map[string]any{"input_tokens": input}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// The end of a turn refused as too long because of a gateway's number: the transcript is repaired, the process let go
// and the message sent again — once, however often it happens.
func TestCheckTurnUsageRetriesARefusedMessageOnce(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-000000000002"
	path := filepath.Join(t.TempDir(), id+".jsonl")
	_ = os.WriteFile(path, []byte(gatewayTranscript(t)), 0o600)
	n.paths[id] = path
	var sent []string
	usageResend = func(_ context.Context, _ *Node, sid, cwd, launcher, text string, _ modelExecution) error {
		sent = append(sent, sid+" "+cwd+" "+launcher+" "+text)
		return nil
	}
	t.Cleanup(func() { usageResend = nil })
	proc := func() *assistantProc {
		exited := make(chan struct{})
		close(exited)
		p := &assistantProc{id: id, agent: "claude", launcher: "opus", cwd: "/home/u/.persona/assistant", exited: exited,
			stdin: nopCloser{io.Discard}, cmd: &exec.Cmd{}}
		n.mu.Lock()
		n.processes.Register(id, "", p)
		n.mu.Unlock()
		return p
	}

	p := proc()
	n.checkTurnUsage(p, true)
	if len(sent) != 1 || !strings.HasPrefix(sent[0], id+" /home/u/.persona/assistant opus ") {
		t.Fatalf("sent %q", sent)
	}
	n.mu.Lock()
	running := n.processes.Has(id)
	n.mu.Unlock()
	if running {
		t.Error("the process holding the number was not let go")
	}
	goldenNode(t, "usage_retry", strings.TrimPrefix(sent[0], id+" /home/u/.persona/assistant opus "))

	// The gateway does it again at once: repaired again, not sent again.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(usageLine(t, "a9", 1_500_000, false, "again"))
	f.Close()
	n.checkTurnUsage(proc(), true)
	if len(sent) != 1 {
		t.Errorf("sent again within %s: %q", usageRetryEvery, sent)
	}
	if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("1500000")) {
		t.Error("the second number was not repaired")
	}

	// Nothing impossible in it: a conversation that is really too long keeps its error.
	n.usageRetried = nil
	p = proc()
	n.checkTurnUsage(p, true)
	if len(sent) != 1 {
		t.Errorf("sent without a repair: %q", sent)
	}
	n.mu.Lock()
	running = n.processes.Has(id)
	n.mu.Unlock()
	if !running {
		t.Error("let go without a repair")
	}
}

// A turn that ended fine with an impossible number: repaired and the process let go, so the next message does not
// compact for nothing; with background tasks running in it, the process stays.
func TestCheckTurnUsageAfterAFinishedTurn(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-000000000003"
	path := filepath.Join(t.TempDir(), id+".jsonl")
	n.paths[id] = path
	usageResend = func(context.Context, *Node, string, string, string, string, modelExecution) error {
		t.Error("a finished turn is not sent again")
		return nil
	}
	t.Cleanup(func() { usageResend = nil })
	for _, tasks := range [][]string{nil, {"tail -f deploy.log"}} {
		_ = os.WriteFile(path, []byte(usageLine(t, "a1", 1_176_124, false, "done")), 0o600)
		exited := make(chan struct{})
		close(exited)
		p := &assistantProc{id: id, agent: "claude", exited: exited, stdin: nopCloser{io.Discard}, cmd: &exec.Cmd{}, tasks: tasks}
		n.processes.Register(id, "", p)
		n.checkTurnUsage(p, false)
		if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("1176124")) {
			t.Errorf("tasks %v: not repaired", tasks)
		}
		if running := n.processes.Has(id); running != (tasks != nil) {
			t.Errorf("tasks %v: running %v", tasks, running)
		}
	}
}

// A message sent while the check ran is being answered: its process is not killed under it.
func TestCheckTurnUsageLeavesABusyProcess(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-000000000004"
	path := filepath.Join(t.TempDir(), id+".jsonl")
	_ = os.WriteFile(path, []byte(gatewayTranscript(t)), 0o600)
	n.paths[id] = path
	usageResend = func(context.Context, *Node, string, string, string, string, modelExecution) error {
		t.Error("sent again over a turn being answered")
		return nil
	}
	t.Cleanup(func() { usageResend = nil })
	p := &assistantProc{id: id, agent: "claude", exited: make(chan struct{}), stdin: nopCloser{io.Discard}, cmd: &exec.Cmd{}, busy: true}
	n.processes.Register(id, "", p)
	n.checkTurnUsage(p, true)
	if running := n.processes.Has(id); !running {
		t.Error("the busy process was let go")
	}
	if b, _ := os.ReadFile(path); bytes.Count(b, []byte("1706464")) != 2 { // the subagent's line keeps its own
		t.Error("not repaired")
	}
}

// The message sent again shows no bubble in the apps: it is only a <persona-context> block.
func TestUsageRetryShowsNoBubble(t *testing.T) {
	line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u1",
		"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": prompts.RenderUsageRetry()}}}})
	var meta transcript.Meta
	if items := transcript.ParseLine(1, line, &meta); len(items) != 0 {
		t.Errorf("items %+v", items)
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
