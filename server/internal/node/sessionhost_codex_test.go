//go:build !node_shard || node_session

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/sessionhost"
)

// codexHandoverTestStdin records what a conversation wrote to its app-server.
type codexHandoverTestStdin struct{ bytes.Buffer }

func (*codexHandoverTestStdin) Close() error { return nil }

func TestCodexRuntimesRegistered(t *testing.T) {
	rt, ok := runnerRuntimes[runnerRuntimeCodex].(codexRunner)
	if !ok || rt.agent != runnerRuntimeCodex {
		t.Fatalf("runnerRuntimes[%q] = %#v, want the app-server adapter for it", runnerRuntimeCodex, runnerRuntimes[runnerRuntimeCodex])
	}
	if rt, ok := runnerRuntimeOf(traexAgent).(codexRunner); !ok || rt.agent != traexAgent {
		t.Fatalf("traex must stay a handover-only codexRunner for pre-upgrade sessions, got %#v", runnerRuntimeOf(traexAgent))
	}
	if _, ok := runnerRuntimes[runnerRuntimeClaude].(claudeRunner); !ok {
		t.Fatal("the Claude runtime adapter was replaced")
	}
}

func TestCodexProtocolLedgerSettlesOnlyWrittenAnswers(t *testing.T) {
	stdin := &codexHandoverTestStdin{}
	p := &assistantProc{agent: "codex", stdin: stdin}
	c := &codexConn{p: p, pending: map[int64]chan codexReply{}, asks: map[string]context.CancelFunc{}}
	l := trackCodexProtocol(c)
	defer forgetCodexLedger(c)
	if codexLedgerOf(c) != l {
		t.Fatal("the ledger is not kept for its connection")
	}
	expires := time.Now().Add(time.Hour).UTC()
	l.asked(codexPendingAsk{ID: json.RawMessage(`"b"`), Method: "item/commandExecution/requestApproval", ExpiresAt: expires})
	l.asked(codexPendingAsk{ID: json.RawMessage(`7`), Method: "item/fileChange/requestApproval", ExpiresAt: expires})

	// A request of the node's own with the same id is not an answer.
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "turn/start", "params": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if got := len(l.pending()); got != 2 {
		t.Fatalf("pending after a request = %d, want 2", got)
	}
	c.reply(json.RawMessage(`7`), map[string]any{"decision": "accept"})
	pending := l.pending()
	if len(pending) != 1 || string(pending[0].ID) != `"b"` || !pending[0].ExpiresAt.Equal(expires) {
		t.Fatalf("pending after the answer = %+v, want only \"b\" with its expiry", pending)
	}
	if !strings.Contains(stdin.String(), `"result":{"decision":"accept"}`) {
		t.Fatalf("the answer was not written: %q", stdin.String())
	}
	c.replyError(json.RawMessage(`"b"`), -32601, "refused")
	if got := l.pending(); len(got) != 0 {
		t.Fatalf("pending after the error answer = %+v, want none", got)
	}
}

func TestCodexHandOffCarriesProtocolState(t *testing.T) {
	p := &assistantProc{id: "0195aaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee", agent: "codex", launcher: "codex", cwd: "/work",
		runner: &runnerProcess{conv: "proc-0123456789abcdef", runtime: runnerRuntimeCodex}, busy: true, turnInterrupted: true}
	p.partial.WriteString("half an answer")
	c := &codexConn{p: p, key: "proc-0123456789abcdef", memDir: "/mem", pending: map[int64]chan codexReply{9: nil, 4: nil},
		asks: map[string]context.CancelFunc{}, files: map[string][]string{"item-1": {"a.go"}}, threadID: "thread-1", turnID: "turn-2",
		endedTurnID: "turn-1", nextID: 9, serviceTier: "fast", resumeSource: codexSource{home: "/codex-home", thread: "thread-1"}}
	p.cx = c
	l := trackCodexProtocol(c)
	expires := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
	l.asked(codexPendingAsk{ID: json.RawMessage(`12`), Method: "item/fileChange/requestApproval", Params: json.RawMessage(`{"itemId":"item-1"}`), ExpiresAt: expires})

	blob, err := codexRunner{agent: runnerRuntimeCodex}.handOff("", p, 41, nil)
	if err != nil {
		t.Fatal(err)
	}
	if codexLedgerOf(c) != nil {
		t.Fatal("the ledger stays with a handed-over connection")
	}
	var h codexHandover
	if err := json.Unmarshal(blob, &h); err != nil {
		t.Fatal(err)
	}
	switch {
	case h.Version != codexHandoverVersion || h.Agent != runnerRuntimeCodex || h.Key != c.key || h.MemDir != "/mem":
		t.Fatalf("identity = %+v", h)
	case h.Proc.Conv != p.id || h.Proc.LastSeq != 41 || !h.Proc.Busy || h.Proc.Partial != "half an answer" || h.Proc.Cwd != "/work":
		t.Fatalf("process state = %+v", h.Proc)
	case h.ThreadID != "thread-1" || h.TurnID != "turn-2" || h.EndedTurnID != "turn-1" || !h.Interrupted || h.ServiceTier != "fast":
		t.Fatalf("thread state = %+v", h)
	case h.NextID != 9 || !slices.Equal(h.Pending, []int64{4, 9}):
		t.Fatalf("requests = next %d pending %v, want 9 and [4 9]", h.NextID, h.Pending)
	case len(h.Asks) != 1 || string(h.Asks[0].ID) != "12" || !h.Asks[0].ExpiresAt.Equal(expires) || string(h.Asks[0].Params) != `{"itemId":"item-1"}`:
		t.Fatalf("asks = %+v", h.Asks)
	case !slices.Equal(h.Files["item-1"], []string{"a.go"}):
		t.Fatalf("files = %v", h.Files)
	case h.ResumeHome != "/codex-home" || h.ResumeThread != "thread-1":
		t.Fatalf("resume source = %q %q", h.ResumeHome, h.ResumeThread)
	}
	entry := sessionhost.Hosted{Conv: sessionhost.ConvID(c.key), Runtime: runnerRuntimeCodex, HostImpl: sessionhost.ImplNodeRunner, AdapterBlob: blob}
	if got := runnerEntrySession(entry); got != p.id {
		t.Fatalf("runnerEntrySession = %q, want the session id %q", got, p.id)
	}
}

func TestCodexHandOffRefusesAConversationWithoutAThread(t *testing.T) {
	p := &assistantProc{id: "", agent: "codex", runner: &runnerProcess{conv: "proc-0123456789abcdef", runtime: runnerRuntimeCodex}}
	p.cx = &codexConn{p: p, key: "proc-0123456789abcdef", pending: map[int64]chan codexReply{}}
	if _, err := (codexRunner{agent: runnerRuntimeCodex}).handOff("", p, 0, nil); err == nil {
		t.Fatal("a conversation without a session id was handed over")
	}
	p.id = "0195aaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	if _, err := (codexRunner{agent: runnerRuntimeCodex}).handOff("", p, 0, nil); err == nil {
		t.Fatal("a conversation without a thread was handed over")
	}
	if _, err := (codexRunner{agent: traexAgent}).handOff("", p, 0, nil); err == nil {
		t.Fatal("a Codex conversation was handed over as a TRAE CLI one")
	}
}

func TestCodexRestoreRefusesForeignAdapterState(t *testing.T) {
	valid := codexHandover{Version: codexHandoverVersion, Agent: runnerRuntimeCodex, Key: "proc-0123456789abcdef", ThreadID: "thread-1",
		Proc: runnerRecord{Conv: "0195aaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"}}
	for name, change := range map[string]func(*codexHandover, *sessionhost.Hosted){
		"version":      func(h *codexHandover, _ *sessionhost.Hosted) { h.Version++ },
		"agent":        func(h *codexHandover, _ *sessionhost.Hosted) { h.Agent = traexAgent },
		"entry":        func(_ *codexHandover, e *sessionhost.Hosted) { e.Runtime = runnerRuntimeClaude },
		"runner":       func(_ *codexHandover, e *sessionhost.Hosted) { e.Conv = "proc-fedcba9876543210" },
		"conversation": func(h *codexHandover, _ *sessionhost.Hosted) { h.Proc.Conv = "" },
		"thread":       func(h *codexHandover, _ *sessionhost.Hosted) { h.ThreadID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			h := valid
			e := sessionhost.Hosted{Conv: sessionhost.ConvID(valid.Key), Runtime: runnerRuntimeCodex, HostImpl: sessionhost.ImplNodeRunner}
			change(&h, &e)
			e.AdapterBlob, _ = json.Marshal(h)
			// Refused before anything is touched: no node, no stream, no ownership taken.
			if _, err := (codexRunner{agent: runnerRuntimeCodex}).restore(context.Background(), nil, e, nil); err == nil {
				t.Fatal("restored")
			}
			if runnerSlots.owner(string(e.Conv)) != nil {
				t.Fatal("a refused restore took the runner")
			}
		})
	}
}

func TestRunnerEntrySessionOfOtherRuntimes(t *testing.T) {
	claude := sessionhost.Hosted{Conv: "conv-1", Runtime: runnerRuntimeClaude, AdapterBlob: []byte(`{"proc":{"conv":"other"}}`)}
	if got := runnerEntrySession(claude); got != "conv-1" {
		t.Fatalf("Claude entry = %q, want its runner name", got)
	}
	unreadable := sessionhost.Hosted{Conv: "proc-1", Runtime: runnerRuntimeCodex, AdapterBlob: []byte(`{`)}
	if got := runnerEntrySession(unreadable); got != "proc-1" {
		t.Fatalf("unreadable Codex entry = %q, want its runner name", got)
	}
}
