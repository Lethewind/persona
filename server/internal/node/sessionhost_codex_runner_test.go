//go:build !windows && (!node_shard || node_session)

package node

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

const codexHandoverTestThread = "01a10000-0000-7000-8000-000000000340"

// codexHandoverWire is one JSON-RPC line the fake app-server read from the node, in the order it read them.
type codexHandoverWire struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
}

// codexHandoverWires is every line the fake app-server read so far.
func codexHandoverWires(dir string) []codexHandoverWire {
	b, _ := os.ReadFile(filepath.Join(dir, "in.jsonl"))
	var out []codexHandoverWire
	for _, line := range bytes.Split(b, []byte("\n")) {
		var w codexHandoverWire
		if json.Unmarshal(line, &w) == nil {
			out = append(out, w)
		}
	}
	return out
}

// codexHandoverAnswers is how many answers to the app-server's own request id the node wrote.
func codexHandoverAnswers(dir, id string) int {
	count := 0
	for _, w := range codexHandoverWires(dir) {
		if w.Method == "" && string(w.ID) == id {
			count++
		}
	}
	return count
}

// TestFakeCodexHandoverAppServer is the program TestCodexRunnerHandoverAcrossNodes runs as `codex app-server`, not a
// test: it logs every line the node writes, answers the handshake, thread/start and turn/start, and after turn/start
// starts the turn and asks a command approval of its own (id "ask-1"), completing the turn once that is answered.
func TestFakeCodexHandoverAppServer(t *testing.T) {
	dir, thread := os.Getenv("PERSONA_FAKE_CODEX_HANDOVER"), os.Getenv("PERSONA_FAKE_CODEX_HANDOVER_THREAD")
	if dir == "" || thread == "" {
		return
	}
	in, err := os.OpenFile(filepath.Join(dir, "in.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(2)
	}
	say := func(m map[string]any) {
		m["jsonrpc"] = "2.0"
		b, _ := json.Marshal(m)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		_, _ = in.Write(append(append([]byte(nil), line...), '\n'))
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(line, &m) != nil || len(m.ID) == 0 {
			continue // a notification of the node's
		}
		if m.Method == "" { // the node answering a request of ours
			if string(m.ID) == `"ask-1"` {
				say(map[string]any{"method": "turn/completed", "params": map[string]any{
					"threadId": thread, "turn": map[string]any{"id": "turn-1", "status": "completed"}}})
			}
			continue
		}
		result := map[string]any{}
		switch m.Method {
		case "thread/start":
			result["thread"] = map[string]any{"id": thread}
		case "turn/start":
			result["turn"] = map[string]any{"id": "turn-1", "status": "inProgress"}
		}
		say(map[string]any{"id": m.ID, "result": result})
		if m.Method == "turn/start" {
			say(map[string]any{"method": "turn/started", "params": map[string]any{
				"threadId": thread, "turn": map[string]any{"id": "turn-1", "status": "inProgress"}}})
			say(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{
				"threadId": thread, "turnId": "turn-1", "itemId": "reply", "delta": "parent text"}})
			say(map[string]any{"id": "ask-1", "method": "item/commandExecution/requestApproval", "params": map[string]any{
				"threadId": thread, "turnId": "turn-1", "itemId": "item-1", "command": "touch handed-over"}})
		}
	}
	os.Exit(0)
}

// A runner-hosted Codex conversation, end to end with real processes: node A starts it through the real
// spawnAssistantAppServer in a runner, opens a turn, and the app-server asks an approval A leaves unanswered. A hands
// the runner over (the runner's applied cursor, then the adapter state); node B, a node of its own on the same data
// directory, attaches to the runner by its listed entry and restores the conversation. B asks the same approval again
// under the same interaction id, its answer reaches the app-server exactly once, the turn the app-server completes then
// ends on B, and B's own requests are numbered above every id A used.
func TestCodexRunnerHandoverAcrossNodes(t *testing.T) {
	fakeCodexHome(t, codexHandoverTestThread)
	wire := t.TempDir()
	t.Setenv("PERSONA_FAKE_CODEX_HANDOVER", wire)
	t.Setenv("PERSONA_FAKE_CODEX_HANDOVER_THREAD", codexHandoverTestThread)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + shellQuote(exe) + " -test.run='^TestFakeCodexHandoverAppServer$'\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "codex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := shortTempDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	logs := &syncBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("node log:\n%s\napp-server read:\n%s", logs.String(), readFileOrEmpty(filepath.Join(wire, "in.jsonl")))
		}
	})

	a := codexTestNode(t)
	a.dir = dir
	a.logger = log.New(logs, "A ", 0)
	fhA := withFakeHub(t, a)
	fhA.setCatalog("launch", nil)
	held := make(chan struct{})
	t.Cleanup(func() { close(held) })
	fhA.mu.Lock()
	fhA.answer = func(proto.Interaction) proto.Resolution { <-held; return proto.Resolution{} } // A never answers
	fhA.mu.Unlock()
	t.Cleanup(func() { a.gates().close() })

	execution := modelExecution{StartupContext: ctx, Strict: true}
	execution.Source.Role, execution.Source.Routine = "routine", "job"
	p, err := a.spawnAssistantAppServer("codex", "", t.TempDir(), "codex", false, false, "readonly", execution)
	if err != nil {
		t.Fatal(err)
	}
	if p.model.StartupContext != nil {
		t.Fatal("resident app-server process model retained StartupContext")
	}
	if p.runner == nil || p.runner.runtime != runnerRuntimeCodex {
		t.Fatalf("not runner-hosted: %+v", p.runner)
	}
	c := p.cx
	key := c.key
	t.Cleanup(func() { _, _ = noderunner.Reclaim(context.Background(), dir, key) }) // whatever is left of the runner
	if p.id != codexHandoverTestThread || p.runner.conv != key {
		t.Fatalf("session %q in runner %q, want %q in %q", p.id, p.runner.conv, codexHandoverTestThread, key)
	}
	if err := c.call(ctx, "turn/start", map[string]any{"threadId": codexHandoverTestThread, "input": []any{}}, nil); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 20*time.Second, "A asked the approval", func() bool {
		l := codexLedgerOf(c)
		return len(fhA.interactions()) == 1 && l != nil && len(l.pending()) == 1
	})
	askedA := fhA.interactions()[0]
	c.mu.Lock()
	turnA := c.turnID
	c.mu.Unlock()
	if turnA != "turn-1" {
		t.Fatalf("A's turn = %q, want turn-1", turnA)
	}

	// A's hot exit: the runner's reader stops at its applied cursor, then the adapter hands the protocol state over.
	cursor, ok := p.runner.handOff(runnerHandoverWithin)
	if !ok {
		t.Fatal("the runner was not handed over")
	}
	blob, err := codexRunner{agent: runnerRuntimeCodex}.handOff(dir, p, cursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.processes.Forget(p.id, "", a.processes.Session(p.id))
	a.processes.Forget(key, "", a.processes.Session(key))
	a.mu.Unlock()
	liveAssistants.Delete(p) // nothing of A speaks for it any more, as runnerExitHost.List leaves it
	var h codexHandover
	if err := json.Unmarshal(blob, &h); err != nil {
		t.Fatal(err)
	}
	if h.ThreadID != codexHandoverTestThread || h.TurnID != "turn-1" || !h.Proc.Busy || len(h.Asks) != 1 || string(h.Asks[0].ID) != `"ask-1"` {
		t.Fatalf("adapter state = %+v", h)
	}
	before := codexHandoverWires(wire)
	var usedByA int64
	for _, w := range before {
		var id int64
		if w.Method != "" && json.Unmarshal(w.ID, &id) == nil {
			usedByA = max(usedByA, id)
		}
	}
	if usedByA == 0 || usedByA > h.NextID {
		t.Fatalf("A used request ids up to %d, handed over next id %d", usedByA, h.NextID)
	}
	if n := codexHandoverAnswers(wire, `"ask-1"`); n != 0 {
		t.Fatalf("A answered the approval %d times before the handover", n)
	}

	// B: the next node process, with only the data directory in common.
	b := codexTestNode(t)
	b.dir = dir
	b.logger = log.New(logs, "B ", 0)
	fhB := withFakeHub(t, b)
	t.Cleanup(func() { b.gates().close() })
	listed, err := runnerSessionHost{dataDir: dir}.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var entry sessionhost.Hosted
	for _, e := range listed {
		if string(e.Conv) == key {
			entry = e
		}
	}
	if entry.Conv == "" || entry.Runtime != runnerRuntimeCodex {
		t.Fatalf("runner of %s not listed as a Codex one: %+v", key, listed)
	}
	entry.AdapterBlob, entry.OutSeq, entry.InSeq = blob, cursor, runnerInputs.Written(entry.Conv)
	if got := runnerEntrySession(entry); got != codexHandoverTestThread {
		t.Fatalf("runnerEntrySession = %q, want the session %q", got, codexHandoverTestThread)
	}
	stream, err := runnerSessionHost{dataDir: dir}.Attach(ctx, entry.Ref(), entry.Cursor())
	if err != nil {
		t.Fatal(err)
	}
	rs, _ := stream.(*runnerHostStream)
	q, err := codexRunner{agent: runnerRuntimeCodex}.restore(ctx, b, entry, rs)
	if err != nil {
		_ = stream.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		q.stop()
		select {
		case <-q.exited:
		case <-time.After(15 * time.Second):
		}
	})
	if got := q.snapshot(0, nil).ParentTextAt; got.IsZero() || !got.Equal(h.Proc.ParentTextAt) {
		t.Fatalf("adopted parent text time %v, handed over %v", got, h.Proc.ParentTextAt)
	}
	if q.codexRoutine != "job" || !q.needsRestartFor("workspace") || q.needsRestartFor("readonly") {
		t.Fatal("lost read-only routine scope during Codex handover")
	}
	if q.startupCatalog() != "launch" || q.id != codexHandoverTestThread || q.cx.key != key || q.runner.conv != key {
		t.Fatalf("restored session %q key %q runner %q", q.id, q.cx.key, q.runner.conv)
	}

	// The approval A left goes to the phone again under the same interaction, and B's answer reaches the app-server once.
	waitWithin(t, 20*time.Second, "B answered the approval", func() bool { return codexHandoverAnswers(wire, `"ask-1"`) >= 1 })
	asked := fhB.interactions()
	if len(asked) != 1 || asked[0].ID != askedA.ID || asked[0].SessionID != codexHandoverTestThread {
		t.Fatalf("B asked %+v, want the interaction %q A asked", asked, askedA.ID)
	}
	waitWithin(t, 20*time.Second, "the turn completed on B", func() bool {
		q.cx.mu.Lock()
		defer q.cx.mu.Unlock()
		return q.cx.endedTurnID == "turn-1" && q.cx.turnID == ""
	})
	if l := codexLedgerOf(q.cx); l == nil || len(l.pending()) != 0 {
		t.Fatal("the answered approval is still pending on B")
	}
	for _, w := range codexHandoverWires(wire) {
		if w.Method == "" && string(w.ID) == `"ask-1"` && !bytes.Contains(w.Result, []byte(`"accept"`)) {
			t.Fatalf("B's answer = %s, want accept", w.Result)
		}
	}

	// B's own requests are numbered above every id A used.
	if err := q.cx.call(ctx, "persona/test/ping", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	var ping int64
	for _, w := range codexHandoverWires(wire) {
		var id int64
		if w.Method == "" || json.Unmarshal(w.ID, &id) != nil {
			continue
		}
		if seen[id] {
			t.Fatalf("request id %d reached the app-server twice", id)
		}
		seen[id] = true
		if w.Method == "persona/test/ping" {
			ping = id
		}
	}
	if ping <= h.NextID {
		t.Fatalf("B numbered its request %d, not above the %d A used", ping, h.NextID)
	}
	if n := codexHandoverAnswers(wire, `"ask-1"`); n != 1 {
		t.Fatalf("the approval was answered %d times", n)
	}
}

func readFileOrEmpty(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}
