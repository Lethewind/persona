package node

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Headless Assistant conversation rewind (#18238).
//
// Claude Code assistant sessions rewind conversation context using print-mode
// `claude -p --resume <id> --resume-session-at <anchor_uuid>` (verified on >= 2.1.322, roundMinClaude).
// Between rewind and the next user message, the anchor and cut UUID are persisted in session record so a
// node restart never resurrects truncated turns and never drops --resume-session-at. Rewinding before
// the first user message (no predecessor anchor) sets PendingRewindReset so the next send starts fresh
// under the same conversation ID if the manager did not rotate logical segments.

// rewindAssistant handles session.rewind for headless Assistant conversations. The caller holds n.execution().Writes().Take(id).
func (n *Node) rewindAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	if o.Restore != RestoreConversation {
		return nil, rewindError(rewindUnsupported, "Assistant conversations only support conversation-only rewind.")
	}
	var st record.View
	if n.state != nil {
		st, _ = n.state.Get(id)
	}
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(id, ""); isGuest {
		return nil, rewindError(rewindUnsupported, "Guest conversations cannot be rewound.")
	}
	if n.sessionFlags().Visitor(id) || st.Visitor() {
		return nil, rewindError(rewindUnsupported, "Visitor conversations cannot be rewound.")
	}
	if n.assistantOrigin(id) == originInbox || st.Origin() == originInbox {
		return nil, rewindError(rewindUnsupported, "Inbox conversations cannot be rewound.")
	}
	if st.SegmentRetired() {
		return nil, rewindError(proto.CodeRewindRetiredSegment, "Messages from before switching engines or computers cannot be rewound.")
	}
	if n.runtimeAssistant(id) {
		return n.rewindRuntimeAssistant(ctx, id, o)
	}
	rewinder, ok := n.cli(n.assistantConversationAgent(ctx, id, st)).(assistantRewinder)
	if !ok {
		return nil, errAssistantRewind()
	}
	return rewinder.rewindAssistant(ctx, id, o)
}

// assistantRewinder is a CLI whose conversations can be rewound while they run as processes of the node's own.
type assistantRewinder interface {
	rewindAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error)
	// rewindsRow says whether a listed row of the node's can be rewound, and whether to any point of it. It never waits.
	rewindsRow(s *proto.Session, st record.View, pass *listRound) (supported, anyPoint bool)
}

// rewindPlanner is one that finds the place to cut in the transcript, so it can say beforehand what goes.
type rewindPlanner interface {
	planRewind(f *transcript.File, o rewindOpts, waiting []agentexec.ProcessInput) (transcript.RewindPlan, error)
}

func errAssistantRewind() error {
	return rewindError(rewindUnsupported, "This assistant launcher does not support rewinding yet.")
}

func (n *Node) rewindRuntimeAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	s, h, ok := n.runtimes.rowOf(id)
	if !ok {
		var label string
		h, label, _ = n.runtimes.belongs(id)
		if h == nil {
			return nil, n.runtimeAway(ctx, label)
		}
	}
	h.mu.Lock()
	supported := h.hello.Caps.Rewind
	h.mu.Unlock()
	if !supported || s.IsSubagent || strings.Contains(id, subagentSep) ||
		(s.Capabilities != nil && s.Capabilities.Rewind != nil && !*s.Capabilities.Rewind) {
		return nil, rewindError(rewindUnsupported, "This assistant launcher does not support rewinding.")
	}
	// A connected runtime can load and rewind an at-rest (offline-listed) Assistant conversation on demand;
	// disconnected runtimes already returned runtimeAway above (#22457).
	if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
		return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
	}
	if n.runtimes.activeCompaction(id) != nil {
		return nil, rewindError(rewindBusy, "Wait for compaction to finish before rewinding.")
	}
	var st record.View
	if n.state != nil {
		st, _ = n.state.Get(id)
	}
	roGen, roCapGen := h.currentProfileGen(), h.currentCapGen()
	rewindRO, roErr := n.readonlyActionGate(ctx, h, id, roGen, roCapGen, false, false, nil, st.Launcher(), false)
	if roErr != nil {
		return nil, roErr
	}
	cwd := n.runtimeAssistantCwd(id, "", st)
	params := o.runtimeParams(id, RestoreConversation)
	params["assistant"] = true
	if env := n.assistantEnvForRuntime(h, cwd, id); env != nil {
		params["env"] = env
	}
	cctx, cancel := context.WithTimeout(ctx, rewindTotalLimit)
	defer cancel()
	if rewindRO {
		if _, err := n.readonlyActionGate(cctx, h, id, roGen, roCapGen, true, false, params, st.Launcher(), true); err != nil {
			return nil, err
		}
	} else if err := n.limitTurnParams(cctx, h, id, st.Launcher(), params, false, true); err != nil {
		return nil, err
	}
	if h.writeSupport().Confines() && st.IsMain() && st.RuntimeAssistant() && st.Origin() != originInbox && st.Guest() == nil {
		if err := n.applyRuntimeWriteProfile(cctx, h, id, cwd, st, params); err != nil {
			return nil, err
		}
	}
	var res map[string]any
	n.invalidateRuntimeReadFlights(id)
	defer n.invalidateRuntimeReadFlights(id)
	if _, lateErr := n.readonlyActionGate(cctx, h, id, roGen, roCapGen, rewindRO, true, nil, st.Launcher(), false); lateErr != nil {
		return nil, lateErr
	}
	finishAgy := n.runtimes.agyWorkBegin(h, "session.rewind", id)
	err := h.peer.Call(cctx, "session.rewind", params, &res)
	finishAgy(err, false)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	delete(n.ctxSent, id)
	n.mu.Unlock()
	return res, nil
}

func (n *Node) assistantConversationAgent(ctx context.Context, id string, st record.View) string {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p != nil && p.StartedWith().Agent != "" {
		return p.StartedWith().Agent
	}
	if a := n.conversationAgent(id); a != "" {
		return a
	}
	if st.Launcher() != "" {
		if a, err := n.assistantAgent(ctx, st.Launcher()); err == nil && a != "" {
			return a
		}
	}
	return "claude"
}

func (c claudeCLI) rewindAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	n := c.n
	if n.execution().LosesRewinds() { // as before any point could be chosen: a cut or a held message would not outlive this node
		o.Reason, o.Stop, o.ExpectedBoundary = proto.RewindReasonEdit, false, ""
	}
	defer n.assistantExec().Life().Take(id)()

	n.mu.Lock()
	p := n.processes.Session(id)
	recovering := n.recoveries().Of(id) != nil
	n.mu.Unlock()
	if recovering {
		return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
	}
	version, alive, busy := "", p != nil && p.Alive(), false
	if alive {
		var rewinds bool
		if version, busy, rewinds = p.RewindState(); !rewinds {
			return nil, errAssistantRewind()
		}
		if busy = busy || n.occupied(p); busy && !o.Stop {
			return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
		}
	}

	f, err := n.file(id)
	if err != nil {
		return nil, rewindError(rewindNothing, "There is no message to rewind to.")
	}
	if _, _, err := f.RefreshSpan(); err != nil {
		return nil, rewindError(rewindFailed, "Could not read the conversation history: %v", err)
	}
	if version == "" {
		if tr, err := nodeassistant.ParseRoundAnchor(f.Where()); err == nil {
			version = tr.Version()
		}
	}
	if version == "" { // a current one: the pending rewind saved below stays when Claude Code refuses its anchor
		version = n.claudeV.last.Fresh(ctx, claudeVersionOf)
	}
	if !versionAtLeast(version, roundMinClaude) {
		return nil, rewindError(rewindUnsupported, "Rewinding an assistant conversation requires Claude Code 2.1.322 or later.")
	}

	if o.ExpectedHistory != "" {
		if cur := f.End().History; cur != o.ExpectedHistory {
			return nil, rewindError(rewindMismatch, "The conversation changed before rewinding. Reload and try again.")
		}
	}

	plan, err := c.planRewind(f, o, nil)
	if err != nil {
		return nil, err
	}

	// Stop the process only after all validations passed. It writes until it is stopped, so what is left out is planned again
	// once it is; no message goes in meanwhile, since every send waits for the locks held here.
	var held []agentexec.ProcessInput
	if alive {
		var waiting []agentexec.ProcessInput
		if busy || !n.stopSettled(ctx, p) {
			if !o.Stop {
				return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
			}
			if waiting, err = n.stopForRewind(ctx, id, p); err != nil {
				return nil, err
			}
		}
		n.clearTasks(id)
		shown := plan
		if _, _, err = f.RefreshSpan(); err != nil {
			err = rewindError(rewindFailed, "Could not read the conversation history: %v", err)
		} else {
			plan, err = c.planRewind(f, o, waiting)
		}
		// One that started after all goes in again too when it is cut: it was waiting when the owner confirmed.
		held = slices.DeleteFunc(waiting, func(w agentexec.ProcessInput) bool {
			return !w.Back && (shown.Removes(string(w.ID)) || err != nil && plan.Removes(string(w.ID)))
		})
		if err != nil {
			n.state.HoldInputs(id, heldInputs(held))
			go n.sendHeld(context.WithoutCancel(ctx), id)
			return nil, err
		}
	}
	n.forgetCacheWarm(id)
	n.mu.Lock()
	delete(n.ctxSent, id)
	n.mu.Unlock()

	from, last, _ := plan.Cut()
	shown := f.Shown()
	if n.state != nil {
		cwd := ""
		if p != nil {
			cwd = p.StartedWith().Cwd
		}
		if cwd == "" {
			cwd = n.assistantDirOfProject(filepath.Base(filepath.Dir(f.Where())))
		}
		n.state.SaveRewind(id, cwd, plan, heldInputs(held))
		go n.sendHeld(context.WithoutCancel(ctx), id)
	}

	mu := n.pushLock(id)
	mu.Lock()
	var span transcript.Span
	var ok bool
	if last != "" {
		span, ok = f.RewoundFrom(from, last)
	} else {
		span, ok = f.RewoundAt(plan.TargetUUID())
	}
	if ok {
		n.applyRewound(id, f, span)
	}
	mu.Unlock()
	if !ok {
		span = f.End()
	}
	n.emitDelta(id, "")
	n.notifySessionsSoon()

	return transcript.CutOf(shown, f.Shown()).Report(o.ReportCut, func(items []proto.Item) { // as session.items has them
		_, _ = n.toolViews.attach(id, items, false, f), n.ttft.annotate(id, items, false)
	}, map[string]any{
		"prompt":         plan.Prompt(),
		"restore":        RestoreConversation,
		"code_restored":  false,
		"input_cleared":  true,
		"history":        span.History,
		"target_item_id": plan.TargetItemID(),
		"anchor_uuid":    plan.AnchorUUID(),
		"first_message":  plan.FirstMessage(),
		"moved":          plan.Moved(),
	}), nil
}

// planRewind finds where to cut. Rewinding goes by the exact item, whoever wrote it. An edit replaces one of the owner's
// own messages, and a request that names its message by words (an older client) keeps counting only those. waiting: the messages
// that go in again after it, wherever they are by now.
func (claudeCLI) planRewind(f *transcript.File, o rewindOpts, waiting []agentexec.ProcessInput) (plan transcript.RewindPlan, err error) {
	if o.Reason != proto.RewindReasonEdit && strings.TrimSpace(o.TargetItemID) != "" {
		if plan, err = f.PlanRewindPoint(o.TargetItemID); err != nil {
			return plan, rewindError(rewindFailed, "Could not read the conversation history: %v", err)
		}
	} else {
		plan = f.PlanRewind(o.TargetItemID, o.Prompt, o.Occurrence, o.PromptsAfter)
	}
	again := make([]string, len(waiting))
	for i, w := range waiting {
		again[i] = string(w.ID)
	}
	return plan, plan.Refusal(o.ExpectedBoundary, o.Stop, again)
}

// prepareClaudePendingRewind consumes any persisted pending rewind state before spawning a Claude assistant turn.
// Caller holds n.execution().Writes().Take(id) and n.assistantExec().Life().Take(id).
func (n *Node) prepareClaudePendingRewind(ctx context.Context, id string, p *nodeassistant.Process) (round spawnRound, forceFresh bool, backupPath, origPath string, err error) {
	if n.state == nil {
		return spawnRound{}, false, "", "", nil
	}
	st, ok := n.state.Get(id)
	if !ok || (!st.PendingRewindReset() && st.PendingRewindAnchor() == "") {
		return spawnRound{}, false, "", "", nil
	}
	if p != nil && p.Alive() {
		if !n.stopSettled(ctx, p) {
			return spawnRound{}, false, "", "", rewindError(rewindBusy, "Wait for the session to become idle before continuing.")
		}
		n.clearTasks(id)
	}
	n.forgetCacheWarm(id)
	n.mu.Lock()
	delete(n.ctxSent, id)
	n.mu.Unlock()

	if st.PendingRewindReset() {
		origPath = n.transcriptPath(id)
		if origPath != "" {
			backupPath = transcript.ResetPath(origPath) // stays: the node lists the branch from it
			if renameErr := os.Rename(origPath, backupPath); renameErr != nil {
				if os.IsNotExist(renameErr) {
					backupPath = ""
				} else {
					return spawnRound{}, false, "", "", rewindError(rewindFailed, "Could not reset conversation transcript: %v", renameErr)
				}
			}
			n.mu.Lock()
			n.localTranscripts.Paths().Delete(id)
			n.transcriptMetaCache.Metas().Delete(origPath)
			n.localTranscripts.Files().Delete(id)
			n.mu.Unlock()
			forgetOfflineScan()
		}
		return spawnRound{}, true, backupPath, origPath, nil
	}
	return spawnRound{anchor: st.PendingRewindAnchor(), rewind: true}, false, "", "", nil
}

// restorePendingRewindReset restores the backed-up transcript file if starting the fresh replacement failed.
func (n *Node) restorePendingRewindReset(id, origPath, backupPath string) {
	if backupPath == "" || origPath == "" {
		return
	}
	if err := os.Rename(backupPath, origPath); err == nil {
		n.mu.Lock()
		n.localTranscripts.Paths().Delete(id)
		n.localTranscripts.Files().Delete(id)
		n.mu.Unlock()
	}
}

// applyPersistedRewind reapplies a persisted PendingRewindCutUUID onto a freshly opened transcript.File so a node
// restart never resurrects truncated turns.
func (n *Node) applyPersistedRewind(id string, f *transcript.File) {
	if f == nil || id == "" || n.state == nil {
		return
	}
	st, ok := n.state.Get(id)
	if !ok || !st.HasRewound() {
		return
	}
	_, _, _ = f.RefreshSpan()
	if st.RestoreRewound(f) {
		path := f.Where()
		n.mu.Lock()
		m := n.transcriptMetaCache.Metas().Value(path)
		m.rewound = f.RewoundLines()
		m.mtime = time.Time{}
		m.readAt = time.Time{}
		n.transcriptMetaCache.Metas().Put(path, m)
		n.mu.Unlock()
	}
}

func (n *Node) guestRewindForbidden(id, cwd string, st record.View, pass *listRound) bool {
	if st.Guest() != nil || st.GuestKind() != "" || n.guestPaths(pass).RoomFor(st.GuestKind(), st.Cwd()) {
		return true
	}
	isGuest, _, _, _, _ := n.guests(pass).Lookup(id, cmp.Or(cwd, st.Cwd()), false)
	return isGuest
}

func (n *Node) assistantRewindForbidden(id, cwd string, st record.View, pass *listRound) bool {
	if st.SegmentRetired() || st.Origin() == originInbox || n.assistantOrigin(id) == originInbox {
		return true
	}
	return n.guestRewindForbidden(id, cwd, st, pass)
}

// rewindsRow goes by the version of the live process, the cached one of the CLI or the transcript's (it never shells out
// during listing).
func (c claudeCLI) rewindsRow(s *proto.Session, st record.View, pass *listRound) (supported, anyPoint bool) {
	n, id := c.n, s.SessionID
	if n.assistantRewindForbidden(id, s.Cwd, st, pass) {
		return false, false
	}
	version := ""
	n.mu.Lock()
	if p := n.processes.Session(id); p != nil && p.Alive() {
		version, _, _ = p.RewindState()
	}
	n.mu.Unlock()
	if version == "" {
		version = n.claudeV.cached()
	}
	if version == "" {
		if path := n.transcriptPathIn(id, pass); path != "" {
			n.mu.Lock()
			version = n.transcriptMetaCache.Metas().Value(path).version
			n.mu.Unlock()
		}
	}
	supported = versionAtLeast(version, roundMinClaude)
	return supported, supported && !n.execution().LosesRewinds()
}

// assistantRewindCaps sets rewind/edit_in_place capabilities on headless Assistant rows during decorateIn (#18238).
func (n *Node) assistantRewindCaps(s *proto.Session, st record.View, pass *listRound) {
	if s.PaneID != "" || s.SourceKind != "" || !n.isAssistantSessionIn(s.SessionID, pass) {
		return
	}
	if s.Capabilities == nil {
		s.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true}
	}
	if s.Status == proto.StatusOffline || s.Status == proto.StatusInterrupted {
		s.Capabilities.StopCause = st.StopCause()
	}
	s.Capabilities.RewindCode = proto.Bool(false)
	mode, effort, failed := n.assistantExec().PendingModes(s.SessionID)
	if mode != "" {
		s.SetPendingPermission(mode, failed)
	}
	if effort != "" {
		s.PendingEffort = &effort
		s.EffortChangeFailed = failed
	}
	if s.IsSubagent || s.Archived {
		s.Capabilities.Rewind = proto.Bool(false)
		s.Capabilities.EditInPlace, s.Capabilities.RewindAnyPoint = false, false
		return
	}
	supported, anyPoint := false, false
	if rewinder, ok := n.cli(s.Agent).(assistantRewinder); ok {
		supported, anyPoint = rewinder.rewindsRow(s, st, pass)
	}
	s.Capabilities.Rewind = proto.Bool(supported)
	s.Capabilities.EditInPlace, s.Capabilities.RewindAnyPoint = supported, anyPoint
}

// runtimeRewindCaps narrows rewind capabilities on runtime rows in sessions.go so listed capabilities
// match rewind/rewindAssistant rules without mutating shared capabilities pointers from normalizeRuntimeSessions.
func (n *Node) runtimeRewindCaps(s *proto.Session, st record.View, isAssistant bool, pass *listRound) {
	if s == nil || s.Capabilities == nil {
		return
	}
	assistantRow := isAssistant || (st.RuntimeAssistant() && st.Pane() == "") || (identity.IsAssistantDir(s.Cwd) && !s.IsAssistantSubagent())
	disableRewind := false
	if assistantRow {
		disableRewind = s.IsSubagent || s.Archived || n.assistantRewindForbidden(s.SessionID, s.Cwd, st, pass)
	} else {
		disableRewind = n.guestRewindForbidden(s.SessionID, s.Cwd, st, pass)
	}
	s.Capabilities = runtimeextras.NarrowRewind(s.Capabilities, disableRewind, assistantRow)
}

// sessionBranches returns read-only Claude JSONL branch summaries for session id (session.branches RPC).
func (n *Node) sessionBranches(id string) ([]proto.BranchPoint, error) {
	return nodeassistant.SessionBranches(w12BranchDeps{n: n}, id)
}

// sessionBranchSubtree returns the items of one abandoned Claude JSONL subtree (session.branch_subtree RPC).
func (n *Node) sessionBranchSubtree(id, rootUUID string, foldWork bool) (map[string]any, error) {
	subtree, err := nodeassistant.BranchSubtree(w12BranchDeps{n: n}, id, rootUUID, foldWork)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"root_uuid": subtree.RootUUID(),
		"items":     subtree.Items(),
		"partial":   subtree.Partial(),
	}, nil
}

// persistedRewindLines returns rewound line UUIDs for a transcript path when a persisted rewind survived restart
// before n.file(id) was explicitly opened.
func (n *Node) persistedRewindLines(path string) []string {
	if n.state == nil {
		return nil
	}
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if !validID(id) {
		return nil
	}
	st, ok := n.state.Get(id)
	if !ok || !st.HasRewound() {
		return nil
	}
	f, err := n.transcriptFile(id)
	if err != nil {
		return nil
	}
	return f.RewoundLines()
}

// rewindPending says the conversation's next message goes on from a rewind.
func (n *Node) rewindPending(id string) bool {
	if n.state == nil {
		return false
	}
	st, ok := n.state.Get(id)
	return ok && (st.PendingRewindReset() || st.PendingRewindAnchor() != "")
}

// rewindTakeBackWait bounds taking the waiting messages back from Claude Code before it is stopped.
const rewindTakeBackWait = 5 * time.Second

// occupied says stopping p would cut something off: a turn, a subagent, a hook or a request that waits for its answer.
func (n *Node) occupied(p *nodeassistant.Process) bool {
	subagent := n.hasRunningSubagent(p.ID())
	n.mu.Lock()
	defer n.mu.Unlock()
	return subagent || n.hookFlights.active(p.ID()) || p.Occupied()
}

// stopForRewind stops conversation id's process p in the middle of its turn, as Stop does, and returns once it exited, with the
// messages Claude Code may still have held. They are taken back first, by its own cancel, which says for each whether it had
// started (back: it had not). The caller holds the conversation's typing and lifecycle locks, so none starts before the rewind
// is done. When p does not exit in time nothing is rewound, and p stays the conversation's process until it does.
func (n *Node) stopForRewind(ctx context.Context, id string, p *nodeassistant.Process) ([]agentexec.ProcessInput, error) {
	n.cancelAssistantRecovery(id)
	waiting := p.HeldInputs()
	cctx, cancel := context.WithTimeout(ctx, rewindTakeBackWait)
	defer cancel()
	for i := range waiting {
		waiting[i].Back, _ = p.CancelQueued(cctx, string(waiting[i].ID)) // no answer: whether it started is read off the transcript
	}
	n.mu.Lock()
	current := n.takeAssistantLocked(id)
	n.mu.Unlock()
	n.seat().Forget(current, false)
	if left := stopAndWait([]*nodeassistant.Process{p}); left > 0 {
		n.mu.Lock()
		n.processes.StaysAfterRewind(id, p)
		n.mu.Unlock()
		waiting = slices.DeleteFunc(waiting, func(w agentexec.ProcessInput) bool { return !w.Back })
		n.state.HoldInputs(id, heldInputs(waiting))
		go func() { <-p.Exited(); n.sendHeld(context.WithoutCancel(ctx), id) }()
		return nil, refusal(rewindBusy, "The running turn did not stop in time. Try again.", map[string]any{"reason": "not_stopped"})
	}
	p.ForgetTaskInventory()
	n.logf("assistant %s: stopped its turn to rewind (%d message(s) waited)", short(id), len(waiting))
	return waiting, nil
}

// heldInputs is what a rewind took back from Claude Code, as the record keeps it until it goes in again.
func heldInputs(back []agentexec.ProcessInput) (held []assistantwire.RewindHeld) {
	for _, w := range back {
		held = append(held, assistantwire.RewindHeld{Text: w.Text, Images: w.Images, Supervision: w.Supervision, SkillOwner: w.SkillOwner, ClientMsgID: w.Turn.ClientMsgID, OnceID: w.Turn.OnceID})
	}
	return held
}

// sendHeld gives conversation id the messages a rewind took back, in order: the first starts it again from the rewind point, the
// others wait in Claude Code's queue as before. Every send comes through here first (admitAssistant), so a newer message waits for
// them. It ends with n's connection, whatever ctx is. While any is left to send it says so, and tries them again by itself.
func (n *Node) sendHeld(ctx context.Context, id string) error {
	if st, _ := n.state.Get(id); len(st.RewindHeld()) == 0 || sessionassistant.HeldID(ctx) != "" {
		return nil
	}
	return sessionassistant.RunHeld(ctx, n.serveCtx, n.state, n.peer, n.execution(), id, n.logf, func(ctx context.Context, m assistantwire.RewindHeld) error {
		if transcript.WasSent(n.transcriptPath(id), string(m.ID)) { // this node, or the one before it, ended before it noted so
			n.state.AcceptInput(id, -1, true, m.ID)
			return nil
		}
		launcher, execution, err := n.recoveryExecution(ctx, id)
		if err = cmp.Or(ctx.Err(), err); err != nil { // its time is up, or it cannot start now
			return err
		}
		ctx = context.WithValue(runtimeextras.WithInput(ctx, runtimeextras.InputNamed(string(m.ClientMsgID), m.OnceID), runtimeextras.WithClientMsgID), taskInputKey{}, true) // it may name files, as it did
		if m.Supervision {
			ctx = sessionassistant.WithSupervision(ctx)
		}
		_, err = n.admitAssistant(localext.WithOwner(ctx, m.SkillOwner), assistantMessage{id: id, launcher: launcher, text: m.Text, images: m.Images}, execution)
		return err
	})
}

// beginInput is a message's turn at conversation id's input, behind the held ones (sendHeld).
func (n *Node) beginInput(ctx context.Context, id string) (func(), error) {
	ahead := func() (held []assistantwire.RewindHeld) {
		if st, _ := n.state.Get(id); !st.SegmentRetired() && sessionassistant.HeldID(ctx) == "" && !n.execution().LosesRewinds() {
			held = st.RewindHeld()
		}
		return held
	}
	return sessionassistant.BeginBehindHeld(func() bool { _, waits := record.NextHeld(ahead()); return waits }, func() error {
		if len(ahead()) == 0 {
			return nil
		}
		return n.sendHeld(ctx, id)
	}, func() (func(), error) { return n.execution().Begin(ctx, id, admissionFrom(ctx), nil) }, i18n.From(ctx))
}

// previewRewind answers session.rewind_preview. It is a method of its own, not a flag of session.rewind, so that a node
// that does not know it refuses instead of rewinding. It changes nothing and takes no lock.
func (n *Node) previewRewind(ctx context.Context, id, target string) (assistantwire.RewindPreview, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return assistantwire.RewindPreview{}, err
	}
	var st record.View
	if n.state != nil {
		st, _ = n.state.Get(id)
	}
	refused := n.execution().LosesRewinds() || !n.isAssistantSession(id) || n.runtimeAssistant(id) || n.sessionFlags().Visitor(id) || st.Visitor() ||
		n.assistantRewindForbidden(id, st.Cwd(), st, nil)
	var planner rewindPlanner
	if !refused {
		planner, _ = n.cli(n.assistantConversationAgent(ctx, id, st)).(rewindPlanner)
	}
	if planner == nil {
		return assistantwire.RewindPreview{}, rewindError(rewindUnsupported, "This conversation does not support rewinding to this point.")
	}
	f, err := n.file(id)
	if err != nil {
		return assistantwire.RewindPreview{}, rewindError(rewindNothing, "There is no message to rewind to.")
	}
	n.refresh(id, f) // the lines it reads are pushed, not lost to the clients watching
	plan, err := planner.planRewind(f, rewindOpts{TargetItemID: target}, nil)
	if err != nil {
		return assistantwire.RewindPreview{}, err
	}
	out := plan.Preview()
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p != nil && p.Alive() {
		out.Working = n.occupied(p)
		out.Waiting += len(p.HeldInputs())
	}
	return out, nil
}

func init() {
	register(&nodeBindings, assistantwire.DeviceSessionRewindPreview, func(n *Node, t *Methods) {
		BindSession(t, assistantwire.DeviceSessionRewindPreview, func(ctx context.Context, a Admission, p assistantwire.RewindPreviewParams) (assistantwire.RewindPreview, error) {
			return n.previewRewind(ctx, a.SessionID(), string(p.TargetItemID))
		})
	})
}

// ---- W12-2 adapters merged from assistant_w12_2_rewind_forward.go ----

// Wave 12-2 adapter for the read-only rewind branch cores moved into
// internal/node/assistant. Transcript file lookup stays on the Node; the
// subpackage works with the returned transcript.File and typed proto items.

type w12BranchDeps struct{ n *Node }

func (d w12BranchDeps) OpenTranscript(id string) (*transcript.File, error) {
	return d.n.file(id)
}

var _ nodeassistant.BranchDeps = w12BranchDeps{}
