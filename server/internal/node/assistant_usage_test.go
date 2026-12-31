//go:build !node_shard || node_assistant

package node

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/prompts"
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

// refusedTurn gives n conversation id with a gateway's number in its transcript, and processes a message was refused in
// because of it. A send to id stops before a process starts.
func refusedTurn(t *testing.T, n *Node, id string) (path string, logs *syncBuffer, proc func(started func(*nodeassistant.Process)) *nodeassistant.Process) {
	path = filepath.Join(t.TempDir(), id+".jsonl")
	n.localTranscripts.Paths().SetNow(id, path)
	_ = os.WriteFile(path, []byte(gatewayTranscript(t)), 0o600)
	logs = sendsStop(t, n, id)
	cwd := t.TempDir()
	return path, logs, func(started func(*nodeassistant.Process)) *nodeassistant.Process {
		p := testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Launcher: "claude", Cwd: cwd, Stdin: nopCloser{io.Discard}, Cmd: &exec.Cmd{}}, agentexec.ProcessRun{}, modelExecution{Model: "primary-model"}, started)
		n.mu.Lock()
		defer n.mu.Unlock()
		n.processes.Register(id, "", p)
		return p
	}
}

// The end of a turn refused as too long because of a gateway's number: the transcript is repaired, the process let go
// and the message sent again — once, however often it happens.
func TestCheckTurnUsageRetriesARefusedMessageOnce(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-000000000002"
	path, logs, proc := refusedTurn(t, n, id) // each send says so, before a process starts
	sent := func() int { return strings.Count(logs.String(), "send the refused message again: ") }
	n.checkTurnUsage(proc(alreadyEnded), n.recoveries().SendsAgain(id))
	if sent() != 1 || !strings.Contains(logs.String(), "stopped on primary-model") {
		t.Fatalf("sent %d: %s", sent(), logs.String())
	}
	if n.processes.Has(id) {
		t.Error("the process holding the number was not let go")
	}
	goldenNode(t, "usage_retry", prompts.RenderUsageRetry())

	// The gateway does it again at once: repaired again, not sent again.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(usageLine(t, "a9", 1_500_000, false, "again"))
	f.Close()
	n.checkTurnUsage(proc(alreadyEnded), n.recoveries().SendsAgain(id))
	if sent() != 1 {
		t.Errorf("sent again within %s: %s", nodeassistant.UsageRetryEvery, logs.String())
	}
	if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("1500000")) {
		t.Error("the second number was not repaired")
	}

	// Nothing impossible in it: a conversation that is really too long keeps its error.
	n.usageRetried = nodeassistant.UsageRetries{}
	n.checkTurnUsage(proc(alreadyEnded), n.recoveries().SendsAgain(id))
	if sent() != 1 {
		t.Errorf("sent without a repair: %s", logs.String())
	}
	if !n.processes.Has(id) {
		t.Error("let go without a repair")
	}
}

// While the refused process goes, the owner stops or closes the conversation, or sends a message, here or on the next
// connection, or as soon as the turn is over, before anything of it is looked at. The retry leaves all of that alone.
func TestCheckTurnUsageGivesWayToWhatCameFirst(t *testing.T) {
	const id = "11111111-2222-3333-4444-000000000005"
	message := func(n, _ *Node) error {
		if _, err := n.admitAssistant(t.Context(), assistantMessage{id: id, text: "never mind"}, modelExecution{Model: "fallback-model"}); err == nil || !strings.Contains(err.Error(), "stopped on fallback-model") {
			return fmt.Errorf("the message ended otherwise: %v", err)
		}
		return nil
	}
	for name, comes := range map[string]func(n, next *Node) error{
		"stop":                        func(n, _ *Node) error { return n.interruptAssistantTarget(id) },
		"stop on the next connection": func(_, next *Node) error { return next.interruptAssistantTarget(id) },
		"close": func(n, _ *Node) error {
			target, binding, err := n.resolveAssistant(t.Context(), id, n.assistantInput(time.Time{}))
			if err == nil {
				_, err = target.Close(t.Context(), binding, agentexec.CloseRequest{}) // records no stop cause
			}
			return err
		},
		"message":         message,
		"message at once": message,
	} {
		n, next := assistantNode(t), assistantNode(t)
		residentOf(n, next)
		_, logs, proc := refusedTurn(t, n, id)
		p := proc(exitWatched)
		p.HoldTurn()
		pushes, over := n.pushLock(id), func() bool { return p.Stopped() && !n.execution().Writes().Pending(id) }
		if name == "message at once" {
			pushes.Lock() // which whoever read the result waits for, once the turn is over
			over = func() bool { return !p.Turning() }
		}
		go n.readAssistant(p, strings.NewReader(`{"type":"result","is_error":true,"result":"Prompt is too long"}`+"\n"))
		waitFor(t, "the refused turn to be over, and nobody to wait for its process", over)
		if err := comes(n, next); err != nil {
			t.Fatal(name, err)
		}
		stop, _ := recordtest.Get(n.state, id)
		if name == "message at once" {
			pushes.Unlock()
			waitFor(t, "the refused process to be let go", p.Stopped)
		}
		exits(p)
		waitFor(t, "the retry to be over", func() bool { return strings.Contains(logs.String(), "send the refused message again: ") })
		if now, _ := recordtest.Get(n.state, id); strings.Contains(logs.String(), "stopped on primary-model") || now.StopCause != stop.StopCause || now.StopCauseAt != stop.StopCauseAt {
			t.Errorf("%s: the refused message went again, stop %q@%d: %s", name, now.StopCause, now.StopCauseAt, logs.String())
		}
	}
}

// A message may already have ended whatever was to go out again, and still be on its way to a process, when the refused turn
// has been looked at. The process stays until that message is through, and the refused one does not follow it.
func TestCheckTurnUsageWaitsForAMessageOnItsWay(t *testing.T) {
	const id = "11111111-2222-3333-4444-000000000006"
	n, next := assistantNode(t), assistantNode(t) // the message comes on the next connection, which has a log of its own
	residentOf(n, next)
	next.carriedBooks = n.books()
	_, logs, proc := refusedTurn(t, n, id)
	p := proc(exitWatched)
	sendsStop(t, next, id)
	sent, preparing, done := make(chan error, 1), make(chan struct{}), make(chan struct{})
	n.logger = log.New(io.MultiWriter(logs, &injectLogWriter{at: "reported an impossible usage", then: func() {
		defer close(preparing)
		go func() {
			_, err := next.admitAssistant(t.Context(), assistantMessage{id: id, text: "never mind"}, modelExecution{Model: "fallback-model"})
			sent <- err
		}()
		waitForTaskGoroutine(t, "sync.Mutex.Lock", "node.(*Node).launcherModelCheck(") // past the point where it ends what came before
	}}), "", 0)
	modelProbeCache.Lock()
	go func() { defer close(done); n.checkTurnUsage(p, n.recoveries().SendsAgain(id)) }()
	<-preparing
	waitFor(t, "the refused turn's end", func() bool { return p.Stopped() || goroutineAt("select", "keyqueue.(*Queue).Take(") })
	if p.Stopped() {
		t.Error("the process was let go under the message")
	}
	modelProbeCache.Unlock()
	err := <-sent
	waitFor(t, "the refused process to be let go", p.Stopped)
	exits(p)
	<-done
	if err == nil || !strings.Contains(err.Error(), "stopped on fallback-model") || strings.Contains(logs.String(), "stopped on primary-model") {
		t.Errorf("the message ended with %v, or the refused one went after it: %s", err, logs.String())
	}
}

// A turn that ended fine with an impossible number: repaired and the process let go, so the next message does not
// compact for nothing; with background tasks running in it, the process stays.
func TestCheckTurnUsageAfterAFinishedTurn(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-000000000003"
	path, logs, _ := refusedTurn(t, n, id)
	for _, tasks := range [][]string{nil, {"tail -f deploy.log"}} {
		_ = os.WriteFile(path, []byte(usageLine(t, "a1", 1_176_124, false, "done")), 0o600)
		p := testProcAt(agentexec.ProcessStart{ID: id, Agent: "claude", Stdin: nopCloser{io.Discard}, Cmd: &exec.Cmd{}}, agentexec.ProcessRun{Tasks: tasks}, modelExecution{}, alreadyEnded)
		n.processes.Register(id, "", p)
		n.checkTurnUsage(p, nil)
		if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("1176124")) {
			t.Errorf("tasks %v: not repaired", tasks)
		}
		if running := n.processes.Has(id); running != (tasks != nil) || strings.Contains(logs.String(), "send the refused message again") {
			t.Errorf("tasks %v: running %v, or a finished turn was sent again: %s", tasks, running, logs.String())
		}
	}
}

// A message sent while the check ran is being answered: its process is not killed under it.
func TestCheckTurnUsageLeavesABusyProcess(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-000000000004"
	path, logs, proc := refusedTurn(t, n, id)
	n.checkTurnUsage(proc((*nodeassistant.Process).HoldTurn), n.recoveries().SendsAgain(id))
	if !n.processes.Has(id) || strings.Contains(logs.String(), "send the refused message again") {
		t.Errorf("the busy process was let go, or sent again over a turn being answered: %s", logs.String())
	}
	if b, _ := os.ReadFile(path); bytes.Count(b, []byte("1706464")) != 2 { // the subagent's line keeps its own
		t.Error("not repaired")
	}
}

// A late prompt-too-long result from a replaced process does not overwrite the current process's usage-retry token.
func TestStaleResultDoesNotReplaceUsageRetryToken(t *testing.T) {
	const id = "11111111-2222-3333-4444-000000000007"
	n := assistantNode(t)
	_, _, proc := refusedTurn(t, n, id)
	old := proc(alreadyEnded)
	current := proc(alreadyEnded) // replaces old in n.processes
	want := n.recoveries().SendsAgain(id)
	n.AssistantLine(old, []byte(`{"type":"result","is_error":true,"result":"Prompt is too long"}`))
	if !n.recoveries().Due(want) {
		t.Fatal("a replaced process's late result overwrote the current process's usage-retry token")
	}
	if n.processes.Session(id) != current {
		t.Fatal("current process was disturbed")
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
