package node

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Headless Assistant conversation rewind (#18238).
//
// Claude Code assistant sessions rewind conversation context using print-mode
// `claude -p --resume <id> --resume-session-at <anchor_uuid>` (verified on >= 2.1.322, roundMinClaude).
// Between rewind and the next user message, the anchor and cut UUID are persisted in sessionState so a
// node restart never resurrects truncated turns and never drops --resume-session-at. Rewinding before
// the first user message (no predecessor anchor) sets PendingRewindReset so the next send starts fresh
// under the same conversation ID if the manager did not rotate logical segments.

// rewindAssistant handles session.rewind for headless Assistant conversations. The caller holds n.execution().Writes().Take(id).
func (n *Node) rewindAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	if o.Restore != RestoreConversation {
		return nil, rewindError(rewindUnsupported, "Assistant conversations only support conversation-only rewind.")
	}
	var st sessionState
	if n.state != nil {
		st, _ = n.state.get(id)
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(id, ""); isGuest {
		return nil, rewindError(rewindUnsupported, "Guest conversations cannot be rewound.")
	}
	if n.assistantOrigin(id) == originInbox || st.Origin == originInbox {
		return nil, rewindError(rewindUnsupported, "Inbox conversations cannot be rewound.")
	}
	if st.SegmentRetired {
		return nil, rewindError(proto.CodeRewindRetiredSegment, "Messages from before switching engines or computers cannot be rewound.")
	}
	if n.runtimeAssistant(id) {
		return n.rewindRuntimeAssistant(ctx, id, o)
	}
	agent := n.assistantConversationAgent(ctx, id, st)
	switch agent {
	case "claude":
		return n.rewindClaudeAssistant(ctx, id, o)
	case "codex":
		return n.rewindCodexAssistant(ctx, id, o)
	default:
		return nil, rewindError(rewindUnsupported, "This assistant launcher does not support rewinding yet.")
	}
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
	var st sessionState
	if n.state != nil {
		st, _ = n.state.get(id)
	}
	cwd := n.runtimeAssistantCwd(id, "", st)
	params := map[string]any{
		"session_id": id,
		"restore":    RestoreConversation,
		"assistant":  true,
	}
	if o.Prompt != "" {
		params["prompt"] = o.Prompt
		params["occurrence"] = o.Occurrence
	}
	if o.PromptsAfter != nil {
		params["prompts_after"] = *o.PromptsAfter
	}
	if o.TargetItemID != "" {
		params["target_item_id"] = o.TargetItemID
	}
	if o.ExpectedHistory != "" {
		params["expected_history"] = o.ExpectedHistory
	}
	if o.Reason != "" {
		params["reason"] = string(o.Reason)
	}
	if env := n.assistantEnvForRuntime(h, cwd, id); env != nil {
		params["env"] = env
	}
	cctx, cancel := context.WithTimeout(ctx, rewindTotalLimit)
	defer cancel()
	if err := n.applyAgySessionParams(cctx, h, id, st.Launcher, params, false, true); err != nil {
		return nil, err
	}
	if h.agent() == agyAgent && st.IsMain && st.RuntimeAssistant && st.Origin != originInbox && st.Guest == nil {
		if err := n.applyRuntimeWriteProfile(cctx, h, id, cwd, st, params); err != nil {
			return nil, err
		}
	}
	var res map[string]any
	n.invalidateRuntimeReadFlights(id)
	defer n.invalidateRuntimeReadFlights(id)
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

func (n *Node) assistantConversationAgent(ctx context.Context, id string, st sessionState) string {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p != nil && p.agent != "" {
		return p.agent
	}
	if a := n.conversationAgent(id); a != "" {
		return a
	}
	if st.Launcher != "" {
		if a, err := n.assistantAgent(ctx, st.Launcher); err == nil && a != "" {
			return a
		}
	}
	return "claude"
}

func (n *Node) rewindClaudeAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	defer n.assistantExec().Life().Take(id)()

	n.mu.Lock()
	p := n.processes.Session(id)
	_, recovering := n.recoveryReg().Get(id)
	n.mu.Unlock()
	if recovering {
		return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
	}
	version := ""
	if p != nil && p.alive() {
		p.mu.Lock()
		other := p.agent != "claude"
		busy := p.workingLocked() || len(p.queuedLocked()) > 0
		version = p.claudeVersion
		p.mu.Unlock()
		if other {
			return nil, rewindError(rewindUnsupported, "This assistant launcher does not support rewinding yet.")
		}
		if busy {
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
		if tr, err := roundAnchor(f.Where()); err == nil {
			version = tr.version
		}
	}
	if version == "" {
		version = n.claudeV.get(ctx)
	}
	if !versionAtLeast(version, roundMinClaude) {
		return nil, rewindError(rewindUnsupported, "Rewinding an assistant conversation requires Claude Code 2.1.322 or later.")
	}

	if o.ExpectedHistory != "" {
		if cur := f.End().History; cur != o.ExpectedHistory {
			return nil, rewindError(rewindMismatch, "The conversation changed before rewinding. Reload and try again.")
		}
	}

	plan := f.PlanRewind(o.TargetItemID, o.Prompt, o.Occurrence, o.PromptsAfter)
	if !plan.Found() {
		return nil, rewindError(rewindMismatch, "The selected message was not found in the active conversation.")
	}
	if plan.NonUser() {
		return nil, rewindError(rewindUnsupported, "Only your own messages can be edited or rewound.")
	}
	if plan.BeforeCompact() {
		return nil, rewindError(proto.CodeRewindBeforeCompact, "Messages before a context compaction cannot be rewound. You can branch to a new chat from there instead.")
	}

	// Stop the idle process only after all validations passed.
	if p != nil && p.alive() {
		if !n.stopSettled(ctx, p) {
			return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
		}
		n.rememberTasks(id, nil)
	}
	n.forgetCacheWarm(id)
	n.mu.Lock()
	delete(n.ctxSent, id)
	n.mu.Unlock()

	if n.state != nil {
		cwd := ""
		if p != nil {
			cwd = p.cwd
		}
		if cwd == "" {
			cwd = n.assistantDirOfProject(filepath.Base(filepath.Dir(f.Where())))
		}
		n.state.updateOrCreate(id, sessionState{Cwd: cwd}, func(st *sessionState) bool {
			st.Cwd = cmp.Or(st.Cwd, cwd)
			st.PendingRewindCutUUID = plan.TargetUUID()
			st.PendingRewindReset = plan.FirstMessage()
			st.PendingRewindAnchor = ""
			if !st.PendingRewindReset {
				st.PendingRewindAnchor = plan.AnchorUUID()
			}
			return true
		})
	}

	mu := n.pushLock(id)
	mu.Lock()
	span, ok := f.RewoundAt(plan.TargetUUID())
	if ok {
		n.applyRewound(id, f, span)
	}
	mu.Unlock()
	if !ok {
		span = f.End()
	}
	n.emitDelta(id, "")
	n.notifySessionsSoon()

	return map[string]any{
		"prompt":         plan.Prompt(),
		"restore":        RestoreConversation,
		"code_restored":  false,
		"input_cleared":  true,
		"history":        span.History,
		"target_item_id": plan.TargetItemID(),
		"anchor_uuid":    plan.AnchorUUID(),
		"first_message":  plan.FirstMessage(),
	}, nil
}

// prepareClaudePendingRewind consumes any persisted pending rewind state before spawning a Claude assistant turn.
// Caller holds n.execution().Writes().Take(id) and n.assistantExec().Life().Take(id).
func (n *Node) prepareClaudePendingRewind(ctx context.Context, id string, p *assistantProc) (round spawnRound, forceFresh bool, backupPath, origPath string, err error) {
	if n.state == nil {
		return spawnRound{}, false, "", "", nil
	}
	st, ok := n.state.get(id)
	if !ok || (!st.PendingRewindReset && st.PendingRewindAnchor == "") {
		return spawnRound{}, false, "", "", nil
	}
	if p != nil && p.alive() {
		if !n.stopSettled(ctx, p) {
			return spawnRound{}, false, "", "", rewindError(rewindBusy, "Wait for the session to become idle before continuing.")
		}
		n.rememberTasks(id, nil)
	}
	n.forgetCacheWarm(id)
	n.mu.Lock()
	delete(n.ctxSent, id)
	n.mu.Unlock()

	if st.PendingRewindReset {
		origPath = n.transcriptPath(id)
		if origPath != "" {
			backupPath = origPath + ".rewound.bak"
			if renameErr := os.Rename(origPath, backupPath); renameErr != nil {
				if os.IsNotExist(renameErr) {
					backupPath = ""
				} else {
					return spawnRound{}, false, "", "", rewindError(rewindFailed, "Could not reset conversation transcript: %v", renameErr)
				}
			}
			n.mu.Lock()
			delete(n.paths, id)
			delete(n.pathsAt, id)
			delete(n.metas, origPath)
			delete(n.files, id)
			n.mu.Unlock()
			forgetOfflineScan()
		}
		return spawnRound{}, true, backupPath, origPath, nil
	}
	return spawnRound{anchor: st.PendingRewindAnchor, rewind: true}, false, "", "", nil
}

// clearPendingRewind clears persisted rewind state after the replacement branch has successfully started.
func (n *Node) clearPendingRewind(id, backupPath string) {
	if backupPath != "" {
		_ = os.Remove(backupPath)
	}
	if n.state == nil {
		return
	}
	n.state.update(id, func(st *sessionState) bool {
		if !st.PendingRewindReset && st.PendingRewindAnchor == "" && st.PendingRewindCutUUID == "" {
			return false
		}
		st.PendingRewindAnchor, st.PendingRewindCutUUID, st.PendingRewindReset = "", "", false
		return true
	})
}

// restorePendingRewindReset restores the backed-up transcript file if starting the fresh replacement failed.
func (n *Node) restorePendingRewindReset(id, origPath, backupPath string) {
	if backupPath == "" || origPath == "" {
		return
	}
	if err := os.Rename(backupPath, origPath); err == nil {
		n.mu.Lock()
		delete(n.paths, id)
		delete(n.pathsAt, id)
		delete(n.files, id)
		n.mu.Unlock()
	}
}

// applyPersistedRewind reapplies a persisted PendingRewindCutUUID onto a freshly opened transcript.File so a node
// restart never resurrects truncated turns.
func (n *Node) applyPersistedRewind(id string, f *transcript.File) {
	if f == nil || id == "" || n.state == nil {
		return
	}
	st, ok := n.state.get(id)
	if !ok || st.PendingRewindCutUUID == "" {
		return
	}
	_, _, _ = f.RefreshSpan()
	if _, applied := f.RewoundAt(st.PendingRewindCutUUID); applied {
		path := f.Where()
		n.mu.Lock()
		m := n.metas[path]
		m.rewound = f.RewoundLines()
		m.mtime = time.Time{}
		m.readAt = time.Time{}
		n.metas[path] = m
		n.mu.Unlock()
	}
}

func (n *Node) guestRewindForbidden(id, cwd string, st sessionState, pass *codexListPass) bool {
	if st.Guest != nil || st.GuestKind != "" || n.roomStateIn(st, pass) {
		return true
	}
	isGuest, _, _, _, _ := n.guestSessionInfoLookup(id, cmp.Or(cwd, st.Cwd), false, pass)
	return isGuest
}

func (n *Node) assistantRewindForbidden(id, cwd string, st sessionState, pass *codexListPass) bool {
	if st.SegmentRetired || st.Origin == originInbox || n.assistantOrigin(id) == originInbox {
		return true
	}
	return n.guestRewindForbidden(id, cwd, st, pass)
}

// claudeAssistantRewindSupported reports whether a Claude assistant session row can advertise capabilities.rewind=true.
// Non-blocking: uses live process version, cached claudeV, or cached quickMeta version (never shells out during listing).
func (n *Node) claudeAssistantRewindSupported(id, cwd string, st sessionState, pass *codexListPass) bool {
	if n.assistantRewindForbidden(id, cwd, st, pass) {
		return false
	}
	version := ""
	n.mu.Lock()
	if p := n.processes.Session(id); p != nil && p.alive() {
		p.mu.Lock()
		if p.agent == "claude" {
			version = p.claudeVersion
		}
		p.mu.Unlock()
	}
	n.mu.Unlock()
	if version == "" {
		version = n.claudeV.cached()
	}
	if version == "" {
		if path := n.transcriptPathIn(id, pass); path != "" {
			n.mu.Lock()
			version = n.metas[path].version
			n.mu.Unlock()
		}
	}
	return versionAtLeast(version, roundMinClaude)
}

// assistantRewindCaps sets rewind/edit_in_place capabilities on headless Assistant rows during decorateIn (#18238).
func (n *Node) assistantRewindCaps(s *proto.Session, st sessionState, pass *codexListPass) {
	if s.PaneID != "" || s.SourceKind != "" || !n.isAssistantSessionIn(s.SessionID, pass) {
		return
	}
	if s.Capabilities == nil {
		s.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true}
	}
	s.Capabilities.RewindCode = proto.Bool(false)
	agent := cmp.Or(s.Agent, "claude")
	if s.IsSubagent || s.Archived {
		s.Capabilities.Rewind = proto.Bool(false)
		s.Capabilities.EditInPlace = false
		return
	}
	var supported bool
	switch agent {
	case "claude":
		supported = n.claudeAssistantRewindSupported(s.SessionID, s.Cwd, st, pass)
	case "codex":
		supported = n.codexAssistantRewindSupported(s.SessionID, s.Cwd, st, pass)
	default:
		supported = false
	}
	s.Capabilities.Rewind = proto.Bool(supported)
	s.Capabilities.EditInPlace = supported
}

// runtimeRewindCaps narrows rewind capabilities on runtime rows in sessions.go so listed capabilities
// match rewind/rewindAssistant rules without mutating shared capabilities pointers from normalizeRuntimeSessions.
func (n *Node) runtimeRewindCaps(s *proto.Session, st sessionState, isAssistant bool, pass *codexListPass) {
	if s == nil || s.Capabilities == nil {
		return
	}
	assistantRow := isAssistant || (st.RuntimeAssistant && st.Pane == "") || (identity.IsAssistantDir(s.Cwd) && !s.IsAssistantSubagent())
	disableRewind := false
	if assistantRow {
		disableRewind = s.IsSubagent || s.Archived || n.assistantRewindForbidden(s.SessionID, s.Cwd, st, pass)
	} else {
		disableRewind = n.guestRewindForbidden(s.SessionID, s.Cwd, st, pass)
	}
	needClearRewind := disableRewind && (s.Capabilities.Rewind == nil || *s.Capabilities.Rewind || s.Capabilities.EditInPlace)
	needClearCode := (disableRewind || assistantRow) && (s.Capabilities.RewindCode == nil || *s.Capabilities.RewindCode)
	if !needClearRewind && !needClearCode {
		return
	}
	cp := *s.Capabilities
	if disableRewind {
		cp.Rewind = proto.Bool(false)
		cp.EditInPlace = false
	}
	if disableRewind || assistantRow {
		cp.RewindCode = proto.Bool(false)
	}
	s.Capabilities = &cp
}

// sessionBranches returns read-only Claude JSONL branch summaries for session id (session.branches RPC).
func (n *Node) sessionBranches(id string) ([]proto.BranchPoint, error) {
	f, err := n.file(id)
	if err != nil {
		return nil, nil
	}
	_, _, _ = f.RefreshSpan()
	return f.BranchPoints(), nil
}

// sessionBranchSubtree returns the items of one abandoned Claude JSONL subtree (session.branch_subtree RPC).
func (n *Node) sessionBranchSubtree(id, rootUUID string, foldWork bool) (map[string]any, error) {
	f, err := n.file(id)
	if err != nil {
		return nil, err
	}
	_, _, _ = f.RefreshSpan()
	items, partial, err := f.BranchSubtree(rootUUID, foldWork)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"root_uuid": rootUUID,
		"items":     items,
		"partial":   partial,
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
	st, ok := n.state.get(id)
	if !ok || st.PendingRewindCutUUID == "" {
		return nil
	}
	f, err := n.transcriptFile(id)
	if err != nil {
		return nil
	}
	return f.RewoundLines()
}
