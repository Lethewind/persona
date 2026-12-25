package node

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// The background supervisor's rounds (#7315, docs/assistant/unified-entry.md "Each round starts clean"). The manager
// marks a supervision message to the background supervisor as a round (assistant.send supervise_round). The node then
// stops the conversation's idle process and resumes it at the end of its first turn, `claude -p --resume <id>
// --resume-session-at <uuid>`, so the model reads the start brief and this round, not every round before it. The
// conversation id, its file and its row stay the same: Claude Code appends the round to the same file as a branch from
// that line, which the transcript reader keeps in view (transcript/branch.go), and a later plain --resume (the owner
// writing there) continues the latest round. The round's process gets only the tools supervision uses: Persona's own
// MCP server, told PERSONA_TOOL_SET=supervise (the manager narrows the list it gives), and the built-ins
// roundBuiltinTools.
//
// Every assistant.send says which tool set it needs: supervise_round asks for the round's, and its absence (the owner's
// message, a supervision message once assistant.background_supervisor_keeps_context is on, a manager from before
// #7315) for every tool. A round's process that has settled (not working, workingLocked, and silent for
// assistantSettle) when a message needing every tool comes is replaced by a plain --resume with every tool and no round
// state, so it is compacted when idle again (stopSettled; a fresh round stops the process the same way). Replacing one
// still working (a turn, one Claude Code started, background tasks, a compaction, a message it queued or has not
// reported on yet) would lose that work, so there is no second queue at the node: a round's process reports itself
// working until it settled (assistantSessions), and the manager keeps its supervision messages in its persisted relay
// queue meanwhile. A message that needs every tool and comes anyway (the owner's, a relay racing the row) while the
// process runs a turn waits for that turn, up to roundTurnWait (30 s), inside its send and holding the conversation's
// locks, then goes into a plain resume with every tool (awaitRoundTurn); a Stop meanwhile ends the round at once and the
// message goes in once that process exited (stopAwaited). Past the wait, with only background tasks running, or as Claude Code begins a turn of
// its own after the wait looked, the message goes into the working process as Claude Code queues it (the owner's
// preempting a background round, as assistant/owner_preempt.go says) and runs once on the round's tools; the process is
// then marked to retire and is let go once it settled (roundSettled), so the next message starts a process with every
// tool.
//
// --resume-session-at is a print-mode flag Claude Code does not document. It is used only where it was measured: Claude
// Code (not Codex, an agent runtime or a guest), roundMinClaude or later, an idle
// process with no background tasks, and an anchor found on the transcript's latest chain (roundAnchor). Anything else
// sends as before and says why in the answer (context "kept"); a round whose process does not start is sent once more
// as before. A round's process has started when it prints its init (readAssistant): one that refuses the anchor prints
// only a result with no turn and exits 1.

// The answer's context: the round started from the first turn (fresh), or went in as before (kept), and why.
const (
	roundFresh          = nodeassistant.W123RoundFresh
	roundKept           = nodeassistant.W123RoundKept
	roundWhyBusy        = nodeassistant.W123RoundWhyBusy
	roundWhyUnsupported = nodeassistant.W123RoundWhyUnsupported
	roundWhyNoAnchor    = nodeassistant.W123RoundWhyNoAnchor
	roundWhyStartFailed = nodeassistant.W123RoundWhyStartFailed
)

// roundMinClaude is the first Claude Code --resume-session-at was measured on (2.1.322); older ones keep the context.
var roundMinClaude = nodeassistant.W123RoundMinClaude

// roundBuiltinTools are a round's built-in tools: what supervision uses (reading evidence, gh in Bash, a skill), none of
// the others the assistant gets (assistantBuiltinTools), and ToolSearch, which --tools filters too: with nothing
// deferred Claude Code lists no ToolSearch (measured on 2.1.322, where leaving it out added a DeferredToolPlaceholder
// tool instead), and a Persona tool the manager defers can still be loaded (#5839).
const roundBuiltinTools = nodeassistant.W123RoundBuiltinTools

// roundToolSet names the round's tool set to the manager (PERSONA_TOOL_SET, mcp.tools tool_set).
const roundToolSet = nodeassistant.W123RoundToolSet

// spawnRound is how a process starts for a round or a pending assistant rewind: resumed at anchor, with tool set
// toolSet. When rewind is true, the process is a normal full-tool conversation resuming at a rewind anchor (fail-closed
// on anchor rejection, never a supervision round). The zero value is an ordinary start, with every tool.
type spawnRound struct {
	anchor, toolSet string
	rewind          bool
}

// roundResult is what became of a round asked for by one assistant.send, for its answer.
type roundResult struct {
	mu      sync.Mutex
	context string // roundFresh or roundKept
	why     string
	bytes   int64 // the transcript's size when the round was decided (the manager replaces an outgrown one)
	decided bool  // false while nothing was decided (the send did not run)
}

type roundKey struct{}

// withSuperviseRound marks ctx as an assistant.send of a round, with what becomes of it.
func withSuperviseRound(ctx context.Context) (context.Context, *roundResult) {
	r := &roundResult{}
	return context.WithValue(ctx, roundKey{}, r), r
}

// superviseRoundFrom is the round ctx's send was asked for, nil for any other send.
func superviseRoundFrom(ctx context.Context) *roundResult {
	r, _ := ctx.Value(roundKey{}).(*roundResult)
	return r
}

func (r *roundResult) set(context, why string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.context, r.why, r.decided = context, why, true
	r.mu.Unlock()
}

// keptBusy: the round goes in as before because the conversation's process works (roundWhyBusy), so it joins that
// process (assistantSend).
func (r *roundResult) keptBusy() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.decided && r.context == roundKept && r.why == roundWhyBusy
}

func (r *roundResult) sized(n int64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.bytes = n
	r.mu.Unlock()
}

// answer puts the round's outcome on the send's answer: context, why when it was kept, the transcript's size. Nothing
// when no round was asked for or the send did not run (the same once_id asked again).
func (r *roundResult) answer(out map[string]any) map[string]any {
	if r == nil {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.decided {
		return out
	}
	out["context"] = r.context
	if r.why != "" {
		out["why"] = r.why
	}
	if r.bytes > 0 {
		out["transcript_bytes"] = r.bytes
	}
	return out
}

// superviseRound decides how the round r for conversation id goes in: from its first turn (a spawnRound with the anchor,
// after which the caller stops p, if any, once it settled, and starts anew) or as before (the zero spawnRound, r says why). p is the
// conversation's process (nil for none), agent the launcher's kind and guest whether it is a guest conversation.
func (n *Node) superviseRound(ctx context.Context, r *roundResult, id string, p *assistantProc, agent string, guest bool) spawnRound {
	var proc nodeassistant.W123RoundProc
	if p != nil {
		proc = w123RoundProc{p}
	}
	out := nodeassistant.W123RoundSupervise(ctx, w123RoundDeps{n}, w123RoundOutcome{r}, id, proc, agent, guest)
	return spawnRound{anchor: out.Anchor(), toolSet: out.ToolSet()}
}

// workingLocked: stopping the process now would lose something it runs or holds (p.mu held): a turn, a background
// task, a compaction (an idle one, or the user's, which sets no busy flag, assistant_compact.go), or a message Claude
// Code queued and has not started, or was written and Claude Code has said nothing of yet (its lifecycle lines may
// still wait in the pipe behind a turn's result, or Claude Code may not have read it). A turn's result clears busy
// before the queued message's turn starts (assistant_queue.go), and a new process would never get that message; once
// Claude Code says it started, the turn is busy (commandLifecycle), as is a turn Claude Code starts on its own from its
// init (readAssistant). A round goes in as before then (superviseRound), and so does a message that needs every tool
// (assistantSend).
func (p *assistantProc) workingLocked() bool {
	return nodeassistant.W123RoundWorkingLocked(w123RoundProc{p})
}

// onlyTerminalsLocked: all that keeps Codex process p working is its background terminals (p.mu held). They never wake
// the conversation, so a queued settings edit, which leaves them running, does not wait for them (#39558).
func (p *assistantProc) onlyTerminalsLocked() bool {
	return nodeassistant.W123RoundOnlyTerminalsLocked(w123RoundProc{p})
}

// workWord says, for a log line, what keeps p working (workingLocked): its turn, its background tasks, a compaction or
// a message Claude Code holds.
func (p *assistantProc) workWord() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return nodeassistant.W123RoundWorkWord(w123RoundProc{p})
}

// holdsLocked: Claude Code may hold message w, written to p (p.mu held): it said it queued it, or says what became of
// every message (lifecycle) and has said nothing of this one yet, for up to assistantInputKeep. One that never says
// anything (no command_lifecycle) holds none it did not queue.
func (p *assistantProc) holdsLocked(w assistantInput) bool {
	return w.queued || p.lifecycle && time.Since(w.at) <= nodeassistant.InputKeep
}

var assistantSettle atomic.Int64 // ns; 0 means time.Second (tests only: shortSettle; atomic as timers outlive a test)

// settleFor is the quiet period before a non-working process settles (1s default; Claude Code starts notification turns 7–26 ms after result).
func settleFor() time.Duration { return cmp.Or(time.Duration(assistantSettle.Load()), time.Second) }

// settledLocked: p is not working and printed nothing for assistantSettle (p.mu held). A round's process reports itself
// working until then (assistantSessions), so the manager keeps supervision messages for it in its relay queue
// (assistant/conversations.go drainRelays) until it settled.
func (p *assistantProc) settledLocked() bool {
	return nodeassistant.W123RoundSettledLocked(w123RoundClock{}, w123RoundProc{p})
}

// printed restarts p's quiet interval when it prints a line or the node sends a turn.
func (p *assistantProc) printed() {
	nodeassistant.W123RoundPrinted(w123RoundProc{p})
}

// lineRead notes that the reader is done with a line and back at the pipe (readAssistant): the quiet counts from now.
func (p *assistantProc) lineRead() {
	nodeassistant.W123RoundLineRead(w123RoundProc{p})
}

// quiet is the time since the latest send or output (including time spent reading the line), or since birth if neither
// has happened. It is zero while the reader is on a line, as a line behind it (a turn's init) is not read yet. The
// offset from born uses the monotonic clock so a wall-clock change cannot make a process look settled or unsettled.
func (p *assistantProc) quiet() time.Duration {
	return nodeassistant.W123RoundQuiet(w123RoundProc{p})
}

// stopSettled stops p, the conversation's process, once it settled, waiting up to assistantSettle for it; the caller
// holds the conversation's assistantLife lock, so no send starts a turn meanwhile. The last look and removal from
// the process directory are taken under n.mu and p.mu, which the reader takes to mark a turn Claude Code starts on its own
// (readAssistant), and both locks are released before p.stop() runs. True when p is stopped or had exited; false,
// with p left running, when it works by then, printed all along, is no longer the conversation's process, or ctx ended.
func (n *Node) stopSettled(ctx context.Context, p *assistantProc) bool {
	return nodeassistant.W123RoundStopSettled(ctx, w123RoundDeps{n}, w123RoundProc{p})
}

// settleSoon has p, a round's process that just printed a line, looked at once it may have settled (roundSettled).
func (n *Node) settleSoon(p *assistantProc) {
	nodeassistant.W123RoundSettleSoon(w123RoundDeps{n}, w123RoundProc{p})
}

// roundSettled looks at p, a round's process, until it settled: then its row goes to the manager as no longer working
// (assistantSessions), so a supervision message it kept back goes in now, and p, marked to retire, is let go, so the
// conversation's next message starts a process with every tool (assistantSend). Under the conversation's assistantLife
// lock, as a send replaces a process; stopSettled looks again.
func (n *Node) roundSettled(p *assistantProc) {
	nodeassistant.W123RoundSettled(context.Background(), w123RoundDeps{n}, w123RoundProc{p})
}

// roundTurnWait bounds how long a message that needs every tool waits for a round's process to end its turn
// (awaitRoundTurn) before it joins that process on the round's tools, as it did without the wait. The node's RPC carries
// no deadline: the hub waits 90 s for an app's message to a working row (hub/send.go sendWait) and the manager's drain
// 90 s (assistant/conversations.go drainRelays); after the wait come the settle second and the start (assistantStartWait),
// and a message sent right behind this one waits for all of it on the typing lock. A variable so tests can shorten it.
var roundTurnWait = 30 * time.Second

// awaitRoundTurn: a message that needs every tool came for p, a round's process: wait while p runs a turn (busy, a
// compaction, a message Claude Code holds), up to roundTurnWait, so the message goes into a plain resume with every tool
// once p settled (assistantSend, stopSettled) rather than into p on the round's tools. The caller holds the
// conversation's typing and assistantLife locks: messages sent after it wait behind it, in their order, and nothing
// starts a turn in p meanwhile. Not for background tasks alone (they may run for hours), nor once an earlier message
// went into p (retire): this one joins it behind that one. A recovery of p's turn that begins meanwhile is cancelled,
// as the message would have cancelled it had it come a moment later (assistantSend); a Stop ends p at once
// (assistantInterrupt), and the message goes in once p exited. A wait says in one log line how it ended and how long it
// took.
func (n *Node) awaitRoundTurn(ctx context.Context, p *assistantProc) {
	nodeassistant.W123RoundAwaitTurn(ctx, w123RoundDeps{n}, w123RoundProc{p})
}

// stopAwaited is a Stop for conversation id while a message waits for its round's process to end its turn
// (awaitRoundTurn): that process stops now, under its lock so the wait cannot end in between, and the message goes into
// a plain resume with every tool. True when it did; false leaves the Stop to go on as ever.
func (n *Node) stopAwaited(id string) bool {
	return nodeassistant.W123RoundStopAwaited(w123RoundDeps{n}, id)
}

// roundTranscript is what roundAnchor read in a transcript: the anchor ("" for none), the Claude Code version that wrote
// its last line, and its size.
type roundTranscript struct {
	anchor, version string
	size            int64
}

// roundLine is what roundAnchor reads of a line. The JSON DTO stays in the
// node package for the white-box tests that unmarshal transcript lines; the
// classification and ancestor walk live in node/assistant.
type roundLine struct {
	Type      string  `json:"type"`
	UUID      string  `json:"uuid"`
	Parent    *string `json:"parentUuid"`
	Sidechain bool    `json:"isSidechain"`
	Meta      bool    `json:"isMeta"`
	Summary   bool    `json:"isCompactSummary"`
	Version   string  `json:"version"`
	Message   *struct {
		StopReason string          `json:"stop_reason"`
		Content    json.RawMessage `json:"content"`
	} `json:"message"`
}

// prompt says the line is a message someone wrote to the conversation: a user line that is no tool result, meta line
// or compaction summary.
func (l roundLine) prompt() bool {
	var content json.RawMessage
	if l.Message != nil {
		content = l.Message.Content
	}
	return nodeassistant.RoundLinePrompt(l.Type, l.Sidechain, l.Meta, l.Summary, l.Message != nil, content)
}

// roundAnchor finds where a round resumes in the transcript at path; the pure
// parser and ancestor walk are in node/assistant.
func roundAnchor(path string) (roundTranscript, error) {
	parsed, err := nodeassistant.ParseRoundAnchor(path)
	if err != nil {
		return roundTranscript{}, err
	}
	return roundTranscript{anchor: parsed.Anchor(), version: parsed.Version(), size: parsed.Size()}, nil
}

// noteRoundFork records that a background supervision round for baseID produced a forked Claude session id forkID.
// The forked branch inherits the base session's assistant state so hooks and MCP calls retain assistant identity,
// and stays hidden from the ordinary Agents list.
func (n *Node) noteRoundFork(forkID, baseID string) {
	if forkID == "" || baseID == "" || forkID == baseID || !validID(forkID) {
		return
	}
	n.mu.Lock()
	if n.assistantState.roundForks == nil {
		n.assistantState.roundForks = map[string]string{}
	}
	already := n.assistantState.roundForks[forkID] == baseID
	n.assistantState.roundForks[forkID] = baseID
	p := n.processes.Session(baseID)
	n.mu.Unlock()
	if n.state != nil {
		cur, hasCur := n.state.get(forkID)
		if !hasCur || cur.RoundForkOf != baseID {
			st, _ := n.state.get(baseID)
			if p != nil && st.Cwd == "" {
				st.Cwd = p.cwd
			}
			if p != nil && st.Launcher == "" {
				st.Launcher = p.launcher
			}
			n.state.put(forkID, sessionState{
				Launcher:                st.Launcher,
				Cwd:                     st.Cwd,
				Model:                   st.Model,
				ModelFingerprint:        st.ModelFingerprint,
				ModelEffort:             st.ModelEffort,
				Origin:                  st.Origin,
				OriginKnown:             st.OriginKnown,
				ConfigDir:               st.ConfigDir,
				SupervisionInstructions: st.SupervisionInstructions,
				SupervisionRole:         st.SupervisionRole,
				StyleInstructions:       st.StyleInstructions,
				FollowsSetting:          st.FollowsSetting,
				AppMode:                 st.AppMode,
				AppModeExplicit:         st.AppModeExplicit,
				AppEffort:               st.AppEffort,
				StartedAt:               time.Now().UTC(),
				RoundForkOf:             baseID,
			})
		}
	}
	if !already {
		forgetOfflineScan()
		n.notifySessionsSoon()
	}
}

// roundForkParent returns the base background supervisor session id when id is a forked supervision round branch.
func (n *Node) roundForkParent(id string) string {
	if id == "" {
		return ""
	}
	n.mu.Lock()
	base := n.assistantState.roundForks[id]
	n.mu.Unlock()
	if base != "" {
		return base
	}
	if n.state != nil {
		if st, ok := n.state.get(id); ok && st.RoundForkOf != "" {
			return st.RoundForkOf
		}
	}
	return ""
}

// isRoundFork reports whether id is a forked background supervision round branch that should stay hidden from the
// ordinary session/Agents list.
func (n *Node) isRoundFork(id string) bool {
	return n.roundForkParent(id) != ""
}

// canonicalAssistantSession maps a forked background supervision round id back to its base supervisor id.
func (n *Node) canonicalAssistantSession(id string) string {
	if base := n.roundForkParent(id); base != "" {
		return base
	}
	return id
}

// w123RoundClock reads the test-overridable settle duration.
type w123RoundClock struct{}

func (w123RoundClock) SettleDuration() time.Duration { return settleFor() }

// w123RoundOutcome writes a round decision into the root answer sink.
type w123RoundOutcome struct{ r *roundResult }

func (o w123RoundOutcome) W123Set(context, why string) { o.r.set(context, why) }
func (o w123RoundOutcome) W123Size(bytes int64)        { o.r.sized(bytes) }

// w123RoundProc projects the root assistantProc onto the round lifecycle port.
// Lock/Unlock delegate to p.mu; field readers must be called under that lock.
type w123RoundProc struct{ p *assistantProc }

func (w w123RoundProc) Raw() any { return w.p }
func (w w123RoundProc) Lock()    { w.p.mu.Lock() }
func (w w123RoundProc) Unlock()  { w.p.mu.Unlock() }

func (w w123RoundProc) ID() string                  { return w.p.id }
func (w w123RoundProc) Alive() bool                 { return w.p.alive() }
func (w w123RoundProc) Agent() string               { return w.p.agent }
func (w w123RoundProc) ClaudeVersionLocked() string { return w.p.claudeVersion }
func (w w123RoundProc) Round() bool                 { return w.p.round }
func (w w123RoundProc) Born() time.Time             { return w.p.born }
func (w w123RoundProc) LastOut() int64              { return w.p.lastOut.Load() }
func (w w123RoundProc) Reading() int32              { return w.p.reading.Load() }
func (w w123RoundProc) SetLastOut(v int64)          { w.p.lastOut.Store(v) }
func (w w123RoundProc) AddReading(delta int32)      { w.p.reading.Add(delta) }

func (w w123RoundProc) BusyLocked() bool       { return w.p.busy }
func (w w123RoundProc) CompactingLocked() bool { return w.p.compacting }
func (w w123RoundProc) ManualLocked() bool     { return w.p.manual }
func (w w123RoundProc) TasksLocked() int       { return len(w.p.tasks) }
func (w w123RoundProc) ControlsLocked() int    { return len(w.p.controls) }
func (w w123RoundProc) WrittenAnyHeldLocked() bool {
	return slices.ContainsFunc(w.p.written, w.p.holdsLocked)
}
func (w w123RoundProc) RetireLocked() bool           { return w.p.retire }
func (w w123RoundProc) SettleArmedLocked() bool      { return w.p.settleArmed }
func (w w123RoundProc) SetSettleArmedLocked(v bool)  { w.p.settleArmed = v }
func (w w123RoundProc) AwaitedLocked() bool          { return w.p.awaited }
func (w w123RoundProc) SetAwaitedLocked(v bool)      { w.p.awaited = v }
func (w w123RoundProc) AwaitStoppedLocked() bool     { return w.p.awaitStopped }
func (w w123RoundProc) SetAwaitStoppedLocked(v bool) { w.p.awaitStopped = v }

func (w w123RoundProc) CodexBusyLocked() bool {
	if w.p.cx == nil {
		return false
	}
	w.p.cx.mu.Lock()
	defer w.p.cx.mu.Unlock()
	return w.p.cx.turnID != "" || len(w.p.cx.asks) > 0
}

func (w w123RoundProc) Exited() <-chan struct{} { return w.p.exited }
func (w w123RoundProc) Stop()                   { w.p.stop() }

func (w w123RoundProc) InvalidateTasksLocked() {
	if w.p.cx != nil {
		w.p.invalidateUpdateTasksLocked()
	}
}

func (w w123RoundProc) ForgetTaskInventoryLocked() { w.p.forgetTaskInventoryLocked() }

// w123RoundDeps adapts node tables, locks and lifecycle helpers to the port.
type w123RoundDeps struct{ n *Node }

func (d w123RoundDeps) SettleDuration() time.Duration { return settleFor() }
func (d w123RoundDeps) TurnWait() time.Duration       { return roundTurnWait }

func (d w123RoundDeps) Logf(format string, args ...any) {
	d.n.logf(format, args...)
}

func (d w123RoundDeps) HasRunningSubagent(id string) bool {
	return d.n.hasRunningSubagent(id)
}

func (d w123RoundDeps) LockNode()   { d.n.mu.Lock() }
func (d w123RoundDeps) UnlockNode() { d.n.mu.Unlock() }

func (d w123RoundDeps) HookActiveLocked(id string) bool {
	return d.n.hookFlights.active(id)
}

func (d w123RoundDeps) RecoveringLocked(id string) bool {
	return d.n.recoveryReg().Lookup(id) != nil
}

func (d w123RoundDeps) ProcessSessionLocked(id string, p nodeassistant.W123RoundProc) bool {
	return d.n.processes.Session(id) == p.Raw()
}

func (d w123RoundDeps) TakeAssistantLocked(id string) {
	d.n.takeAssistantLocked(id)
}

func (d w123RoundDeps) RetireAuthority(stop bool, p nodeassistant.W123RoundProc) {
	d.n.retireAuthority(stop, p.Raw().(*assistantProc), false)
}

func (d w123RoundDeps) ProcessSession(id string, p nodeassistant.W123RoundProc) bool {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	return d.n.processes.Session(id) == p.Raw()
}

func (d w123RoundDeps) SettleConversationEdit(p nodeassistant.W123RoundProc) {
	d.n.settleConversationEdit(p.Raw().(*assistantProc))
}

func (d w123RoundDeps) TakeLife(id string) func() {
	return d.n.assistantExec().Life().Take(id)
}

func (d w123RoundDeps) RememberTasks(id string, tasks []string) {
	d.n.rememberTasks(id, tasks)
}

func (d w123RoundDeps) NotifySessionsSoon() { d.n.notifySessionsSoon() }

func (d w123RoundDeps) ScheduleSettled(p nodeassistant.W123RoundProc, wait time.Duration) {
	pp := p.Raw().(*assistantProc)
	time.AfterFunc(wait, func() { pp.ownerOr(d.n).roundSettled(pp) })
}

func (d w123RoundDeps) CancelAssistantRecovery(id string) {
	d.n.cancelAssistantRecovery(id)
}

func (d w123RoundDeps) LocalSessionProc(id string) nodeassistant.W123RoundProc {
	if p := d.n.localSessionProc(id); p != nil {
		return w123RoundProc{p}
	}
	return nil
}

func (d w123RoundDeps) TranscriptPath(id string) string { return d.n.transcriptPath(id) }

func (d w123RoundDeps) ClaudeVersion(ctx context.Context) string {
	return d.n.claudeV.get(ctx)
}
