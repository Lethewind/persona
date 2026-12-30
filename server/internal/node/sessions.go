package node

import (
	"cmp"
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// workingRowDropLog throttles the "a working row was dropped" line to one per conversation a minute (session id -> last log).
var workingRowDropLog sync.Map

// hostTextSlack: the transcript's words this long after the host's record of the answer still belong to that turn.
const hostTextSlack = 10 * time.Minute

func (n *Node) hostNoticesIn(id string, s *proto.Session, a host.Agent, pass *listRound) {
	if a.Failure == "" && a.AttentionAt.IsZero() {
		return
	}
	var promptAt time.Time
	if p := n.transcriptPathIn(id, pass); p != "" {
		if st, err := pass.files().stat(p); err == nil {
			promptAt = n.meta(p, st).lastPromptAt
		}
	}
	if a.Failure != "" && (a.FailureAt.IsZero() || !promptAt.After(a.FailureAt)) {
		s.FailureReason = a.Failure
	}
	if !a.AttentionAt.IsZero() && promptAt.After(a.AttentionAt) && s.Status == proto.StatusBlocked {
		s.Status = a.TurnStatus
	}
}

// sessionList returns live herdr sessions plus recent offline transcripts. One lookup pass (listRound) serves the
// whole rebuild, sharing rollout stats, Antigravity transcript metadata and the assistant's project name.
func (n *Node) sessionList(ctx context.Context, refreshAgents bool) []proto.Session {
	return n.sessionListIn(ctx, refreshAgents, newListRound())
}
func (n *Node) sessionListWithCompleteness(ctx context.Context, refreshAgents bool) ([]proto.Session, bool) {
	pass := newListRound()
	list := n.sessionListIn(ctx, refreshAgents, pass)
	decision := n.writerSnapshotDecision(pass.codexFacts())
	if decision.retry {
		pass = n.newPollRound()
		list = n.sessionListIn(ctx, false, pass)
		decision = n.writerSnapshotDecision(pass.codexFacts())
	}
	return list, n.sessionListIncompleteWithWriters(pass, true, decision.incomplete) || ctx.Err() != nil
}

func (n *Node) sessionListIncomplete(pass *listRound, recordLog bool) bool {
	decision := n.writerSnapshotDecision(pass.codexFacts())
	return n.sessionListIncompleteWithWriters(pass, recordLog, decision.incomplete)
}

func (n *Node) sessionListIncompleteWithWriters(pass *listRound, recordLog, writersIncomplete bool) bool {
	unavailableHomes := 0
	var snap runtimeListSnapshot
	if pass != nil {
		unavailableHomes = pass.codex.missingHomes()
		snap = pass.runtimeSnap
	}
	unlistedName, unlistedRuntime := n.runtimes.incompleteSince(snap)
	if unlistedRuntime && unlistedName == "" {
		unlistedName = "unknown"
	}
	incomplete := unavailableHomes > 0 || unlistedRuntime || writersIncomplete
	if recordLog {
		if prev := n.inventory.SetIncomplete(incomplete); prev != incomplete {
			if incomplete {
				n.logf("session list incomplete (unavailable_codex_homes=%d unlisted_runtime=%q writer_scan_incomplete=%t): keeping hub state marks and sending whole lists until complete",
					unavailableHomes, unlistedName, writersIncomplete)
			} else {
				n.logf("session list complete again: resuming incremental session patches and hub state-mark pruning")
			}
		}
	}
	return incomplete
}

func (n *Node) sessionListIn(ctx context.Context, refreshAgents bool, pass *listRound) []proto.Session {
	if refreshAgents {
		_ = n.refreshHosts(ctx)
	}
	n.mu.Lock()
	v := n.panes.View()
	agents := maps.Collect(v.Agents())
	endedTraex := n.endedTraexLocked(agents)
	onList := v.OnAgentsListSnapshot() // replaced whole on every scan commit, never changed in place
	n.mu.Unlock()
	n.missingTranscripts.keepOnly(func(id string) bool { _, live := agents[id]; return live })

	n.checkMissingQueuedModels(agents)

	pass.rolloutFacts().readHomesOf(n)
	if pass != nil {
		pass.agentKinds = make(map[string]string, len(agents))
	}

	// One slice for the whole list, sized from the last one, filtered where it is (#2826): grown from nil and copied again
	// into the rows kept, with the runtimes' rows in a third, a list of 300 rows (1,520 bytes each) took about 4.8 MB.
	size := int(n.inventory.Rows())
	out := make([]proto.Session, 0, size+4) // room for a few new sessions; more regrow it once
	seen := make(map[string]bool, size)
	dialogs := map[string]bool{} // panes whose screens are read for a dialog
	panes := &listedPanes{n: n, pass: pass}
	// In id order, not the map's: the list is sorted by UpdatedAt with a stable sort, and rows that tie on it (live panes
	// with no transcript yet all have none) came out in a new order on every pass, each one a whole new list for the hub.
	rows := make([]*listedPane, 0, len(agents))
	for _, id := range slices.Sorted(maps.Keys(agents)) {
		a := agents[id]
		r := &listedPane{listedPanes: panes, cli: n.cli(a.Agent), id: id, a: a, pane: host.ParsePane(a.PaneID), parked: onList[id]}
		r.steps = r.cli.live(r)
		if pass != nil {
			pass.agentKinds[id] = a.Agent
		}
		rows = append(rows, r)
	}
	now := time.Now()
	panes.now, panes.deadline = now, now.Add(n.codexHomeListBudget())
	for _, r := range rows {
		n.livePaneRow(ctx, r)
		out = append(out, r.s)
		seen[r.id] = true
		if r.covers != "" {
			seen[r.covers] = true
		}
		if r.watched {
			dialogs[r.a.PaneID] = true
		}
	}
	agyConversations, agyRuntimeIDs, liveAgyPanes, liveBusyAgy := agyPanes(rows)

	for _, s := range n.starts.listed(seen) { // starting.go
		n.decorateIn(&s, pass)
		out = append(out, s)
		seen[s.SessionID] = true
	}
	for _, s := range n.switches().listed(seen) { // an agent moving to another launcher, between its two (switch_share.go)
		n.decorateIn(&s, pass)
		out = append(out, s)
		seen[s.SessionID] = true
	}
	// Runtimes (runtimes.go): listed as they say, appended straight into the list and dropped there when already seen.
	from := len(out)
	if pass != nil {
		out, pass.runtimeSnap = n.runtimes.appendSessionsWithState(out)
	} else {
		out = n.runtimes.appendSessions(out)
	}
	out = out[:from+len(n.boundQuietAgyAssistantsIn(out[from:], now, pass))] // filtered in place (agy_desktop_pids.go)
	if pass != nil {
		pass.runtimes = n.runtimes.codexThreads() // conversations that are Codex threads here: listed once (runtimecodex.go)
	}
	agyClaims := n.runtimes.agyConversations() // conversations that are Antigravity CLI runs here: listed once (runtimeagy.go)
	var agyCompanion map[string]agyCompanionRow
	if len(agyClaims) > 0 {
		agyCompanion = n.runtimes.agyCompanionRows()
	}
	peak := len(out)
	j := from
	var rowIDs map[string]bool // the runtimes' rows, where the line of a fork stops (aliasesOf)
	for i := from; i < len(out); i++ {
		s := &out[i]
		if sess := n.paneHerdrSession(n.ownPane(s.PaneID)); n.herdrSessionBlocked(sess) && !n.isAssistantSessionIn(s.SessionID, pass) && !n.listPolicy.KeepHas(s.SessionID) {
			n.noteHerdrSessionID(s.SessionID, sess)
			continue
		}
		if seen[s.SessionID] {
			continue
		}
		if n.agyClaimedByRuntime(s, agyClaims, agyCompanion, pass) {
			seen[s.SessionID] = true
			continue
		}
		cli := n.runtimeCLI(s)
		st, _ := n.decorateState(s, false)
		isAssistant := n.runtimeAssistantIn(s.SessionID, pass)
		if isAssistant { // the assistant keeps its mode (assistant_runtime.go)
			if m := n.assistantModeOf(s.SessionID); m != "" {
				s.PermissionMode = m
			}
		} else {
			cli.runtimeMode(s)
		}
		if s.PermissionMode == proto.ModeBypass && n.autoDegradedOf(s.SessionID) {
			s.AutoDegraded = true
		} else if s.PermissionMode != "" && s.PermissionMode != proto.ModeBypass {
			s.AutoDegraded = false
		}
		// A conversation in a Claude transcript here (runtimetranscript.go): what it says, and its own row goes. Under
		// an id of its own, the ids it went by go too, named on the row for the manager's archive (runtimeunlisted.go).
		if t := n.mergeRuntimeTranscript(s); t != "" {
			seen[t] = true
			if t != s.SessionID {
				if rowIDs == nil {
					rowIDs = make(map[string]bool, len(out)-from)
					for k := from; k < len(out); k++ {
						rowIDs[out[k].SessionID] = true
					}
				}
				aliases := n.aliasesOf(s.SessionID, t, n.runtimes.earlierOf(s.SessionID), func(id string) bool { return rowIDs[id] })
				for _, a := range aliases {
					seen[a] = true
				}
				s.SetAliases(aliases)
			}
		} else {
			cli.runtimeRow(s, out[from:], st.RemoteAgent, isAssistant, now, pass)
		}
		n.runtimeRewindCaps(s, st, isAssistant, pass)
		seen[s.SessionID] = true
		if j != i {
			out[j] = *s
		}
		j++
	}
	clear(out[j:])
	out = out[:j]
	for _, s := range n.assistantSessionsIn(pass) {
		if !seen[s.SessionID] {
			out = append(out, s)
			seen[s.SessionID] = true
		} else if s.Status == proto.StatusWorking { // a live process' working row hid behind an earlier same-id row (#31323)
			if last, ok := workingRowDropLog.Load(s.SessionID); !ok || time.Since(last.(time.Time)) > time.Minute {
				workingRowDropLog.Store(s.SessionID, time.Now())
				n.logf("sessions: %s: a working assistant row was dropped: an earlier row already carries this id", s.SessionID)
			}
		}
	}
	for _, s := range n.claudeSessions(n.liveClaudesIn(pass.claudeFacts()), out, seen, dialogs, pass) { // claudes outside Persona's panes (claudebg.go)
		out = append(out, s)
		seen[s.SessionID] = true
	}
	for _, id := range endedTraex {
		if !seen[id] {
			n.traexRefreshHistory(id)
		}
	}
	for _, s := range n.traexSessionsIn(seen, pass) {
		out = append(out, s)
		seen[s.SessionID] = true
	}
	n.forgetDialogs(dialogs) // after every row that reads a pane's dialog, the tmux claudes' too
	n.forgetAgyQueues(liveBusyAgy)
	n.agyHerdrTitles.Prune(liveAgyPanes)
	if pass != nil && len(pass.runtimes) > 0 {
		pass.runtimeRows = make(map[string]*proto.Session, len(pass.runtimes))
		for i := from; i < j; i++ {
			pass.runtimeRows[out[i].SessionID] = &out[i]
		}
	}
	codexRows := n.codexSessionsIn(seen, pass)
	if pass != nil {
		pass.runtimeRows = nil
	}
	out = append(out, codexRows...)
	for _, s := range n.codexAssistantsAtRestIn(seen, pass) {
		out = append(out, s)
		seen[s.SessionID] = true
	}
	from = len(out)
	out = n.appendOffline(out, seen)
	n.markInterruptedIn(out[from:], seen, pass.claudeFacts()) // the restart cut these off (#1917)
	// The offline JSONL scan is the last real Claude source. Its rows join the dedup ledger only after markInterruptedIn
	// (which reads seen as "ids covered by live sources"), so the fileless snapshot below skips an id with a real row (#24951).
	for _, s := range out[from:] {
		seen[s.SessionID] = true
	}
	// omp's stopped sessions (ompdisk.go)
	out = append(out, n.ompOfflineRows(seen)...)
	// Cursor CLI's conversations, once Cursor is on for this computer (cursor_history.go); a running companion's rows
	// and the ones a Cursor pane runs are seen already.
	n.cursorPanes.SetLinked(linkedCursorPanes(rows))
	out = append(out, n.cursorOfflineRows(seen)...)
	for i := from; i < len(out); i++ {
		n.decorateIn(&out[i], pass)
		n.markStoppedIn(&out[i], pass) // read-only (stopped.go, #4754)
	}
	// Fileless compaction-done snapshots are the last-resort rows: the first-turn overflow heal removed the only
	// JSONL and started no replacement process, so at settle time no real source has a row for the id and the
	// snapshot publishes the settled Compaction=Done state (attached from n.state by decorateIn) so clients waiting
	// on the compaction receive done and can resend. It is appended only AFTER every real source — live panes and
	// agents, starting/switching rows, runtimes, assistant rows, external Claude processes, TRAE/Codex rows and the
	// offline JSONL scan — has run and marked its ids seen. If a real transcript or process reappears for the id
	// inside the 30-minute TTL (a resend wrote a fresh JSONL and the process exited), that real row wins with its
	// status, last reply and revision; inserting the idle snapshot first would mark the id seen and shadow the real
	// offline record's state, reply and version (#24951).
	for _, s := range n.compactDoneSnapshotRows(now) {
		if seen[s.SessionID] {
			continue
		}
		n.decorateIn(&s, pass)
		out = append(out, s)
		seen[s.SessionID] = true
	}
	n.inventory.SetRows(int32(max(peak, len(out))))
	// Terminal-owned Codex parents were already seen before history was added: over the whole list, before any row goes.
	n.linkCodexSidesIn(out, pass.rolloutFacts())
	reparentClaimedAgy(out, agyClaims, agyRuntimeIDs)
	resolveCodexHierarchy(out)
	// A conversation that moved between Claude Code and Codex is one row, the session running it now: the sessions it
	// ran in before are left out (engine_switch.go).
	var earlier map[string]bool
	if chains := n.state.engineHistories(); chains != nil {
		earlier = modelswitch.JoinStretches(out, chains)
	}
	// The rows kept move down over the dropped ones, in order.
	own := func() ownPersona { return pass.ownPersona(n) } // asked only for a row in an assistant's directory (#22961)
	var gitMemo gitops.PassMemo
	j = 0
	for i := range out {
		s := &out[i]
		if !s.Assistant && s.PaneID != "" && s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted {
			n.observedRunning(s.SessionID)
			n.noteGatewayRunning(s)
		}
		if earlier[s.SessionID] || !n.sessionSourceVisible(s, own) {
			continue
		}
		if sess := n.paneHerdrSession(s.PaneID); n.herdrSessionBlocked(sess) && !n.isAssistantSessionIn(s.SessionID, pass) && !n.listPolicy.KeepHas(s.SessionID) {
			n.noteHerdrSessionID(s.SessionID, sess)
			continue
		}
		if n.listBlockedIn(s.SessionID, s.Cwd, pass) {
			continue
		}
		if s.Status == proto.StatusWorking {
			n.cli(s.Agent).toolLoop(s, pass)
		}
		// The row leaves with a title it can show (#16343): whatever source named it may hold a whole opening prompt,
		// which the list would otherwise carry everywhere. Every lookup by title above has read the whole one already.
		s.Title = transcript.ListTitle(s.Title)
		if !pass.codexFacts().rowUnavailable(s.SessionID) {
			_, live := agents[s.SessionID]
			n.enrichListedWorkspace(s, live, func() {
				gitMemo.Fill(s, n.sessionWorkspaceCwd) // workspace cwd + git place memoized per pass
				// Only a live pane agent can carry a stale start cwd: its row Cwd is the shell's directory, while a Bash
				// `cd` moves the transcript's latest cwd. Offline/transcript/runtime rows already carry their latest cwd
				// (#2368), so they need no current_* pass and must not pay a transcript lookup per row.
				if a, live := agents[s.SessionID]; live {
					gitops.FillCurrentGitPlace(s, n.currentCwdForRow(s, a, pass)) // where the agent works now (#26986)
				}
			})
			s.CanFork = n.forkableIn(*s, pass) // "Branch to New Chat" (fork.go)
			if !s.CanFork && s.SourceKind == proto.SourceRuntime {
				runtimeextras.ClearForkCap(s)
			}
			n.claudeTakeoverRow(s)
		}
		if j != i {
			out[j] = *s
		}
		j++
	}
	clear(out[j:])
	if j == 0 {
		// No row kept is nil, as the list always was: sessions.changed says null, not []. The manager takes both as a
		// complete empty list (devicewire.SessionsListReply).
		n.foregroundStall.Observe(nil, now, nil)
		return nil
	}
	out = out[:j]
	n.finishAgyRows(out, agyConversations, agyRuntimeIDs, now, pass)
	// The desktop app's sessions once each: a transcript one went on from folds into its current row (#14394).
	if folds := n.offlineFolds(); len(folds.earlier) > 0 {
		if out = desktop.FoldEarlier(out, folds.earlier, folds.before, n.alwaysListed()); len(out) == 0 {
			n.foregroundStall.Observe(nil, now, nil)
			return nil // as above
		}
	}
	for i := range out {
		s := &out[i]
		if s.Capabilities != nil && s.Capabilities.IdleCompactIfFull && !n.eligibleAgyCompact(n.runtimes.ownerOf(s.SessionID), *s) {
			caps := *s.Capabilities // runtime rows share immutable capabilities
			caps.IdleCompactIfFull = false
			s.Capabilities = &caps
		}
		if !s.Assistant && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) &&
			(s.SourceKind == proto.SourceClaudeDesktop || s.AgentSurface == transcript.SurfaceDesktop) &&
			n.cli(s.Agent).desktopArchived(s.SessionID) {
			runtimeextras.SettleDownstreamArchived(s)
		}
	}
	parents, origins := n.offlineDesktop()
	desktop.LinkSideSessions(out, parents)             // the desktop app's side sessions under the sessions that started them (#5935)
	nodekit.LinkPersonaSides(out, n.state.sideLinks()) // and the side chats opened here under theirs (fork_side.go, #19005)
	// Orca's workers as their coordinator's children (orcaworkers.go, #25242).
	linkOrcaWorkers(out, orcaWorkerSigns{agents: agents, chats: n.orcaChatSessions(), dispatched: func(s *proto.Session) (string, bool) { return n.orcaDispatchedRow(s, agyRuntimeIDs) }})
	linkHostChildren(out, agents)               // herdr's sub-agent terminals under the pane that started them
	orcahost.LinkBotRuns(out, n.orcaBotHomes()) // an Orca bot's own runs under its Home Chat (orcabots.go, #16891)
	placeClaudeDesktop(out, origins, n.home)    // and in their projects (#8521)
	n.joinFolderSpaces(out, agents)             // one folder, one space, whichever app placed a session there (folderspace.go)
	if n.peer != nil {
		n.noteCheckpointEnds(out)
	}
	n.attachSessionRoutes(out, agents)
	if probe := n.foregroundStall.Observe(out, now, func(s *proto.Session) bool {
		return foregroundStallHostExcluded(s) ||
			pass.codexFacts().rowUnavailable(s.SessionID) || n.waitsForInput(s.SessionID)
	}); probe != nil {
		go n.captureForegroundStall(probe)
	}
	runtimeextras.SortNewestFirst(out)
	return out
}

// livePaneRow builds r.s, the row of one live pane. The order of the steps is the list's; what a step says is its CLI's.
func (n *Node) livePaneRow(ctx context.Context, r *listedPane) {
	id, a, s, pass, now := r.id, &r.a, &r.s, r.pass, r.now
	s.Cwd = n.reportedAgentCwd(ctx, id, *a)
	if !r.steps.status() {
		return
	}
	*s = proto.Session{
		SessionID: id, Cwd: s.Cwd, Status: a.AgentStatus, PaneID: a.PaneID, TabID: a.TabID,
		WorkspaceID: a.WorkspaceID, AgentName: a.Name, Title: a.Title, Agent: a.Agent,
		ExternalURL: a.ExternalURL, Chat: a.Chat, Topic: a.Topic, Dispatched: a.Dispatched,
	}
	if isStartScriptTitle(s.Title) {
		s.Title = ""
	}
	if r.pane.Kind == host.Botmux { // messages go through it, on no route of the CLI's
		if h := n.botmuxHost(); h != nil {
			s.SetBotmuxExternalTrigger(h.ExternalTriggerNotice())
			h.RefreshCapsAsync(r.pane.ID)
		}
	}
	if !r.steps.identify() {
		return
	}
	n.placeIn(s, *a)
	s.Ports = n.ports.PanePorts(a.PaneID)
	if !r.steps.placed() {
		return
	}
	n.hostNoticesIn(id, s, *a, pass)
	if !r.steps.readable() {
		return
	}
	n.mu.Lock()
	if n.driving[id] && s.Status == proto.StatusBlocked {
		s.Status = proto.StatusIdle
	}
	n.mu.Unlock()
	// Seed before runtime controls: a nil native row implies full terminal access, including keys.
	if h := n.hosts.Get(r.pane.Kind); h != nil && !drivesScreen(h) {
		s.Capabilities = &proto.SessionCapabilities{
			Read: true, Send: !r.parked, Terminal: false, Modes: proto.CanModes(false), Model: proto.Bool(false),
			Rewind: proto.Bool(false), RewindCode: proto.Bool(false),
		}
	} else if r.parked { // shown in its tab, picked from in its terminal (claudebg.go)
		s.Capabilities, s.ReadOnlyReason = &proto.SessionCapabilities{Read: true, Terminal: true}, claudeAgentsList
	}
	if s.Status == proto.StatusBlocked { // only while it still waits (not once the phone drives it)
		s.AttentionReason = a.Attention
	}
	rested := s.Status
	if why := n.lostFirstPrompt(id, s.Status); why != "" { // its first message did not go in (firstprompt.go)
		s.Status, s.AttentionReason = proto.StatusBlocked, why
	}
	if !r.parked && !n.isDriving(id) {
		if head := r.steps.dialog(rested); head != "" {
			s.Status, s.AttentionReason = proto.StatusBlocked, head
		}
	}
	// An allow its Claude did not take: the dialog it left holds the terminal, whatever herdr says (allowwatch.go).
	if head := n.allowDialog(id); head != "" && !r.parked && !n.isDriving(id) {
		s.Status, s.AttentionReason = proto.StatusBlocked, head
	}
	r.steps.settled()
	r.readTranscript()
	// A live CLI that worked with no transcript found: once it has for long, its page says so (transcript_missing.go).
	n.missingTranscripts.observe(id, !r.parked && r.path == "" && r.cli.owesTranscript(a.AgentStatus), now)
	if !r.steps.readable() {
		return
	}
	r.steps.modes()
	blockedSince := n.noteBlockedAt(id, s.Status == proto.StatusBlocked, now)
	if r.pane.Kind != host.Botmux && s.Status == proto.StatusBlocked && r.steps.workingOverBlocked(ctx, blockedSince) {
		s.Status, s.AttentionReason = proto.StatusWorking, ""
	}
	// The host's record of the answer (botmux's reply in the topic), unless the transcript has words well after it:
	// the session went on outside the host (a `claude --resume` in a terminal). Text written in the same turn
	// right after the reply (the sentinel, a closing line) comes within minutes.
	if words := transcript.WithoutBotmuxSentinel(a.LastText); words != "" && (a.LastTextAt.IsZero() || !r.meta.lastTextAt.After(a.LastTextAt.Add(hostTextSlack))) {
		s.LastText = snippet(words)
		// A message to the agent after the host's answer answered its question (#5096); a host that gives no time
		// for its answer is taken as the latest word.
		if !a.LastTextAt.IsZero() && r.meta.lastPromptAt.After(a.LastTextAt) {
			s.Asks = ""
		} else {
			s.Asks = closeout.AskOf(words)
		}
		s.AsksRead = true
	}
	r.steps.merge()
	if n.codexBlocked(id) {
		markCodexConflict(s)
	}
	if !s.Assistant && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) && r.steps.archived() {
		runtimeextras.SettleDownstreamArchived(s)
	}
	n.decorateIn(s, pass)
	r.steps.decorated()
	if !r.parked {
		n.terminalModelQueueRow(s)
	}
}

// readTranscript puts on the row what its transcript says, when the node has one.
func (r *listedPane) readTranscript() {
	n, id, s := r.n, r.id, &r.s
	p := n.transcriptPathIn(id, r.pass)
	if p == "" {
		return
	}
	st, err := r.pass.files().stat(p)
	if err != nil {
		return
	}
	m := n.meta(p, st)
	r.path, r.meta = p, m
	if sp := identity.SpaceAt(m.cwd); sp != "" {
		s.Space = sp
	}
	title, model := r.steps.said(m)
	if title != "" {
		s.Title = title
	}
	if s.Title == "" || s.Title == "Claude Code" && !m.titleManual {
		s.Title = ""
		untitled(s, m)
	}
	s.Model, s.LastText, s.UpdatedAt, s.Rev = model, snippet(m.lastText), lastUsed(m, st), st.Size()
	s.AgentSurface = m.surface
	s.Asks, s.AsksRead = m.asks, true // the list's last_text is only the reply's start (#5096)
	m.turnErr.set(s)
	m.putActivity(s)
	n.setSessionContext(s, m)
	s.ModelFallback = m.modelFallback
	s.WokeByTask = m.wake
	s.SetGoalTurn(m.goalTurn)
	if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
		s.Queued = m.queue // an idle agent has taken everything; stale entries are from outside the tail
	}
	// Background shells keep running after the turn ends; background subagents are listed as subagents.
	n.setBackground(s, m)
	n.setBackgroundWait(s) // bgwait.go (#6045, #13744)
	s.Loop, s.Goal, s.Plan = m.loop, m.goal, m.plan
	s.Subagents = n.subagentsInPass(id, r.pass.files())
	if m.agentIntroduced {
		s.SetAgentIntroduced(true)
	}
	n.orcaHeads.note(id, m.first, p) // a worker Orca dispatched (orcaworkers.go)
}

func (m quickMeta) claudeTurnOpen() bool { return m.claudeTurn && !m.turnClosed }
func (n *Node) claudeTranscriptOpen(id, path string, pass *listRound) bool {
	p := cmp.Or(path, n.transcriptPathIn(id, pass))
	st, err := pass.files().stat(p)
	return p != "" && err == nil && n.meta(p, st).claudeTurnOpen()
}

// decorateIn puts on a row what the node keeps of its session (pass nil: every lookup is fresh).
func (n *Node) decorateIn(s *proto.Session, pass *listRound) {
	s.AlsoOpenIn = n.alsoOpenIn(s.SessionID) // live in another host too (ownership.go)
	if s.PaneID != "" && s.Host == "" {
		s.Host = host.ParsePane(s.PaneID).Kind // the host it runs in (#2576)
	}
	st, hasState := n.decorateState(s, true)
	if hasState {
		s.Compaction = st.Compaction
		s.SetEngineHistory(st.EngineHistory) // engine_switch.go
	}
	pc, _ := n.ccPlugins.compaction(s.SessionID)
	n.hooks.ApplyIdleCompaction(s, pc.Started, pc.Pid, pc.ProcStart, ccPluginCompactionTTL, func() { n.ccPlugins.endCompaction(s.SessionID, pc.Pid) }, func() bool { return n.claudeTranscriptOpen(s.SessionID, "", pass) }, processAlive, time.Now())
	n.decorateModelRecovery(s) // node-owned recovery marker, and the shipped fallback-card projection (#7824)
	n.decorateAssistantExitError(s)
	if hasState && st.TaskExecution {
		classifyTaskTurnFailure(s)
	}
	ps := s.PendingSwitchValue()
	flight := s.Starting && ps != nil // a switch under way (switch_share.go listed): its own, as old as it is, until it ends
	if hasState && !flight {
		ps = st.PendingSwitch
	}
	late := n.switches().lateOf(s.SessionID) // its thread looked for still: under way, as old as it is, until the look ends
	if ps == nil {
		ps = n.unrecordedSwitch(s.SessionID)
	}
	if late != nil && (ps == nil || ps.Agent == "") {
		ps = late // a launcher of its engine picked meanwhile does not hide it
	}
	if ps != nil && !flight && late == nil && !n.switches().busy(s.SessionID) && time.Since(ps.At) > switchMaxAge {
		ps = nil // dropped by the next message that would carry it out: not shown as waiting meanwhile
	}
	var model *proto.QueuedModel
	if ps == nil {
		model = n.queuedModelRow(s.SessionID)
	}
	s.SetPendingChanges(ps, model)
	if s.Launcher == "" {
		s.Launcher = n.inferLauncher(s.SessionID)
	}
	n.setTerminalQuotaScope(s)
	n.normalizeSessionRowModel(s) // keep the echoed model for display, clearing stand-in markers ("<synthetic>")
	if s.ContextTokens > 0 && s.Launcher != "" && s.ModelFallback == nil {
		n.cli(s.Agent).fillWindow(s, pass.agyFacts())
	}
	n.addContextInventory(s, pass)
	if s.Title == "" && s.HerdrTabName() == "" {
		s.Title = filepath.Base(s.Cwd)
	}
	s.BypassAvailable = n.cli(s.Agent).canBypass(s, pass)
	if !s.AgentIntroduced() && s.IsAgentIntroduced() {
		s.SetAgentIntroduced(true)
	}
	n.modeRestartRow(s) // mode_restart.go
	n.ultracodeRow(s, pass)
	n.wakeEffortChange(s)
	n.assistantRewindCaps(s, st, pass)
}

// decorateState restores metadata recorded when Persona started the session.
func (n *Node) decorateState(s *proto.Session, managesModel bool) (sessionState, bool) {
	// A launcher describes the current process, even on a same-ID external resume.
	s.StartedByPersona = n.startedByPersona(s)
	st, ok := n.state.personaStart(s.SessionID)
	if ok {
		s.Launcher = st.Launcher
		if st.InheritedTitle != "" && !s.TitleManual && s.TitleSource != proto.TitleSourceManual {
			s.Title, s.TitleManual, s.TitleSource = st.InheritedTitle, true, proto.TitleSourceManual
		}
		s.SetCreationID(cmp.Or(st.TodoCreationID, legacyTodoCreationID(st.CreationID)))
		s.OffLauncher = n.offLauncher(s.SessionID) // its claude not started by Persona's command (offlauncher.go)
		if st.TaskExecution {
			classifyTaskTurnFailure(s)
		}
		if managesModel {
			// the model last asked for: a pick made in the app since it started (a switch, a launcher switch's model),
			// else the start's, never what a gateway's replies report (the apps' model pill names this one, #26534)
			model := cmp.Or(n.pickedModel(s.SessionID), st.Model)
			s.RequestedModel = &model
		}
		if sp := identity.SpaceAt(st.Cwd); sp != "" {
			s.Space = sp
		}
		n.restoreSessionCwd(s, st)
		if st.IsSubagent && !s.Assistant {
			n.applySubagentState(s, st.ParentSessionID, st.ParentMachineID, st.SubagentOrigin)
		}
		n.cli(s.Agent).restored(s, st)
	} else if managesModel && n.state != nil {
		if raw, exists := n.state.get(s.SessionID); exists && raw.ExternalResume && raw.Launcher == "" {
			if model := cmp.Or(n.pickedModel(s.SessionID), raw.Model); model != "" {
				s.RequestedModel = &model
			}
		}
	}
	return st, ok
}

// legacyTodoCreationID keeps to-do auto-linking working on pre-upgrade records (agent_start stored the todo_ ID in
// CreationID) without leaking opaque sharing creation IDs onto proto.Session.Hierarchy.CreationID.
func legacyTodoCreationID(id string) string {
	if strings.HasPrefix(id, "todo_") {
		return id
	}
	return ""
}

// An assistant row without a pane uses its recorded directory across a cd
// (#2368). A backend Orca pane always uses its observed directory.
func (n *Node) restoreSessionCwd(s *proto.Session, st sessionState) {
	needsObservedCwd := st.OrcaBackendWorkspace && host.ParsePane(s.PaneID).Kind == host.Orca
	if !needsObservedCwd && (s.Cwd == "" || s.PaneID == "" && identity.IsAssistantDir(st.Cwd)) && !n.unlistedAssistantDir(st.Cwd) {
		s.Cwd = st.Cwd
	}
}

func (n *Node) applySubagentState(s *proto.Session, parentSID, parentMID, origin string) {
	if s == nil {
		return
	}
	if s.Status == proto.StatusBlocked {
		// Preserve #4494: blocked subagents stay surfaced as top-level rows with asking_parent_session_id.
		if parentSID != "" && s.AskingParentSessionID() == "" {
			s.SetAskingParentSessionID(parentSID)
		}
		return
	}
	s.IsSubagent = true
	if s.ParentSessionID == "" && parentSID != "" {
		s.ParentSessionID = parentSID
	}
	n.mu.Lock()
	localMid := n.machineID
	n.mu.Unlock()
	if parentMID != "" && localMid != "" && parentMID == localMid {
		parentMID = ""
	}
	s.SetSubagentProvenance(
		cmp.Or(s.ParentMachineID(), parentMID),
		s.A2ATaskID(),
		cmp.Or(s.SubagentOrigin(), origin),
	)
}

func snippet(s string) string {
	return snippetLimit(s, 200)
}

func snippetLimit(s string, most int) string { return hooks.Snippet(s, most) }

// pollAgents refreshes the hosts' state every second (only those due) and pushes sessions.changed on visible changes. Each
// watcher host is snapshotted on its own stream's changes and at most every slowSnapshot while live, independently of the
// other hosts: a herdr-core event never snapshots herdr and vice versa.
func (n *Node) pollAgents(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	last := map[string]time.Time{} // host kind → its last snapshot
	backoff := panes.NewHostFailBackoff()
	var listed time.Time
	for {
		sigs := n.signalSnapshot()
		kicked, ok := nextChange(ctx, t.C, sigs, listed)
		if !ok {
			return
		}
		now := time.Now()
		var due []host.Host
		for _, h := range n.hosts.All() {
			if backoff.Skip(h.Kind(), now, kicked[h.Kind()]) {
				continue
			}
			if n.hostDue(h.Kind(), last[h.Kind()], kicked[h.Kind()]) {
				due = append(due, h)
			}
		}
		// Host failures leave the last agent snapshot in place.
		if len(due) > 0 {
			failed, _ := n.refreshHostsWithFailures(ctx, due...)
			now = time.Now()
			for _, h := range due {
				last[h.Kind()] = now
				backoff.Record(h.Kind(), failed[h.Kind()], now)
			}
		}
		gen := n.outsideListGen.Load()
		pass := n.newPollRound()
		list := n.sessionListIn(ctx, false, pass)
		listed = time.Now()
		decision := n.writerSnapshotDecision(pass.codexFacts())
		if n.outsideListGen.Load() != gen || decision.retry {
			gen = n.outsideListGen.Load()
			pass = n.newPollRound()
			list = n.sessionListIn(ctx, false, pass)
			listed = time.Now()
			decision = n.writerSnapshotDecision(pass.codexFacts())
		}
		if revs := n.publishGen(list, gen, n.sessionListIncompleteWithWriters(pass, true, decision.incomplete)); len(revs) > 0 {
			n.ports.Kick() // a tool call ran: it may have started (or stopped) a server (ports.go)
		}
		n.feedOwnerLines(list, pass) // the lines the Agents' transcripts gained, for the manager alone (ownerlines.go)
	}
}

func (n *Node) publish(list []proto.Session, incomplete bool) map[string]int64 {
	return n.publishChecked(list, incomplete, false, 0)
}

func (n *Node) publishGen(list []proto.Session, gen uint64, incomplete bool) map[string]int64 {
	return n.publishChecked(list, incomplete, true, gen)
}

func (n *Node) publishChecked(list []proto.Session, incomplete, checkGen bool, gen uint64) map[string]int64 {
	if n.botmuxPending() || !n.canPublishSessionList() {
		n.noteSessionGateDrop("publish")
		return nil
	}
	if checkGen && n.outsideListGen.Load() != gen {
		return nil
	}
	list = n.visibleSessions(list)
	if checkGen && n.outsideListGen.Load() != gen {
		return nil
	}
	revs, changed, accepted := n.inventory.Record(list, incomplete, time.Now(), checkGen, &n.outsideListGen, gen)
	if !accepted {
		return nil
	}
	if n.peer == nil {
		return revs
	}
	if changed {
		n.sent.Send(n.peer, list, incomplete, n.managerListPatch.Load(), checkGen, &n.outsideListGen, gen)
	} else if len(revs) > 0 {
		n.sent.SendRevs(n.peer, revs)
	}
	return revs
}

var (
	sessionGateLogEvery = 30 * time.Second
	sessionGateWarnAt   = 30 * time.Second
)

func (n *Node) sessionGateReason() string {
	switch {
	case n.sessionListingPending.Load():
		return "sessionListingPending"
	case n.botmuxPending():
		return "botmuxPending"
	case n.personaStartedSessionsOnly.Load() && n.state.isLoading():
		return "persona_state_loading"
	default:
		return "gate_closed"
	}
}

func (n *Node) noteSessionGateDrop(source string) {
	now := time.Now()
	reason := n.sessionGateReason()
	n.mu.Lock()
	if n.gateClosedSince.IsZero() {
		n.gateClosedSince = now
	}
	n.gateDropCount++
	if !n.gateDropLogAt.IsZero() && now.Sub(n.gateDropLogAt) < sessionGateLogEvery {
		n.mu.Unlock()
		return
	}
	dropped := n.gateDropCount
	closedFor := now.Sub(n.gateClosedSince)
	n.gateDropCount = 0
	n.gateDropLogAt = now
	n.gateLoggedDrop = true
	n.mu.Unlock()
	if n.logger == nil {
		return
	}
	if closedFor >= sessionGateWarnAt {
		n.logger.Printf("WARNING: session list publish blocked for %s (%s; source=%s, dropped=%d): hub cache may lag until node.configure or sessions.list opens the gate",
			closedFor.Round(time.Millisecond), reason, source, dropped)
		return
	}
	n.logger.Printf("session list publish deferred while gate pending (%s; source=%s, dropped=%d, closed=%s)",
		reason, source, dropped, closedFor.Round(time.Millisecond))
}

func (n *Node) canPublishSessionList() bool {
	return !n.sessionListingPending.Load() && (!n.personaStartedSessionsOnly.Load() || !n.state.isLoading())
}

func (n *Node) sessionConfigReceived() {
	if n.sessionListingPending.Swap(false) {
		if n.sessionConfigReady != nil {
			close(n.sessionConfigReady)
		}
		n.mu.Lock()
		logged := n.gateLoggedDrop
		closedFor := time.Since(n.gateClosedSince)
		dropped := n.gateDropCount
		n.gateLoggedDrop = false
		n.gateDropCount = 0
		n.mu.Unlock()
		if logged && n.logger != nil {
			n.logger.Printf("session list gate opened after %s (suppressed=%d)", closedFor.Round(time.Millisecond), dropped)
		}
	}
}

// visibleSessions is the list sent to the manager. Keep the full inventory for node operations such as update safety.
func (n *Node) visibleSessions(list []proto.Session) []proto.Session {
	visible, _ := n.visibleSessionsWithCounts(list)
	return visible
}

// visibleSessionsWithCounts is visibleSessions together with the Persona-only filter accounting: the full inventory
// size, the rows kept and the rows hidden. The counts ride the sessions.list reply so the hub can show how many
// sessions the filter hides on the computer's Work page.
func (n *Node) visibleSessionsWithCounts(list []proto.Session) ([]proto.Session, devicewire.PersonaFilterCounts) {
	counts := devicewire.PersonaFilterCounts{On: n.personaStartedSessionsOnly.Load(), Total: len(list)}
	if !counts.On {
		counts.Shown = len(list)
		return list, counts
	}
	visible := []proto.Session{}
	for i := range list {
		if row := &list[i]; n.startedByPersona(row) {
			visible = append(visible, *row)
			visible[len(visible)-1].StartedByPersona = true
		}
	}
	counts.Shown = len(visible)
	counts.Hidden = counts.Total - counts.Shown
	return visible, counts
}

// startedByPersona resolves the original session launch for live rows, filtering and history.
func (n *Node) startedByPersona(row *proto.Session) bool {
	if owned, known := n.state.launchOrigin(row.SessionID); known {
		return owned
	}
	if row.StartedByPersona {
		return true
	}
	transcript := n.runtimes.transcriptOf(row.SessionID)
	return transcript != "" && n.state.ownsLaunch(transcript)
}

func (n *Node) listBlockedIn(sid, cwd string, pass *listRound) bool {
	if n.herdrSessionIDBlocked(sid) {
		return true
	}
	return cwd != "" && n.claudeDirsOwner().CwdBlocked(cwd) && !n.isAssistantSessionIn(sid, pass) && !n.listPolicy.KeepHas(sid)
}

// Keep the start response and later inventory snapshots in step with the owning daemon.
func (n *Node) codexPaneControls(s *proto.Session, rollout quickMeta) {
	id := s.SessionID
	owner, ownerThread, ownerErr := n.codexOwner(id)
	if ownerErr == nil {
		ownerThread.checklist.Apply(s, rollout.codexPlanAt)
		if ownerThread.model != "" {
			s.Model = ownerThread.model
		}
	}
	n.codexRewindRow(id, s)
	// Send now reconciles through a ready app-server route (steer + queue removal, #21867).
	// Rows without one leave the pointer nil so the Web agent fallback still offers the action
	// and the node answers send_now_unsupported honestly.
	if ownerErr == nil && owner != nil && owner.wire != nil && ownerThread.id != "" && !ownerThread.archived && s.Capabilities != nil {
		s.Capabilities.QueueSendNow = proto.Bool(true)
		// Project the app-server persistent queue (warmed by queue/add and thread/queue/changed)
		// so Web renders queued rows and Send now on the default terminal route too (#21867).
		owner.projectQueue(s, ownerThread)
	}
	if withdrawn := n.withdrawnQueuedIDs(id); len(withdrawn) > 0 {
		s.SetWithdrawnQueuedIDs(withdrawn)
	}
	if c, thread, driven := n.codexEffortThread(id); driven {
		s.Model = n.codexModelNow(id, c, thread, s.Model)
		s.Capabilities.Model = proto.Bool(true)
	}
	n.codexEffortRow(id, &s.Efforts, &s.Effort, rollout) // joined on its app-server: its effort (codex_effort.go)
	n.codexTerminalRow(id, s, rollout)                   // on the terminal route: typed /model (codex_terminal_modes.go)
	n.codexSpeedRow(s)
	if s.ServiceTier == "" {
		s.ServiceTier = rollout.speed.Tier
	}
}

func (n *Node) agyRuntimeSubagentStopped(s *proto.Session, conversation string) bool {
	h := n.runtimes.ownerOf(s.SessionID)
	localAgy := localAgyCompactionRuntime(h)
	var active, known, lockFreeOrMissing bool
	if localAgy && !agyStopped(s.Status) && !s.Starting && !isAgyDesktopRow(*s) {
		h.mu.Lock()
		active, known = h.agyACPActive[s.SessionID]
		h.mu.Unlock()
		if known && !active {
			root := h.agyDataDir()
			if !agyHasConversation(root, conversation) {
				root = n.agyRootKnownFor(conversation)
			}
			lock := agyPresenceLockProbe(filepath.Join(root, "presence", conversation+".lock"))
			lockFreeOrMissing = lock == agyLockFree || lock == agyLockMissing
		}
	}
	return agysubagent.ShouldMarkStopped(agyStopped(s.Status), s.Starting, isAgyDesktopRow(*s), localAgy, known, active, lockFreeOrMissing)
}
