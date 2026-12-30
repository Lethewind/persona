package assistant

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

type CodexConn struct {
	p                                    *Process
	visitorID                            string // prebound tool identity until this process exits
	key                                  string // what the persona MCP server reports as its session until the thread exists (resolveAssistantKey)
	memDir                               string // the assistant's memory, shared with Claude (codexMemoryPrompt)
	resumeHome, resumeThread, resumePath string
	nextID                               int64
	writeMessage                         func([]byte) error
	ended                                <-chan struct{}
	onMessage                            func(agentexec.CodexMessage) // nil for a process of the node's: its Connection hears
	// nameGates tells the gate proxy the thread's id once there is one: the process's addresses were opened before it
	// (assistantLarkEnvNamed). nil when the id was known at the start.
	nameGates     func(id string)
	queueRecovery QueueRecovery
	ledger        codexLedger
	queueCache    codexqueue.WireCache[*CodexConn]

	mu                  sync.Mutex
	policy              nodekit.CodexPolicy
	permissions         codex.ThreadPermissions
	configuredEffort    string
	pending             map[int64]chan codexReply
	asks                map[string]context.CancelFunc // server request id → the phone question waiting for it
	turnID              string                        // the turn running, "" when idle
	endedTurnID         string                        // the turn that already completed; its late started is not a new turn
	sendNowDoubt        *codexSendNowDoubt            // a steer or its subsequent queue removal is unconfirmed
	checklist           codexdaemon.Checklist
	boundaryHookHash    string
	boundaryApprovals   map[string]codexBoundaryApproval
	files               map[string][]string // fileChange item id → paths, for the approval card
	refuseAsks          bool                // role-change detach: deny late server asks instead of registering them
	sampleUnsupported   bool                // app-server returned method_not_found/unsupported for thread/sample (#49310), guarded by mu
	closed              bool
	threadID            string
	title               *nodekit.CodexThreadTitle // only on a native Codex thread/start
	speedModel          string
	serviceTier         string
	serviceTierRevision uint64
	models              map[string]agentexec.CodexModelEfforts
	loop                CodexCompactionLoop // the running turn's compactions that made no room (#10278)
	startup             mcpcatalog.CodexStartup
}

// codexReply is the app-server's answer to one request.
type codexReply struct {
	result json.RawMessage
	err    *nodekit.CodexError
}

// NewCodexConn is p's connection to its app-server. nameGates is nil when p's id was known at the start.
func NewCodexConn(p *Process, l agentexec.CodexLink, nameGates func(id string)) *CodexConn {
	c := &CodexConn{p: p, key: l.Key, visitorID: string(l.VisitorID), memDir: l.MemDir, pending: map[int64]chan codexReply{}, asks: map[string]context.CancelFunc{},
		files: ownFiles(l.Files), resumeHome: l.ResumeHome, resumeThread: l.ResumeThread, resumePath: l.ResumePath, nameGates: nameGates,
		nextID: l.NextID, threadID: l.Thread, turnID: l.Turn, endedTurnID: l.EndedTurn,
		speedModel: l.SpeedModel, serviceTier: l.ServiceTier, refuseAsks: l.RefuseAsks}
	if c.files == nil {
		c.files = map[string][]string{}
	}
	if l.SendNowSubmission != "" {
		c.sendNowDoubt = &codexSendNowDoubt{steerUnknown: l.SendNowUnknown, submissionID: l.SendNowSubmission, clientMsgID: l.SendNowMessage}
	}
	c.writeMessage = func(b []byte) error {
		if c.ledger.Stale(b) {
			return nil
		}
		if err := p.Write(b); err != nil {
			return err
		}
		c.ledger.Wrote(b)
		return nil
	}
	if l.Thread != "" {
		// A runner handoff carries the thread, but no queue snapshot.
		c.queueCache.BeginThread(p.ID(), true)
	}
	p.connect(c)
	return c
}

// ownFiles is a copy of files that shares no path list with it.
func ownFiles(files map[string][]string) map[string][]string {
	files = maps.Clone(files)
	for item, paths := range files {
		files[item] = slices.Clone(paths)
	}
	return files
}

// Only an acknowledged steer permits retrying queue removal (#44285).
// A lost steer response permits neither another steer nor a delete.
type codexSendNowDoubt struct {
	steerUnknown bool
	submissionID string
	clientMsgID  string
}

func (c *CodexConn) Send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if c.writeMessage != nil {
		return c.writeMessage(b)
	}
	return c.p.Write(b)
}

// Call sends a request and waits for its response (or the process ending, or ctx).
func (c *CodexConn) Call(ctx context.Context, method string, params any, out any) error {
	return c.CallWithID(ctx, method, params, out, nil)
}

func (c *CodexConn) Reply(id json.RawMessage, result any) error {
	return c.Send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (c *CodexConn) ReplyError(id json.RawMessage, code int, msg string) {
	_ = c.Send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
}

// Process is the one c talks to, nil for a connection to a server that is no process of the node's.
func (c *CodexConn) Process() *Process { return c.p }

// DropAsks cancels the waiting server requests with the given raw ids.
func (c *CodexConn) DropAsks(ids []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		if cancel := c.asks[id]; cancel != nil {
			cancel()
		}
	}
}

// MainCodexQuestions is the private app-server connection when p is the main-chat Codex process that owns its
// async questions; nil for guests, visitors, inbox origins, retired or non-main models and connections that are gone.
func (p *Process) MainCodexQuestions() *CodexConn {
	if p == nil || p.start.Agent != "codex" || p.cx == nil ||
		p.start.Guest || p.start.Visitor || p.from == "inbox" ||
		!p.Attributable() || p.Retiring() {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.model.IsMain {
		return nil
	}
	return p.cx
}

// StartedWith is what c was started with and cannot change: its keys and the source of its resume.
func (c *CodexConn) StartedWith() agentexec.CodexLink {
	return agentexec.CodexLink{Key: c.key, VisitorID: agentexec.VisitorID(c.visitorID), MemDir: c.memDir,
		ResumeHome: c.resumeHome, ResumeThread: c.resumeThread, ResumePath: c.resumePath}
}

// Stands is c at one moment as the next node's connection begins from it, and the requests still without an answer.
func (c *CodexConn) Stands() (link agentexec.CodexLink, pending []int64) {
	link = c.StartedWith()
	c.mu.Lock()
	defer c.mu.Unlock()
	link.Thread, link.Turn, link.EndedTurn, link.NextID = c.threadID, c.turnID, c.endedTurnID, c.nextID
	link.Files, link.SpeedModel, link.ServiceTier, link.RefuseAsks = ownFiles(c.files), c.speedModel, c.serviceTier, c.refuseAsks
	if c.sendNowDoubt != nil {
		link.SendNowSubmission, link.SendNowMessage, link.SendNowUnknown = c.sendNowDoubt.submissionID, c.sendNowDoubt.clientMsgID, c.sendNowDoubt.steerUnknown
	}
	return link, slices.Sorted(maps.Keys(c.pending))
}

// NewCodexWire is a connection to an app-server that is no process of the node's: write sends a frame, ended closes with it.
func NewCodexWire(ended <-chan struct{}, write func([]byte) error, onMessage func(agentexec.CodexMessage)) *CodexConn {
	return &CodexConn{pending: map[int64]chan codexReply{}, ended: ended, writeMessage: write, onMessage: onMessage}
}

// Lost: the app-server is gone. Nothing is sent any more.
func (c *CodexConn) Lost() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.queueCache.Retire()
}

// Exited is lost for a process of the node's: nobody waits for an answer of the phone's any more either.
func (c *CodexConn) Exited() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for _, cancel := range c.asks {
		cancel()
	}
	c.HandedOver()
}

// Usable is the thread and turn c is on; open: the app-server runs and is not being let go.
func (c *CodexConn) Usable() (thread, turn string, open bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threadID, c.turnID, !c.closed && !c.refuseAsks
}

// Proof is the policy Codex confirmed for the turn that runs; holds: a turn that has not ended runs on an open connection.
func (c *CodexConn) Proof() (policy nodekit.CodexPolicy, thread, turn string, holds bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.policy, c.threadID, c.turnID, !c.closed && !c.refuseAsks && c.turnID != c.endedTurnID
}

// Inventory is c for a look at what an update would end: the thread and turn, the questions asked, and whether it is gone.
func (c *CodexConn) Inventory() (thread, turn string, asks int, closed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threadID, c.turnID, len(c.asks), c.closed
}

// Thread is the thread c is on, "" before it has one; model is what it runs on.
func (c *CodexConn) Thread() (id, model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threadID, c.speedModel
}

// Plan is the checklist of c's thread.
func (c *CodexConn) Plan() (checklist codexdaemon.Checklist, thread string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.checklist, c.threadID
}

// ChangedFiles are the paths a file change item is about.
func (c *CodexConn) ChangedFiles(item string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.files[item]...)
}

// TellGates gives the gate proxy the id of a conversation that had none at the start.
func (c *CodexConn) TellGates(id string) {
	if c.nameGates != nil {
		c.nameGates(id)
	}
}

func (c *CodexConn) Turn() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.turnID
}
