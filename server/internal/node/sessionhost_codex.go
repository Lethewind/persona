package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// The Codex and TRAE CLI app-server runtime adapter of the stdio session host (docs/operations/node-update.md
// "Session host handover"). With runner hosting on, spawnAssistantAppServer starts the app-server in a runner
// (prepareCodexRunner) instead of as the node's child, and a hot exit hands the conversation to the next node
// process through the one handover state machine like a headless Claude one; this file is what the runtime adds:
//
//   - The runner is named by the process key (proc-<hex>), the key the app-server's persona MCP server reports, because a
//     new conversation has no id until thread/start answers and a runner cannot be renamed. The conversation's session id
//     travels in the adapter state (codexHandover.Proc.Conv); runnerEntrySession maps a snapshot entry to it.
//   - The adapter state is the session's process record (the one a Claude conversation carries) plus the JSON-RPC state
//     the app-server shares with its client: thread and turn ids, the next request id and the ids of the requests it has
//     not answered yet, and every request of its own the node has not answered (an approval, a question) with when it
//     expires (codexProtocolLedger).
//   - The node that takes the session over numbers its requests above every id the earlier one used, so a late answer
//     to one of those is never taken for an answer to a new one, and asks each unanswered approval again under the same
//     interaction id and its original expiry (resumeCodexAsk): the hub keeps one card, and a disconnect never answers it.
//   - Inputs go on numbered above what the runner already wrote (runnerInputs, keyed by the runner name), so nothing
//     the handover replays reaches the app-server twice.

// Runtime name of a runner-hosted Codex app-server conversation (runnerProcess.runtime, the runner's metadata).
const runnerRuntimeCodex = "codex"

// codexHandoverVersion is the version of codexHandover; a node refuses adapter state of a version it does not know.
const codexHandoverVersion = 1

func init() {
	runnerRuntimes[runnerRuntimeCodex] = codexRunner{agent: runnerRuntimeCodex}
	// traex: hand over old live sessions only; assistant_start.go and assistant_codex_spawn.go still refuse new starts.
	runnerRuntimes[traexAgent] = codexRunner{agent: traexAgent}
}

// codexPendingAsk is one request of the app-server's own (an approval, a question) the node has not answered yet.
type codexPendingAsk struct {
	ID        json.RawMessage `json:"id"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params,omitempty"`
	ExpiresAt time.Time       `json:"expires_at"`
}

// codexHandover is a runner-hosted app-server conversation's adapter state (sessionhost.Hosted.AdapterBlob). It holds no
// credentials: gate leases are keys of local proxy addresses the app-server already holds in its environment.
type codexHandover struct {
	Version int    `json:"v"`
	Agent   string `json:"agent"`
	// Proc is the session's process state, as a headless Claude conversation carries it; Proc.Conv is its session id.
	Proc runnerRecord `json:"proc"`
	// Key is the process key: the runner's name and the session its persona MCP server reports until the thread exists.
	Key          string `json:"key"`
	MemDir       string `json:"mem_dir,omitempty"`
	ResumeHome   string `json:"resume_home,omitempty"`
	ResumeThread string `json:"resume_thread,omitempty"`
	ResumePath   string `json:"resume_path,omitempty"`
	ThreadID     string `json:"thread_id"`
	ThreadPath   string `json:"thread_path,omitempty"`
	TurnID       string `json:"turn_id,omitempty"`
	EndedTurnID  string `json:"ended_turn_id,omitempty"`
	Interrupted  bool   `json:"turn_interrupted,omitempty"`
	// NextID is the last request id the node used; Pending the ids of those the app-server has not answered.
	NextID      int64               `json:"next_id"`
	Pending     []int64             `json:"pending,omitempty"`
	Asks        []codexPendingAsk   `json:"asks,omitempty"`
	Files       map[string][]string `json:"files,omitempty"`
	SpeedModel  string              `json:"speed_model,omitempty"`
	ServiceTier string              `json:"service_tier,omitempty"`
	RefuseAsks  bool                `json:"refuse_asks,omitempty"`
}

// codexProtocolLedger keeps what codexConn itself does not: the method, parameters and expiry of every request of the
// app-server's own that the node has not answered, from the moment it is read until an answer to it was written.
type codexProtocolLedger struct {
	mu   sync.Mutex
	asks map[string]codexPendingAsk // by the request's raw id, as codexConn.asks
}

// codexLedgers is the ledger of each codexConn that has one (trackCodexProtocol), until its process ended or was
// handed over.
var codexLedgers sync.Map // *codexConn -> *codexProtocolLedger

func (l *codexProtocolLedger) asked(a codexPendingAsk) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asks[string(a.ID)] = a
}

// wrote notes a line the node wrote to the app-server: an answer (an id, no method) settles that request.
func (l *codexProtocolLedger) wrote(line []byte) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(line, &m) != nil || m.Method != "" || len(m.ID) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.asks, string(m.ID))
}

// pending is every unanswered request, ordered by id.
func (l *codexProtocolLedger) pending() []codexPendingAsk {
	l.mu.Lock()
	defer l.mu.Unlock()
	keys := slices.Sorted(maps.Keys(l.asks))
	out := make([]codexPendingAsk, 0, len(keys))
	for _, k := range keys {
		out = append(out, l.asks[k])
	}
	return out
}

// trackCodexProtocol keeps c's ledger: requests of the app-server's own are noted as they are read, before they are
// served, and settled once their answer was written. Everything else is dispatched as codexConn.receive does.
func trackCodexProtocol(c *codexConn) *codexProtocolLedger {
	l := &codexProtocolLedger{asks: map[string]codexPendingAsk{}}
	codexLedgers.Store(c, l)
	c.writeMessage = func(b []byte) error {
		if err := c.p.write(b); err != nil {
			return err
		}
		l.wrote(b)
		return nil
	}
	c.onMessage = func(m codexMessage) {
		switch {
		case m.Method != "" && len(m.ID) > 0:
			l.asked(codexPendingAsk{ID: m.ID, Method: m.Method, Params: m.Params, ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC()})
			c.serve(m)
		case m.Method != "":
			c.notification(m.Method, m.Params)
		}
	}
	return l
}

// forgetCodexLedger drops c's ledger once its process ended.
func forgetCodexLedger(c *codexConn) { codexLedgers.Delete(c) }

func codexLedgerOf(c *codexConn) *codexProtocolLedger {
	if l, ok := codexLedgers.Load(c); ok {
		return l.(*codexProtocolLedger)
	}
	return nil
}

// resumeCodexAsk asks an approval or question the earlier node process had not answered again, as codexConn.serve does,
// but waiting no longer than its original expiry: the interaction id is derived from the request, so the hub sees the
// same card, and one that expired during the handover is answered the way an expired wait is.
func (c *codexConn) resumeCodexAsk(l *codexProtocolLedger, a codexPendingAsk) {
	if l != nil {
		l.asked(a)
	}
	ctx, cancel := context.WithDeadline(context.Background(), a.ExpiresAt)
	key := string(a.ID)
	c.mu.Lock()
	if c.refuseAsks {
		c.mu.Unlock()
		c.replyError(a.ID, -32000, "codex app-server is stopping")
		cancel()
		return
	}
	c.asks[key] = cancel
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.asks, key)
			c.mu.Unlock()
			cancel()
		}()
		result, err := c.decide(ctx, a.Method, a.Params)
		if err != nil {
			c.replyError(a.ID, -32601, err.Error())
			return
		}
		c.reply(a.ID, result)
	}()
}

// prepareCodexRunner starts the runner an app-server conversation runs in, named by its process key, with a gate
// forwarder: the app-server reaches the gate proxy through the runner, so its addresses survive this node process.
func (n *Node) prepareCodexRunner(key, id, agent string) (*runnerProcess, error) {
	slot := key
	if id != "" {
		slot = appServerRunnerSlot(n.dir, id)
	}
	process, err := n.prepareRunnerProcess(context.Background(), key, slot, runnerproto.Resources{}, true)
	if err != nil {
		return nil, err
	}
	process.runtime = agent
	return process, nil
}

// appServerRunnerSlot scopes a session's stable slot to its node data directory.
func appServerRunnerSlot(dataDir, session string) string { return dataDir + "\x00" + session }

// codexRunnerRetire is the retire hook of a runner-hosted app-server conversation: the periodic handover record of a
// runner-hosted conversation is written under its session id (recordRunners), which the conversation only gets once
// its thread exists, so the record removed is the one of the session id the process has when its runner ends.
func codexRunnerRetire(dataDir string, proc *atomic.Pointer[assistantProc]) func() {
	return func() {
		p := proc.Load()
		if p == nil {
			return
		}
		p.mu.Lock()
		id := p.id
		p.mu.Unlock()
		if id != "" {
			retireRunnerRecord(dataDir, id)
		}
	}
}

// gateProxyAddr is the gate proxy's local listener address ("" when it does not listen): the gate addresses a runner
// forwards are the ones on it (runnerGateEnv).
func (n *Node) gateProxyAddr() string {
	gp := n.gates()
	gp.mu.Lock()
	defer gp.mu.Unlock()
	if gp.ln == nil {
		return ""
	}
	return gp.ln.Addr().String()
}

// runnerEntrySession is the conversation a handover entry serves: an app-server conversation's runner is named by its
// process key, so its session id is the one in its adapter state; every other runner is named by its conversation.
func runnerEntrySession(e sessionhost.Hosted) string {
	if _, ok := runnerRuntimes[e.Runtime].(codexRunner); ok {
		var h codexHandover
		if json.Unmarshal(e.AdapterBlob, &h) == nil && h.Proc.Conv != "" {
			return h.Proc.Conv
		}
	}
	return string(e.Conv)
}

// codexRunner hands a runner-hosted Codex app-server conversation over.
type codexRunner struct {
	agent string
}

var _ runnerRuntime = codexRunner{}

// spawn starts a conversation's app-server: in a runner with runner hosting on, as the node's child otherwise
// (spawnAssistantAppServer). mode is the thread's starting permission mode ("" for the conversation's own).
func (r codexRunner) spawn(n *Node, id, cwd, launcher string, resume, spare bool, mode string, options ...modelExecution) (*assistantProc, error) {
	return n.spawnAssistantAppServer(r.agent, id, cwd, launcher, resume, spare, mode, options...)
}

func (r codexRunner) handOff(_ string, p *assistantProc, cursor uint64, gp runnerLeases) ([]byte, error) {
	c := p.cx
	if c == nil || p.runner == nil {
		return nil, errors.New("not an app-server conversation")
	}
	if p.agent != r.agent {
		return nil, fmt.Errorf("a %s conversation in a %s runner", p.agent, r.agent)
	}
	h := codexHandover{Version: codexHandoverVersion, Agent: r.agent, Proc: p.snapshot(cursor, gp), Key: c.key, MemDir: c.memDir,
		ResumeHome: c.resumeSource.home, ResumeThread: c.resumeSource.thread, ResumePath: c.resumeSource.path}
	if h.Proc.Conv == "" {
		return nil, errors.New("the conversation has no session id yet")
	}
	if l := codexLedgerOf(c); l != nil {
		h.Asks = l.pending()
	}
	c.mu.Lock()
	h.ThreadID, h.TurnID, h.EndedTurnID = c.threadID, c.turnID, c.endedTurnID
	h.NextID = c.nextID
	h.Pending = slices.Sorted(maps.Keys(c.pending))
	h.Files = maps.Clone(c.files)
	h.SpeedModel, h.ServiceTier, h.RefuseAsks = c.speedModel, c.serviceTier, c.refuseAsks
	c.mu.Unlock()
	p.mu.Lock()
	h.Interrupted = p.turnInterrupted
	p.mu.Unlock()
	if h.ThreadID == "" {
		return nil, errors.New("the conversation has no thread yet")
	}
	if o := p.owner.Load(); o != nil {
		o.mu.Lock()
		h.ThreadPath = o.paths[h.Proc.Conv]
		o.mu.Unlock()
	}
	// The ledger goes with the state: nothing of this process answers for the conversation any more.
	forgetCodexLedger(c)
	return json.Marshal(h)
}

// restore listens on the runner's gate socket again at the same path, restores its gate addresses, and rebuilds the
// conversation's process and its app-server connection around the attached runner from the adapter state, then asks
// the approvals the earlier process had not answered again.
func (r codexRunner) restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) (*assistantProc, error) {
	var h codexHandover
	if err := json.Unmarshal(entry.AdapterBlob, &h); err != nil {
		return nil, fmt.Errorf("adapter state: %w", err)
	}
	switch {
	case h.Version != codexHandoverVersion:
		return nil, fmt.Errorf("adapter state version %d", h.Version)
	case h.Agent != r.agent || entry.Runtime != r.agent:
		return nil, errors.New("adapter state names another runtime")
	case h.Key == "" || string(entry.Conv) != h.Key:
		return nil, errors.New("adapter state names another runner")
	case h.Proc.Conv == "" || h.ThreadID == "":
		return nil, errors.New("adapter state names no conversation")
	}
	name, rec, id := string(entry.Conv), h.Proc, h.Proc.Conv
	runner := &runnerProcess{conv: name, runtime: entry.Runtime}
	if err := runnerSlots.acquireRunnerSlot(ctx, appServerRunnerSlot(n.dir, id), runner); err != nil {
		return nil, err
	}
	release := func() { runnerSlots.release(runner) }
	cleanup := release
	releaseGates := func() {}
	if rec.Gate {
		if err := noderunner.ReleaseGate(ctx, n.dir, name); err != nil {
			release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		_, closeGate, err := n.runnerGateSocket(name)
		if err != nil {
			release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		cleanup = func() { closeGate(); release() }
		if len(rec.Leases) > 0 {
			if releaseGates, err = n.gates().restoreLeases(id, rec.Leases); err != nil {
				cleanup()
				return nil, fmt.Errorf("gate addresses: %w", err)
			}
		}
	}
	client, meta := s.client, s.meta
	// Inputs go on numbered above what the runner already wrote to the app-server, whichever node wrote them.
	runnerInputs.Restore(entry.Conv, max(entry.InSeq, client.InSeq()))
	var proc atomic.Pointer[assistantProc]
	runner.cleanup = cleanup
	runner.retire = codexRunnerRetire(n.dir, &proc)
	if rec.Gate {
		runner.ends.GateBase = "adopted" // the forwarder lives in the runner; only "has a gate" matters here
	}
	cmd := &exec.Cmd{Dir: rec.Cwd}
	if meta.ChildPID > 1 && (meta.ChildStartTime != "" || procStartMark(os.Getpid()) == "") {
		cmd.Process, _ = os.FindProcess(meta.ChildPID)
	}
	rec.Model.SupervisionRole = rec.SupervisionRole
	p := &assistantProc{runner: runner, id: id, agent: r.agent, launcher: rec.Launcher, cwd: rec.Cwd, cmd: cmd, stdin: runner,
		exited: make(chan struct{}), exitDone: make(chan struct{}), stderrDone: make(chan struct{}), born: rec.Born, lastActive: rec.LastActive, parentTextAt: rec.ParentTextAt,
		mode: rec.Mode, effort: rec.Effort, canBypass: rec.CanBypass, model: rec.Model, fingerprint: rec.Fingerprint, procKey: rec.ProcKey,
		instructions: rec.Instructions, catalogDigest: rec.CatalogDigest, personaMCPOnly: rec.PersonaMCPOnly, codexRoutine: rec.CodexRoutine, categories: sessionCategoriesState{value: rec.Categories, known: rec.CategoriesSet},
		writeLaunchPolicy: rec.WritePolicy,
		guest:             rec.Guest, origin: rec.Origin, compactIdleAt: rec.CompactIdleAt, declaredWindow: rec.DeclaredWindow, endpoint: rec.Endpoint,
		busy: rec.Busy, finalMessage: rec.FinalMessage, context: rec.Context, tasks: slices.Clone(rec.Tasks), tasksObserved: rec.TasksObserved,
		turnInterrupted: h.Interrupted, pidStart: meta.ChildStartTime}
	if p.born.IsZero() {
		p.born = time.Now()
	}
	p.partial.WriteString(rec.Partial)
	proc.Store(p)
	files := h.Files
	if files == nil {
		files = map[string][]string{}
	}
	c := &codexConn{n: n, p: p, key: h.Key, memDir: h.MemDir, pending: map[int64]chan codexReply{}, asks: map[string]context.CancelFunc{},
		files: files, resumeSource: codexSource{home: h.ResumeHome, thread: h.ResumeThread, path: h.ResumePath},
		nextID: max(h.NextID, slices.Max(append([]int64{0}, h.Pending...))), threadID: h.ThreadID, turnID: h.TurnID, endedTurnID: h.EndedTurnID,
		speedModel: h.SpeedModel, serviceTier: h.ServiceTier, refuseAsks: h.RefuseAsks}
	p.cx = c
	ledger := trackCodexProtocol(c)
	runner.attach(client, meta, entry.OutSeq)
	if h.ThreadPath != "" {
		n.mu.Lock()
		n.paths[id] = h.ThreadPath
		if n.pathsAt == nil {
			n.pathsAt = map[string]time.Time{}
		}
		n.pathsAt[id] = time.Now()
		n.mu.Unlock()
	}
	n.bindOwner(p)
	liveAssistants.Store(p, struct{}{})
	go n.watchCodexStderr(p, r.agent, h.Key, runner.stderr)
	go c.read(runner.stdout)
	go n.watchCodexExit(p, c, h.Key, runner.wait, releaseGates)
	for _, a := range h.Asks {
		c.resumeCodexAsk(ledger, a)
	}
	if len(h.Pending) > 0 {
		n.logf("runner conv=%s: %d app-server request(s) of the earlier node unanswered: their late answers are dropped", short(id), len(h.Pending))
	}
	if r.agent == runnerRuntimeCodex {
		go c.loadSpeedModels(context.Background())
	}
	return p, nil
}
