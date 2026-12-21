//go:build !node_shard || node_assistant

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func staleCodexNode(t *testing.T, quiet time.Duration) (*Node, *assistantProc, *codexConn) {
	t.Helper()
	n := assistantNode(t)
	p := &assistantProc{
		id:     "codex-stale-1",
		agent:  "codex",
		exited: make(chan struct{}),
		busy:   true,
		born:   time.Now().Add(-quiet - time.Minute),
	}
	p.lastOut.Store(int64(time.Minute)) // quiet for `quiet`
	c := &codexConn{
		n:        n,
		p:        p,
		threadID: p.id,
		turnID:   "turn-1",
		pending:  map[int64]chan codexReply{},
		asks:     map[string]context.CancelFunc{},
		files:    map[string][]string{},
		writeMessage: func([]byte) error {
			return errors.New("wedged pipe")
		},
	}
	p.cx = c
	n.processes.Register(p.id, "", p)
	return n, p, c
}

func TestCodexStaleTurnReconcilesWhenThreadReadShowsIdle(t *testing.T) {
	prevTurn, prevRecheck, prevProbe, prevFn := assistantStaleTurn, assistantStaleRecheck, codexStaleProbeTimeout, codexRuntimeTurn
	assistantStaleTurn = 50 * time.Millisecond
	assistantStaleRecheck = 10 * time.Millisecond
	codexStaleProbeTimeout = 500 * time.Millisecond
	var probed atomic.Int32
	codexRuntimeTurn = func(_ context.Context, _ *assistantProc) (bool, error) {
		probed.Add(1)
		return false, nil // no inProgress turn
	}
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexStaleProbeTimeout, codexRuntimeTurn = prevTurn, prevRecheck, prevProbe, prevFn
	})

	n, p, c := staleCodexNode(t, 5*time.Minute)
	n.reconcileStaleTurn(p)

	waitFor(t, "codex stale turn cleared", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy
	})
	if probed.Load() != 1 {
		t.Fatalf("expected 1 codex probe, got %d", probed.Load())
	}
	if got := c.turn(); got != "" {
		t.Fatalf("expected c.turnID to be cleared, got %q", got)
	}
	if got := rowStatus(t, n, p.id); got != proto.StatusDone {
		t.Fatalf("row status = %q, want done", got)
	}
}

func TestCodexStaleTurnRespectsPendingPhoneApproval(t *testing.T) {
	prevTurn, prevRecheck, prevFn := assistantStaleTurn, assistantStaleRecheck, codexRuntimeTurn
	assistantStaleTurn = 50 * time.Millisecond
	assistantStaleRecheck = 10 * time.Millisecond
	var probed atomic.Int32
	codexRuntimeTurn = func(_ context.Context, _ *assistantProc) (bool, error) {
		probed.Add(1)
		return false, nil
	}
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexRuntimeTurn = prevTurn, prevRecheck, prevFn
	})

	n, p, c := staleCodexNode(t, 20*time.Minute)
	c.mu.Lock()
	c.asks["req-1"] = func() {}
	c.mu.Unlock()

	n.reconcileStaleTurn(p)
	p.mu.Lock()
	busy, probing := p.busy, p.staleProbing
	p.mu.Unlock()
	if probing || probed.Load() != 0 {
		t.Fatalf("expected no probe while a phone approval ask is pending, probing=%v probed=%d", probing, probed.Load())
	}
	if !busy {
		t.Fatal("turn with pending phone approval must remain busy")
	}
}

func TestCodexStaleTurnTimesOutAndRecyclesWedgedProcess(t *testing.T) {
	prevProbe := codexStaleProbeTimeout
	codexStaleProbeTimeout = 250 * time.Millisecond
	t.Cleanup(func() {
		codexStaleProbeTimeout = prevProbe
	})

	n := remoteTestNode(t)
	cwd := identity.AssistantDir(n.home)
	dir := filepath.Join(n.codexHome(), "sessions", "2026", "11", "09")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dir, "rollout-2026-11-09T01-00-00-"+testThread+".jsonl")
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"originator":"codex_sdk_ts"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, conn, server := newStaleCodexPipe(t, n, cwd, 15*time.Minute)
	p.mu.Lock()
	p.tasks, p.tasksObserved = []string{"stale task"}, true
	p.mu.Unlock()
	n.state.put(p.id, sessionState{Launcher: "codex", Cwd: cwd, Tasks: []string{"stale task"}})
	server.mu.Lock()
	server.beforeReply = func(m codexMessage) bool { return m.Method != "thread/read" }
	server.results["thread/backgroundTerminals/list"] = json.RawMessage(`{"data":[]}`)
	server.mu.Unlock()
	n.reconcileStaleTurn(p)
	awaitStaleCodexPipeProbe(t, p, server)

	if !p.stopped.Load() || conn.turn() != "" || len(server.sent("thread/backgroundTerminals/list")) != 1 {
		t.Fatal("the watchdog did not stop the original process after observing an empty inventory")
	}
	rows := n.codexAssistantsAtRest(nil)
	if len(rows) != 1 || rows[0].SessionID != p.id || rows[0].Status != proto.StatusOffline ||
		rows[0].TurnError != "Codex turn timed out after inactivity" || rows[0].TurnErrorKind != proto.TurnErrorTransient {
		t.Fatalf("offline Codex row lost the transient timeout: %+v", rows)
	}
	if state, _ := n.state.get(p.id); len(state.Tasks) != 0 {
		t.Fatalf("recycled process retained task ledger %v", state.Tasks)
	}
}

func newStaleCodexPipe(t *testing.T, n *Node, cwd string, quiet time.Duration) (*assistantProc, *codexConn, *fakeAppServer) {
	t.Helper()
	p, c, server := newFakeCodex(t, n, cwd)
	p.mu.Lock()
	p.id, p.busy = testThread, true
	p.born = time.Now().Add(-quiet - time.Minute)
	p.lastOut.Store(int64(time.Minute))
	p.mu.Unlock()
	c.mu.Lock()
	c.threadID, c.turnID = testThread, "turn-1"
	c.mu.Unlock()
	n.mu.Lock()
	n.processes.Register(p.id, "", p)
	n.mu.Unlock()
	return p, c, server
}

func awaitStaleCodexPipeProbe(t *testing.T, p *assistantProc, server *fakeAppServer) {
	t.Helper()
	waitFor(t, "Codex thread/read sent and its watchdog probe finished", func() bool {
		if len(server.sent("thread/read")) != 1 {
			return false
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.staleProbing
	})
}

func TestCodexStaleTurnPipePaginatedNoticeLeavesQuiet(t *testing.T) {
	n := assistantNode(t)
	p, conn, server := newStaleCodexPipe(t, n, t.TempDir(), 5*time.Minute)
	server.mu.Lock()
	server.beforeReply = func(m codexMessage) bool {
		if m.Method == "thread/read" {
			if err := server.push(json.RawMessage(`{"method":"deprecationNotice","params":{"summary":"Full-history hydration is deprecated for paginated threads"}}`)); err != nil {
				t.Error(err)
			}
		}
		return true
	}
	server.results["thread/read"] = json.RawMessage(`{"thread":{"id":"` + p.id + `","historyMode":"paginated","status":{"type":"idle"},"turns":[]}}`)
	server.results["thread/backgroundTerminals/list"] = json.RawMessage(`{"data":[]}`)
	server.mu.Unlock()
	beforeOut := p.lastOut.Load()
	n.reconcileStaleTurn(p)
	awaitStaleCodexPipeProbe(t, p, server)
	if got := p.lastOut.Load(); got != beforeOut {
		t.Fatalf("pagination notice reset lastOut from %d to %d", beforeOut, got)
	}
	if conn.turn() != "" || rowStatus(t, n, p.id) != proto.StatusDone || p.stopped.Load() {
		t.Fatal("idle paginated thread did not settle after its protocol notice")
	}
	waitFor(t, "post-turn task sync", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.tasksObserved && p.tasksSyncDone == nil
	})
}

func TestCodexStaleTurnPipeRefreshesAnEmptyTaskCache(t *testing.T) {
	n := assistantNode(t)
	p, _, server := newStaleCodexPipe(t, n, t.TempDir(), 5*time.Minute)
	hub := map[string]sessionState{}
	n.state.put(p.id, sessionState{Launcher: "codex", Cwd: p.cwd})
	tasksHub(t, n, hub)
	server.mu.Lock()
	server.results["thread/read"] = json.RawMessage(`{"thread":{"id":"` + p.id + `","status":{"type":"idle"},"turns":[]}}`)
	server.results["thread/backgroundTerminals/list"] = json.RawMessage(`{"data":[{"command":"watch new build"}]}`)
	server.mu.Unlock()
	n.reconcileStaleTurn(p)
	awaitStaleCodexPipeProbe(t, p, server)
	waitFor(t, "background terminal discovered after reconciliation", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy && p.tasksObserved && p.tasksSyncDone == nil
	})
	if got := len(server.sent("thread/backgroundTerminals/list")); got != 1 {
		t.Fatalf("watchdog sent %d list requests, want one", got)
	}
	assertCodexTaskInventory(t, n, p, hub, []string{"后台命令：watch new build"}, true, 1)
}

func TestCodexStaleTurnPipeLegacyThreadRead(t *testing.T) {
	legacy := func(fields string) json.RawMessage {
		return json.RawMessage(`{"thread":{"id":"` + testThread + `",` + fields + `}}`)
	}
	for _, tc := range []struct {
		name      string
		reply     json.RawMessage
		reconcile bool
	}{
		{"completed", legacy(`"turns":[{"id":"turn-1","status":"completed"}]`), true},
		{"interrupted", legacy(`"turns":[{"id":"turn-1","status":"interrupted"}]`), true},
		{"failed", legacy(`"turns":[{"id":"turn-1","status":"failed"}]`), true},
		{"different turn", legacy(`"turns":[{"id":"old","status":"completed"}]`), false},
		{"still in progress", legacy(`"turns":[{"id":"turn-1","status":"inProgress"}]`), false},
		{"another turn in progress", legacy(`"turns":[{"id":"turn-1","status":"completed"},{"id":"next","status":"inProgress"}]`), false},
		{"unknown status", legacy(`"turns":[{"id":"turn-1","status":"completed"},{"id":"old","status":"unknown"}]`), false},
		{"empty turns", legacy(`"turns":[]`), false},
		{"null turns", legacy(`"turns":null`), false},
		{"missing turns", legacy(`"preview":"earlier text"`), false},
		{"null status", legacy(`"status":null,"turns":[{"id":"turn-1","status":"completed"}]`), false},
		{"empty status", legacy(`"status":{},"turns":[{"id":"turn-1","status":"completed"}]`), false},
		{"unknown thread status", legacy(`"status":{"type":"unknown"},"turns":[{"id":"turn-1","status":"completed"}]`), false},
		{"wrong ID", json.RawMessage(`{"thread":{"id":"wrong","turns":[{"id":"turn-1","status":"completed"}]}}`), false},
		{"empty object", json.RawMessage(`{}`), false},
		{"null result", json.RawMessage(`null`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := assistantNode(t)
			p, conn, server := newStaleCodexPipe(t, n, t.TempDir(), 5*time.Minute)
			server.mu.Lock()
			server.results["thread/read"] = tc.reply
			server.results["thread/backgroundTerminals/list"] = json.RawMessage(`{"data":[]}`)
			server.mu.Unlock()
			n.reconcileStaleTurn(p)
			awaitStaleCodexPipeProbe(t, p, server)
			p.mu.Lock()
			busy, done := p.busy, p.tasksSyncDone
			p.mu.Unlock()
			if busy == tc.reconcile || (conn.turn() == "") != tc.reconcile || p.stopped.Load() {
				t.Fatalf("reconcile=%t, got busy=%t turn=%q stopped=%t", tc.reconcile, busy, conn.turn(), p.stopped.Load())
			}
			if done != nil {
				awaitCodexTaskSync(t, done)
			}
		})
	}
}

func TestCodexStaleTurnPipeLogsProbeErrorsAtRecheckCadence(t *testing.T) {
	n := assistantNode(t)
	var logs bytes.Buffer
	n.logger = log.New(&logs, "", 0)
	p, conn, server := newStaleCodexPipe(t, n, t.TempDir(), 15*time.Minute)
	server.mu.Lock()
	server.errors = map[string]string{"thread/read": "thread history unavailable"}
	server.mu.Unlock()
	n.reconcileStaleTurn(p)
	awaitStaleCodexPipeProbe(t, p, server)

	n.reconcileStaleTurn(p)
	p.mu.Lock()
	busy, probing := p.busy, p.staleProbing
	p.mu.Unlock()
	if !busy || probing || p.stopped.Load() || conn.turn() != "turn-1" || len(server.sent("thread/backgroundTerminals/list")) != 0 {
		t.Fatal("the probe retried before its recheck or treated the RPC error as a timeout")
	}
	if got := logs.String(); strings.Count(got, "thread/read failed during stale-turn probe") != 1 ||
		!strings.Contains(got, "thread history unavailable") {
		t.Fatalf("missing or duplicate watchdog diagnostic: %q", got)
	}
}

// End-to-end pipe test (without stubbing codexRuntimeTurn): verifies that the watchdog's own
// thread/read RPC reply traversing codexConn.receive() does NOT advance p.lastOut, so a missed
// turn/completed is reconciled cleanly in production.
func TestCodexStaleTurnPipeReconcilesMissedCompletion(t *testing.T) {
	prevTurn, prevRecheck, prevProbe := assistantStaleTurn, assistantStaleRecheck, codexStaleProbeTimeout
	assistantStaleTurn = time.Minute
	assistantStaleRecheck = 10 * time.Millisecond
	codexStaleProbeTimeout = time.Second
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexStaleProbeTimeout = prevTurn, prevRecheck, prevProbe
	})

	n := assistantNode(t)
	p, c, server := newFakeCodex(t, n, t.TempDir())
	p.id = "codex-pipe-idle"
	p.mu.Lock()
	p.busy = true
	p.tasks, p.tasksObserved = []string{"finished background command"}, true
	p.born = time.Now().Add(-6 * time.Minute)
	p.lastOut.Store(int64(time.Minute)) // 5m quiet
	p.mu.Unlock()
	c.mu.Lock()
	c.threadID = p.id
	c.turnID = "turn-1"
	c.mu.Unlock()
	n.mu.Lock()
	n.processes.Register(p.id, "", p)
	n.mu.Unlock()

	server.mu.Lock()
	server.results["thread/read"] = map[string]any{
		"thread": map[string]any{
			"id": p.id, "status": map[string]any{"type": "idle"},
			"turns": []map[string]any{{"id": "turn-1", "status": "completed"}},
		},
	}
	server.results["thread/backgroundTerminals/list"] = map[string]any{"data": []any{}}
	server.mu.Unlock()

	beforeOut := p.lastOut.Load()
	n.reconcileStaleTurn(p)

	waitFor(t, "pipe codex stale turn cleared after thread/read reply", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy && p.tasksObserved && len(p.tasks) == 0 && p.tasksSyncDone == nil
	})
	if got := len(server.sent("thread/read")); got != 1 {
		t.Fatalf("expected 1 thread/read RPC over pipe, got %d", got)
	}
	if got := p.lastOut.Load(); got != beforeOut {
		t.Fatalf("thread/read RPC reply must not advance p.lastOut: before=%d after=%d", beforeOut, got)
	}
	if got := c.turn(); got != "" {
		t.Fatalf("expected c.turnID cleared, got %q", got)
	}
	if p.stopped.Load() || len(server.sent("turn/interrupt")) != 0 || len(server.sent("thread/backgroundTerminals/clean")) != 0 {
		t.Fatal("idle reconciliation took destructive action")
	}
}

func TestCodexStaleTurnPipeActiveRepliesKeepTheProcessWithoutResettingQuiet(t *testing.T) {
	prevTurn, prevRecheck, prevTimeout, prevProbe := assistantStaleTurn, assistantStaleRecheck, codexStaleTurnTimeout, codexStaleProbeTimeout
	assistantStaleTurn = time.Minute
	assistantStaleRecheck = 10 * time.Millisecond
	codexStaleTurnTimeout = 10 * time.Minute
	codexStaleProbeTimeout = 150 * time.Millisecond
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexStaleTurnTimeout, codexStaleProbeTimeout = prevTurn, prevRecheck, prevTimeout, prevProbe
	})

	n := assistantNode(t)
	p, c, server := newFakeCodex(t, n, t.TempDir())
	p.id = "codex-pipe-wedged"
	p.mu.Lock()
	p.busy = true
	p.born = time.Now().Add(-4 * time.Minute)
	p.lastOut.Store(int64(time.Minute)) // 3m quiet (> 1m stale probe, < 10m timeout)
	p.mu.Unlock()
	c.mu.Lock()
	c.threadID = p.id
	c.turnID = "turn-wedged"
	c.mu.Unlock()
	n.mu.Lock()
	n.processes.Register(p.id, "", p)
	n.mu.Unlock()

	server.mu.Lock()
	server.results["thread/read"] = map[string]any{
		"thread": map[string]any{
			"id": p.id, "status": map[string]any{"type": "active"},
			"turns": []map[string]any{{"id": "turn-wedged", "status": "inProgress"}},
		},
	}
	server.mu.Unlock()

	beforeOut := p.lastOut.Load()
	n.reconcileStaleTurn(p)

	waitFor(t, "first inProgress thread/read probe finishes", func() bool {
		if len(server.sent("thread/read")) < 1 {
			return false
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.staleProbing
	})
	if got := p.lastOut.Load(); got != beforeOut {
		t.Fatalf("inProgress thread/read RPC reply reset p.lastOut: before=%d after=%d", beforeOut, got)
	}
	p.mu.Lock()
	stillBusy := p.busy
	p.mu.Unlock()
	if !stillBusy {
		t.Fatal("inProgress turn below codexStaleTurnTimeout must remain busy")
	}

	// Now cross the hard inactivity ceiling and run the next watchdog cycle.
	codexStaleTurnTimeout = 2 * time.Minute
	p.mu.Lock()
	p.staleLooked = time.Time{}
	p.mu.Unlock()
	n.reconcileStaleTurn(p)

	waitFor(t, "active thread rechecked after timeout threshold", func() bool {
		if len(server.sent("thread/read")) != 2 {
			return false
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.staleProbing
	})
	if p.stopped.Load() || c.turn() != "turn-wedged" || len(server.sent("turn/interrupt")) != 0 {
		t.Fatal("watchdog stopped an active Codex thread")
	}
	if got := p.lastOut.Load(); got != beforeOut {
		t.Fatalf("thread/read RPC replies must not advance p.lastOut: before=%d after=%d", beforeOut, got)
	}
}

func TestCodexStaleTurnRejectsUnsafeRecycleEvidence(t *testing.T) {
	for _, test := range []struct {
		name      string
		thread    string
		inventory string
		cached    []string
		observed  bool
	}{
		{name: "running background terminal", inventory: `{"data":[{"command":"build"}]}`, cached: []string{"build"}, observed: true},
		{name: "empty cache but live terminal", inventory: `{"data":[{"command":"build"}]}`, observed: true},
		{name: "list times out", cached: []string{"build"}, observed: true},
		{name: "list returns null", inventory: `{"data":null}`},
		{name: "empty reply", thread: `{}`},
		{name: "null reply", thread: `null`},
		{name: "mismatched thread", thread: `{"thread":{"id":"other","status":{"type":"idle"},"turns":[]}}`},
		{name: "active thread with no active turns", thread: `{"thread":{"id":"codex-stale-1","status":{"type":"active"},"turns":[]}}`},
		{name: "waiting for approval", thread: `{"thread":{"id":"codex-stale-1","status":{"type":"active","activeFlags":["waitingOnApproval"]},"turns":[]}}`},
		{name: "waiting for input", thread: `{"thread":{"id":"codex-stale-1","status":{"type":"active","activeFlags":["waitingOnUserInput"]},"turns":[]}}`},
		{name: "live turn despite idle thread status", thread: `{"thread":{"id":"codex-stale-1","status":{"type":"idle"},"turns":[{"id":"turn-1","status":"inProgress"}]}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			n, p, conn := staleCodexNode(t, 15*time.Minute)
			p.tasks, p.tasksObserved = test.cached, test.observed
			var listCalls, interruptCalls atomic.Int32
			conn.writeMessage = func(frame []byte) error {
				var req codexMessage
				if err := json.Unmarshal(frame, &req); err != nil {
					return err
				}
				result := ""
				switch req.Method {
				case "thread/read":
					result = test.thread
				case "thread/backgroundTerminals/list":
					listCalls.Add(1)
					result = test.inventory
				default:
					interruptCalls.Add(1)
					return errors.New("watchdog attempted a destructive RPC")
				}
				if result == "" {
					return context.DeadlineExceeded
				}
				conn.receive(codexMessage{ID: req.ID, Result: json.RawMessage(result)})
				return nil
			}
			n.probeStaleCodexTurn(p, staleCodexTurn{id: conn.turnID, out: p.lastOut.Load()})
			wantLists := int32(0)
			if test.thread == "" {
				wantLists = 1
			}
			if listCalls.Load() != wantLists || interruptCalls.Load() != 0 || p.stopped.Load() ||
				n.processes.Session(p.id) != p || !p.busy || conn.turn() != "turn-1" {
				t.Fatalf("unsafe evidence changed original turn: lists=%d want=%d destructive=%d stopped=%t busy=%t turn=%q",
					listCalls.Load(), wantLists, interruptCalls.Load(), p.stopped.Load(), p.busy, conn.turn())
			}
		})
	}
}

func TestCodexStaleTurnRecycleChecksOriginalProcess(t *testing.T) {
	n, p, conn := staleCodexNode(t, 15*time.Minute)
	p.tasksObserved = true
	requests := captureCodexTaskRequests(conn)
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.recycleQuietCodexTurn(p, staleCodexTurn{id: conn.turn(), out: p.lastOut.Load()})
	}()
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	replacement := &assistantProc{id: p.id}
	n.mu.Lock()
	n.processes.Register(p.id, "", replacement)
	n.mu.Unlock()
	conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[]}`)})
	awaitCodexTaskSync(t, done)
	if n.processes.Session(p.id) != replacement || p.stopped.Load() || replacement.stopped.Load() {
		t.Fatal("watchdog stopped a process after the original was replaced")
	}
}

func TestCodexReceiveUpdatesLastOutOnlyForCurrentMainTurn(t *testing.T) {
	_, p, c := staleCodexNode(t, 20*time.Minute)
	beforeOut := p.lastOut.Load()

	// Pure JSON-RPC reply frame (Method == "") must NOT advance p.lastOut.
	ch := make(chan codexReply, 1)
	c.mu.Lock()
	c.pending[42] = ch
	c.mu.Unlock()
	c.receive(codexMessage{ID: json.RawMessage(`42`), Result: json.RawMessage(`{}`)})
	select {
	case <-ch:
	default:
		t.Fatal("expected pending reply channel to receive RPC response")
	}
	if got := p.lastOut.Load(); got != beforeOut {
		t.Fatalf("JSON-RPC reply frame must not advance p.lastOut: before=%d after=%d", beforeOut, got)
	}
	if p.quiet() < 10*time.Minute {
		t.Fatalf("expected quiet >= 10m after reply frame, got %s", p.quiet())
	}

	for _, test := range []struct {
		name, thread, turn string
		advances           bool
	}{
		{name: "subagent thread", thread: "subagent", turn: c.turnID},
		{name: "old turn", thread: p.id, turn: "old-turn"},
		{name: "unknown thread", turn: c.turnID},
		{name: "thread only", thread: p.id},
		{name: "current main turn", thread: p.id, turn: c.turnID, advances: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			params, err := json.Marshal(map[string]string{"threadId": test.thread, "turnId": test.turn, "delta": "thinking"})
			if err != nil {
				t.Fatal(err)
			}
			p.lastOut.Store(beforeOut)
			c.receive(codexMessage{Method: "item/reasoning/textDelta", Params: params})
			if changed := p.lastOut.Load() != beforeOut; changed != test.advances {
				t.Fatalf("notification advanced last output = %t, want %t", changed, test.advances)
			}
			p.lastOut.Store(beforeOut)
			c.onMessage = func(codexMessage) {}
			c.receive(codexMessage{ID: json.RawMessage(`7`), Method: "item/commandExecution/requestApproval", Params: params})
			c.onMessage = nil
			if changed := p.lastOut.Load() != beforeOut; changed != test.advances {
				t.Fatalf("request advanced last output = %t, want %t", changed, test.advances)
			}
		})
	}
}
