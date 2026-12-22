package node

import (
	"cmp"
	"context"
	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyplan"
	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// listKey computes the same key when there is no previous size to reuse.
func listKey(list []proto.Session) string { return nodekit.ListKey(list, 0) }

// workingRowDropLog throttles the "a working row was dropped" line to one per conversation a minute (session id -> last log).
var workingRowDropLog sync.Map

// hostTextSlack: the transcript's words this long after the host's record of the answer still belong to that turn.
const hostTextSlack = 10 * time.Minute

// hostNotices applies what the host says beyond the state: a failure notice (FailureReason, the state stays the
// turn's), and an attention the agent is past. A host clears its notices only when a message comes through it.
func (n *Node) hostNotices(id string, s *proto.Session, a host.Agent) {
	n.hostNoticesIn(id, s, a, nil)
}

func (n *Node) hostNoticesIn(id string, s *proto.Session, a host.Agent, pass *codexListPass) {
	if a.Failure == "" && a.AttentionAt.IsZero() {
		return
	}
	var promptAt time.Time
	if p := n.transcriptPathIn(id, pass); p != "" {
		if st, err := pass.stat(p); err == nil {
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

// sessionList returns live herdr sessions plus recent offline transcripts. One lookup pass (codexListPass) serves the
// whole rebuild, sharing rollout stats, Antigravity transcript metadata and the assistant's project name.
func (n *Node) sessionList(ctx context.Context, refreshAgents bool) []proto.Session {
	return n.sessionListIn(ctx, refreshAgents, newCodexListPass())
}

func (n *Node) sessionListWithCompleteness(ctx context.Context, refreshAgents bool) ([]proto.Session, bool) {
	pass := newCodexListPass()
	list := n.sessionListIn(ctx, refreshAgents, pass)
	return list, n.sessionListIncomplete(pass, true) || ctx.Err() != nil
}

func (n *Node) sessionListIncomplete(pass *codexListPass, recordLog bool) bool {
	unavailableHomes := 0
	var snap runtimeListSnapshot
	if pass != nil {
		unavailableHomes = len(pass.unavailableHomes)
		snap = pass.runtimeSnap
	}
	unlistedName, unlistedRuntime := n.runtimes.incompleteSince(snap)
	if unlistedRuntime && unlistedName == "" {
		unlistedName = "unknown"
	}
	writersIncomplete := n.writersIncomplete(pass)
	incomplete := unavailableHomes > 0 || unlistedRuntime || writersIncomplete
	if recordLog {
		if prev := n.listIncomplete.Swap(incomplete); prev != incomplete {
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

// sessionListIn is sessionList looking up through pass (nil: each time).
func (n *Node) sessionListIn(ctx context.Context, refreshAgents bool, pass *codexListPass) []proto.Session {
	if refreshAgents {
		_ = n.refreshHosts(ctx)
	}
	n.mu.Lock()
	agents := make(map[string]host.Agent, len(n.agents))
	curTraexLive := map[string]bool{}
	for id, agent := range n.agents {
		agents[id] = agent
		if agent.Agent == traexAgent {
			curTraexLive[id] = true
		}
	}
	var stoppedTraex []string
	for id := range n.traexLive {
		if !curTraexLive[id] {
			stoppedTraex = append(stoppedTraex, id)
		}
	}
	n.traexLive = curTraexLive
	onList := n.onAgentsList // replaced whole with n.agents (setAgentsAt), never changed in place
	n.mu.Unlock()
	n.missingTranscripts.keepOnly(func(id string) bool { _, live := agents[id]; return live })

	n.checkMissingQueuedModels(agents)

	// Hand the row agents to the pass so per-row transcript lookup can skip the TRAE probe for non-TRAE rows.
	if pass != nil {
		if n.codices != nil {
			pass.index = &n.codices.index
		}
		pass.agentKinds = make(map[string]string, len(agents))
		for id, a := range agents {
			pass.agentKinds[id] = a.Agent
		}
	}

	agyConversations := map[string]string{}
	agyRuntimeIDs := map[string]string{}
	for id, agent := range agents {
		if agent.Agent == agyAgent {
			if conversation := n.agyConversation(id, agent.PaneID); conversation != "" {
				agyConversations[id] = conversation
				if !agyStopped(agent.AgentStatus) {
					agyRuntimeIDs[id] = agyAgent + "-" + conversation
				}
			}
		}
	}

	// One slice for the whole list, sized from the last one, filtered where it is (#2826): grown from nil and copied again
	// into the rows kept, with the runtimes' rows in a third, a list of 300 rows (1,520 bytes each) took about 4.8 MB.
	size := int(n.listRows.Load())
	out := make([]proto.Session, 0, size+4) // room for a few new sessions; more regrow it once
	seen := make(map[string]bool, size)
	cursorLinked := map[string]string{} // cursor-cli-<uuid> -> the pane row running it (cursor_pane.go)
	livePanes := map[string]bool{}      // panes whose screens are read for a dialog
	liveBusyAgy := map[string]bool{}
	liveAgyPanes := map[string]bool{}
	now := time.Now()
	paneDeadline := now.Add(n.codexHomeListBudget())
	// In id order, not the map's: the list is sorted by UpdatedAt with a stable sort, and rows that tie on it (live panes
	// with no transcript yet all have none) came out in a new order on every pass, each one a whole new list for the hub.
	for _, id := range slices.Sorted(maps.Keys(agents)) {
		a := agents[id]
		cwd := n.reportedAgentCwd(ctx, id, a)
		codexPaneHome := ""
		if a.Agent == "codex" && n.codices != nil && !isCodexWaitID(id) {
			codexPaneHome = n.codexHomeOf(id)
		}
		emitUnavailableCodex := func() {
			base := proto.Session{SessionID: id, Agent: a.Agent, Cwd: cwd, Title: a.Title}
			if last, ok := n.lastCodexRow(id); ok {
				base = last
			}
			out = append(out, n.unavailableCodexRow(base))
			if pass != nil {
				if pass.unavailable == nil {
					pass.unavailable = map[string]bool{}
				}
				pass.unavailable[id] = true
			}
			seen[id] = true
		}
		if codexPaneHome != "" &&
			(host.ParsePane(a.PaneID).Kind == host.Herdr || host.ParsePane(a.PaneID).Kind == host.HerdrCore) &&
			!n.liveCodexHomeReady(id, paneDeadline, pass) {
			emitUnavailableCodex()
			continue
		}
		if !onList[id] { // a pane on Claude's agents list stays idle: the transcript is its parked session's (claudebg.go)
			a.AgentStatus = n.liveStatusIn(id, a, now, pass)
		}
		s := proto.Session{
			SessionID: id, Cwd: cwd, Status: a.AgentStatus, PaneID: a.PaneID, TabID: a.TabID,
			WorkspaceID: a.WorkspaceID, AgentName: a.Name, Title: a.Title, Agent: a.Agent,
			ExternalURL: a.ExternalURL, Chat: a.Chat, Topic: a.Topic, Dispatched: a.Dispatched,
		}
		if isStartScriptTitle(s.Title) {
			s.Title = ""
		}
		if a.Agent == "codex" && isCodexWaitID(id) { // opened with no first message: no thread, no transcript yet (codex_waiting.go)
			n.placeIn(&s, a)
			codexWaitRow(&s, a)
			if w := n.codexWaitByID(id); w != nil {
				s.UpdatedAt = w.began.UTC()
				if w.manual && s.HerdrTabName() != "" {
					s.Title = s.HerdrTabName()
				}
			}
			n.decorateIn(&s, pass)
			out = append(out, s)
			seen[id] = true
			continue
		}
		pane := host.ParsePane(a.PaneID)
		viaBotmux := pane.Kind == host.Botmux
		if viaBotmux {
			if h := n.botmuxHost(); h != nil {
				s.SetBotmuxExternalTrigger(h.ExternalTriggerNotice())
				h.RefreshCapsAsync(pane.ID)
			}
		}
		switch {
		case viaBotmux && (a.Agent == "codex" || a.Agent == traexAgent):
			// The thread's name, else botmux's title of the topic; messages go through botmux, neither route.
			if a.Agent == "codex" {
				t, ok := n.codexTitleIn(id, pass)
				if !ok {
					emitUnavailableCodex()
					continue
				}
				if t != "" {
					s.Title = t
				}
			} else if t := n.traexTitle(id); a.Agent == traexAgent && t != "" {
				s.Title = t
			}
		case a.Agent == "codex":
			t, ok := n.codexTitleIn(id, pass)
			if !ok {
				emitUnavailableCodex()
				continue
			}
			s.Title = t                                       // the terminal title is "dots | codex | Ready"
			s.CodexRoute, s.CodexRouteNote = n.codexRoute(id) // codex_daemon.go
		case a.Agent == traexAgent:
			s.Title = n.traexTitle(id) // the thread's name; the terminal title adds " | <directory>"
			s.CodexRoute, s.CodexRouteNote = codexRouteTerminal, "TRAE CLI 没有共享的 app-server"
		}
		n.placeIn(&s, a)
		s.Ports = n.portsOf(a.PaneID)
		if a.Agent == "codex" && s.Status == proto.StatusWorking && n.codexTurnOverIn(id, time.Now(), pass) {
			s.Status = proto.StatusDone
		}
		if codexPaneHome != "" && pass.homeUnavailable(codexPaneHome) {
			emitUnavailableCodex()
			continue
		}
		n.hostNoticesIn(id, &s, a, pass)
		if codexPaneHome != "" && pass.homeUnavailable(codexPaneHome) {
			emitUnavailableCodex()
			continue
		}
		n.mu.Lock()
		if n.driving[id] && s.Status == proto.StatusBlocked {
			s.Status = proto.StatusIdle
		}
		n.mu.Unlock()
		// Seed before runtime controls: a nil native row implies full terminal access, including keys.
		if h := n.hosts.Get(pane.Kind); h != nil && !drivesScreen(h) {
			s.Capabilities = &proto.SessionCapabilities{
				Read: true, Send: !onList[id], Terminal: false, Modes: proto.CanModes(false), Model: proto.Bool(false),
				Rewind: proto.Bool(false), RewindCode: proto.Bool(false),
			}
		} else if onList[id] { // its pane is on Claude's agents list: shown in its tab, picked from in its terminal (claudebg.go)
			s.Capabilities, s.ReadOnlyReason = &proto.SessionCapabilities{Read: true, Terminal: true}, claudeAgentsList
		}
		if s.Status == proto.StatusBlocked { // only while it still waits (not once the phone drives it)
			s.AttentionReason = a.Attention
		}
		// Resting is what its host says, before a lost first message marks the row blocked: the dialog that kept the
		// message out is read and named, not only the generic sentence.
		resting := restingClaude(a, s.Status)
		if why := n.lostFirstPrompt(id, s.Status); why != "" { // its first message did not go in (firstprompt.go)
			s.Status, s.AttentionReason = proto.StatusBlocked, why
		}
		oscBlocked := a.Agent == "claude" && a.OSC7501 != nil && a.OSC7501.Authoritative &&
			a.OSC7501.State == dialogwire.OSC7501Blocked
		restingCodex := restingCodexPane(a, s.Status)
		if (resting || oscBlocked || restingCodex) && !onList[id] && !n.isDriving(id) {
			livePanes[a.PaneID] = true
			head := ""
			if restingCodex {
				head = n.restingDialogOn(id, a.PaneID, true)
			} else {
				head = n.claudeDialogOn(id, a, resting)
			}
			if head != "" {
				s.Status, s.AttentionReason = proto.StatusBlocked, head
			}
		} else if s.Status == proto.StatusBlocked && !onList[id] && !n.isDriving(id) {
			n.lookForPluginAsk(id, a) // the read above skips it: only for "Turn on the plugin …?" (claudeplugin_ask.go)
		}
		// An allow its Claude did not take: the dialog it left holds the terminal, whatever herdr says (allowwatch.go).
		if head := n.allowDialog(id); head != "" && !onList[id] && !n.isDriving(id) {
			s.Status, s.AttentionReason = proto.StatusBlocked, head
		}
		if !onList[id] { // the list's prompt is no suggestion of its
			s.Suggestion = n.noteStatus(id, a.Agent, a.PaneID, s.Status) // suggestion.go
			if a.Agent == "claude" {
				n.atRest(id, s.Status)
			}
		}
		// textAt: when the transcript last had the agent's words; rollout: a Codex pane's rollout meta, for its effort.
		var textAt, promptAt time.Time
		var rollout quickMeta
		var rolloutPath string
		if a.Agent == traexAgent && s.Status != proto.StatusWorking {
			n.traexRefreshHistory(id)
		}
		if p := n.transcriptPathIn(id, pass); p != "" {
			if st, err := pass.stat(p); err == nil {
				m := n.meta(p, st)
				if sp := identity.SpaceAt(m.cwd); sp != "" {
					s.Space = sp
				}
				rolloutPath = p
				textAt = m.lastTextAt
				rollout = m
				if a.Agent == "claude" {
					rollout.turnOpen = m.claudeTurn // Claude stores its open turn separately from Codex.
				}
				if m.title != "" && a.Agent != "codex" && a.Agent != traexAgent {
					s.Title = m.title
				}
				if s.Title == "" || s.Title == "Claude Code" && !m.titleManual {
					s.Title = ""
					untitled(&s, m)
				}
				s.Model, s.LastText, s.UpdatedAt, s.Rev = m.model, snippet(m.lastText), lastUsed(m, st), st.Size()
				s.AgentSurface = m.surface
				s.Asks, s.AsksRead = m.asks, true // the list's last_text is only the reply's start (#5096)
				promptAt = m.lastPromptAt
				if a.Agent != "codex" && a.Agent != traexAgent {
					s.Model = n.shownModel(id, m.model) // the pick made in the app until a reply shows the real one (model_switch.go)
				}
				m.turnErr.set(&s)
				m.putActivity(&s)
				n.setSessionContext(&s, m)
				s.ModelFallback = m.modelFallback
				s.WokeByTask = m.wake
				s.SetGoalTurn(m.goalTurn)
				if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
					s.Queued = m.queue // an idle agent has taken everything; stale entries are from outside the tail
				}
				// Background shells keep running after the turn ends; background subagents are listed as subagents.
				n.setBackground(&s, m)
				n.setBackgroundWait(&s) // bgwait.go (#6045, #13744)
				s.Loop, s.Goal, s.Plan = m.loop, m.goal, m.plan
				s.Subagents = n.subagentsInPass(id, pass)
				if m.agentIntroduced {
					s.SetAgentIntroduced(true)
				}
				n.orcaHeads.note(id, m.first, p) // a worker Orca dispatched (orcaworkers.go)
			}
		}
		// A live Claude that worked with no transcript found: once it has for long, its page says so (transcript_missing.go).
		n.missingTranscripts.observe(id, !onList[id] && claudeWorked(a.Agent, a.AgentStatus) && rolloutPath == "", now)
		if codexPaneHome != "" && pass.homeUnavailable(codexPaneHome) {
			emitUnavailableCodex()
			continue
		}
		if a.Agent == traexAgent {
			if t, ok := n.traexThread(id); ok {
				if s.Title == "" && t.Title != "" {
					s.Title = t.Title
				}
				if s.Model == "" {
					s.Model = t.Model
				}
				if updated := t.updated(); !updated.IsZero() {
					if rollout.activity.IsZero() && (s.UpdatedAt.IsZero() || rolloutPath != "") {
						// Projected history with no turns yet has a synthetic file mtime; keep the database timestamp.
						s.UpdatedAt = updated
					} else if s.UpdatedAt.IsZero() || updated.After(s.UpdatedAt) {
						s.UpdatedAt = updated
					}
				}
			}
		}
		if a.Agent != "codex" && a.Agent != traexAgent {
			n.terminalModesRow(&s, rollout)
		}
		blockedSince := n.noteBlockedAt(id, s.Status == proto.StatusBlocked, now)
		if a.Agent == "codex" && host.ParsePane(a.PaneID).Kind != host.Botmux && s.Status == proto.StatusBlocked &&
			n.codexRolloutWorkingOverBlocked(ctx, id, a.PaneID, rolloutPath, rollout, blockedSince, now) {
			s.Status = proto.StatusWorking
			s.AttentionReason = ""
		}
		if a.Agent == "claude" && host.ParsePane(a.PaneID).Kind != host.Botmux && s.Status == proto.StatusBlocked &&
			n.claudeTranscriptWorkingOverBlocked(ctx, id, a, rolloutPath, rollout, blockedSince, now) {
			s.Status = proto.StatusWorking
			s.AttentionReason = ""
		}
		// The host's record of the answer (botmux's reply in the topic), unless the transcript has words well after it:
		// the session went on outside the host (a `claude --resume` in a terminal). Text written in the same turn
		// right after the reply (the sentinel, a closing line) comes within minutes.
		if words := transcript.WithoutBotmuxSentinel(a.LastText); words != "" && (a.LastTextAt.IsZero() || !textAt.After(a.LastTextAt.Add(hostTextSlack))) {
			s.LastText = snippet(words)
			// A message to the agent after the host's answer answered its question (#5096); a host that gives no time
			// for its answer is taken as the latest word.
			if !a.LastTextAt.IsZero() && promptAt.After(a.LastTextAt) {
				s.Asks = ""
			} else {
				s.Asks = closeout.AskOf(words)
			}
			s.AsksRead = true
		}
		if a.Agent == "codex" {
			if o := n.codexHook(id); o.pane == a.PaneID && pane.Kind != host.Botmux {
				if _, _, err := n.codexOwner(id); err == errCodexNoOwner {
					o.apply(&s, rollout)
				}
			}
			n.codexPaneControls(&s, rollout)
		} else if a.Agent == "claude" {
			n.claudeTerminalSpeedRow(&s, rollout)
		}
		if piFamily(a.Agent) {
			n.mergePiRow(&s) // its conversation is the extension's (pi.go)
		}
		switch {
		case a.Agent == opencodeAgent:
			s.Title = opencodeTitle(a.Title)
			n.mergeOpencodeRow(&s) // its conversation is the plugin's (opencode.go)
		case a.Agent == cursorAgent || a.Agent == agyAgent:
			// Herdr drives the pane (agent.prompt, the keys). Agy can also read its verified conversation (workagent.go).
			// Its mode, effort and model are its start's, so no chips (session.modes refuses, workAgentCalls); every other
			// operation stays as for a terminal row that says none. Not on a stopped one, which says none (stoppedAgent).
			if s.Capabilities == nil && s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted {
				caps := &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true, Terminal: true, Modes: proto.CanModes(false)}
				if a.Agent == agyAgent {
					caps.QueueEdit = proto.Bool(false)
					caps.QueueSendNow = proto.Bool(true)
				}
				s.Capabilities = caps
			}
			if a.Agent == cursorAgent {
				n.decorateCursorPane(&s, id, a, seen, cursorLinked) // its linked conversation (cursor_pane.go)
			}
			hasRuntimeRow := false
			var companionPreview agyPreview
			if runtimeID := agyRuntimeIDs[id]; runtimeID != "" {
				seen[runtimeID] = true
				if runtimeRow, preview, ok := n.runtimes.agyPaneRuntimeRow(runtimeID); ok {
					hasRuntimeRow = true
					companionPreview = preview
					if runtimeRow.AgentIntroduced() {
						s.SetAgentIntroduced(true)
					}
					if s.Model == "" {
						s.Model = runtimeRow.Model
					}
					if s.ContextTokens == 0 && runtimeRow.ContextTokens > 0 {
						s.ContextTokens = runtimeRow.ContextTokens
					}
					if s.ContextWindow == 0 && runtimeRow.ContextWindow > 0 {
						s.ContextWindow = runtimeRow.ContextWindow
					}
					if s.OutputTokensValue() == 0 && runtimeRow.OutputTokensValue() > 0 {
						s.SetOutputTokens(int(runtimeRow.OutputTokensValue()))
					}
					if s.UpdatedAt.IsZero() && !runtimeRow.UpdatedAt.IsZero() {
						s.UpdatedAt = runtimeRow.UpdatedAt
					}
					if s.Status != proto.StatusWorking {
						if s.TurnError == "" {
							s.TurnError = runtimeRow.TurnError
						}
						if s.TurnErrorKind == "" {
							s.TurnErrorKind = runtimeRow.TurnErrorKind
						}
						if s.TurnErrorCode == "" {
							s.TurnErrorCode = runtimeRow.TurnErrorCode
						}
						if s.TurnErrorResetsAt == nil && runtimeRow.TurnErrorResetsAt != nil {
							resetsAt := *runtimeRow.TurnErrorResetsAt
							s.TurnErrorResetsAt = &resetsAt
						}
						if !s.TurnErrorAfterWork {
							s.TurnErrorAfterWork = runtimeRow.TurnErrorAfterWork
						}
						if !s.TurnErrorResumes {
							s.TurnErrorResumes = runtimeRow.TurnErrorResumes
						}
					}
					s.Plan = agyplan.Fresher(s.Plan, runtimeRow.Plan)
					// The companion has already applied the native rewind cut.
					agy.NewBackgroundTasks(runtimeRow.Background, runtimeRow.BackgroundEnded()).Apply(&s)
					n.agyRuntimeTaskLogs(&s, agyConversations[id], pass)
					if bd := runtimeRow.ContextBreakdown(); bd != nil {
						if existing := s.ContextBreakdown(); existing == nil || existing.Source != proto.ContextBreakdownExact {
							s.SetContextBreakdown(bd)
						}
					}
				}
			}
			if a.Agent == agyAgent {
				conversation := agyConversations[id]
				if s.Capabilities != nil && s.Capabilities.Send && n.runtimes.agyPaneRenameConn(conversation, n.agyRootKnownFor(conversation), n.agyDataRoot()) != nil {
					s.Capabilities.Rename = proto.Bool(true)
				}
				u, readable := n.agyTranscriptMetaForList(conversation, pass)
				if readable {
					// A turn that ended with nothing after its input: the error agy showed only on its screen
					// (agyscreenerror.go), read once for that input.
					turn := u.Turn()
					n.agyReadScreenError(id, a.PaneID, conversation, s.Status, turn, u.completeRead, now)
					var screenErrs int64
					turn, screenErrs = n.agyTurnScreenError(conversation, turn)
					u.SetTurn(turn)
					// Rev changes whenever the transcript does (its size): the apps pull new items from the light revs event, which
					// carries only changed rows (proto.Session.Rev, revsChanged). A pane whose transcript is not on this computer
					// yet keeps Rev 0 until the file appears; an error read off the screen adds one.
					if s.Rev == 0 && u.Size() > 0 {
						s.Rev = u.Size() + screenErrs
					}
					transcriptAt := turn.LastTextAt()
					if transcriptAt.IsZero() {
						transcriptAt = u.ModTime()
					}
					if turn.LastText() != "" && companionPreview.Text() != "" && companionPreview.At().After(transcriptAt) {
						turn.SetLastText(companionPreview.Text())
						u.SetTurn(turn)
					}
					n.applyAgyTurnEvidence(&s, conversation, turn)
					if len(u.subagents) > 0 {
						s.Subagents = agysubagent.Apply(s.SessionID, agyStopped(s.Status), u.subagents, now)
					}
					s.Plan = agyplan.Fresher(s.Plan, u.Plan())
				} else if s.LastText == "" && companionPreview.Text() != "" && n.agyConversation(id, a.PaneID) == conversation {
					s.LastText = companionPreview.Text()
				}
				if hasRuntimeRow {
					n.resolveAgyContextIn(&s, conversation, pass)
				} else {
					n.mergeAgyTranscriptIn(&s, conversation, pass)
				}
				n.agyPaneControls(&s, id)
				s.AutoDegraded = s.PermissionMode == proto.ModeBypass && n.autoDegradedOf(s.SessionID)
				liveAgyPanes[a.PaneID] = true
				n.agyPaneTitleIn(&s, conversation, pass) // its conversation's title, not the terminal's (agytitle.go)
				if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
					liveBusyAgy[a.PaneID] = true
					s.Queued = n.agyQueuedFor(id, a.PaneID)
				} else {
					n.clearAgyQueue(id, a.PaneID)
				}
			}
		case otherAgent(a):
			s.ReadOnlyReason = otherNoReader(a.Agent)
		}
		if !s.AgentIntroduced() && a.ForegroundPID > 0 && (a.Agent == "claude" || a.Agent == "codex" || a.Agent == agyAgent) {
			ownID := id
			if a.Agent == agyAgent && agyConversations[id] != "" {
				ownID = agyConversations[id]
			}
			if agentIntroducedByEnv(paneEnvOfPID(a.ForegroundPID), a.Agent, ownID) {
				s.SetAgentIntroduced(true)
			}
		}
		if n.codexBlocked(id) {
			markCodexConflict(&s)
		}
		if !s.Assistant && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) {
			if a.Agent == "codex" && !isCodexWaitID(id) && (pass == nil || !pass.unavailable[id]) && n.codexSessionArchived(id, pass) {
				settleDownstreamArchived(&s)
			} else if a.Agent == traexAgent && cachedCodexArchivedInDB(n.traexHome(), id) {
				settleDownstreamArchived(&s)
			}
		}
		n.decorateIn(&s, pass)
		if a.Agent == agyAgent && (agyConversations[id] != "" || s.TitleManual) {
			n.syncAgyHerdrTitle(id, a.PaneID, agyConversations[id], s)
		}
		// A node restart loses in-memory picks. Only a native model change in this
		// terminal's rollout can supersede its launch choice, never a reply's model.
		if s.Agent == "codex" && s.CodexRoute == codexRouteTerminal && s.RequestedModel != nil &&
			!rollout.codexModelSwitchAt.IsZero() && s.Model == rollout.model && s.Model != *s.RequestedModel {
			if st, ok := n.state.personaStart(id); ok && !rollout.codexModelSwitchAt.Before(st.StartedAt) {
				model := rollout.model
				s.RequestedModel = &model
			}
		}
		if a.Agent == "claude" {
			n.adoptClaudeTerminalModel(&s, rollout, pass) // a /model confirmed in it (#34074)
		}
		if !onList[id] {
			n.terminalModelQueueRow(&s)
		}
		if a.Agent == "codex" && !isCodexWaitID(id) && pass != nil && !pass.unavailable[id] {
			if pass.liveRows == nil {
				pass.liveRows = map[string]proto.Session{}
			}
			pass.liveRows[id] = s
		}
		out = append(out, s)
		seen[id] = true
	}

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
	out = out[:from+len(n.boundQuietAgyAssistantsIn(out[from:], now, pass))] // filtered in place (agyassistants_bound.go)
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
		if sess := n.paneHerdrSession(n.ownPane(s.PaneID)); n.herdrSessionBlocked(sess) && !n.isAssistantSessionIn(s.SessionID, pass) && !n.keptSessions()[s.SessionID] {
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
		st, _ := n.decorateState(s, false)
		isAssistant := n.runtimeAssistantIn(s.SessionID, pass)
		if isAssistant { // the assistant keeps its mode (assistant_runtime.go)
			if m := n.assistantModeOf(s.SessionID); m != "" {
				s.PermissionMode = m
			}
		} else if s.Agent == agyAgent {
			savedMode := n.agyRuntimeMode(s.SessionID)
			if agyLiveAutoFallback(s.PermissionMode, savedMode) {
				s.AutoDegraded = true
			}
			s.PermissionMode = agyShownMode(s.PermissionMode, savedMode)
		}
		if s.PermissionMode == proto.ModeBypass && n.autoDegradedOf(s.SessionID) {
			s.AutoDegraded = true
		} else if s.PermissionMode != "" && s.PermissionMode != proto.ModeBypass {
			s.AutoDegraded = false
		}
		// A conversation in a Claude transcript here (runtimetranscript.go): what it says, and its own row goes. Under
		// an id of its own, the ids it went by go too, named on the row for the manager's archive (runtimealiases.go).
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
		} else if isAgyDesktopRow(*s) {
			n.enrichAgyDesktopSession(s, out[from:])
		} else if s.Agent == agyAgent {
			if !s.IsSubagent {
				n.refreshAgyCompactions(s.SessionID, isAssistant, pass)
			}
			n.resolveAgyContextWindowIn(s, pass)
			if s.SourceInstanceID == agyRuntimeID {
				agy.NewBackgroundTasks(s.Background, s.BackgroundEnded()).Apply(s)
				if conversation, ok := strings.CutPrefix(s.SessionID, agyAgent+"-"); ok {
					n.agyRuntimeTaskLogs(s, conversation, pass)
					// The companion streams a reply; its landed steps are still what the row shows as activity (#26900).
					// The switch suppresses only this transcript-derived step overlay, never activity supplied by the
					// companion itself. With no step to show, that companion activity stays as it was.
					if u, readable := n.agyTranscriptMetaForList(conversation, pass); readable {
						if u.Turn().Activity() != "" && !n.live.agyOff.Load() {
							n.applyAgyActivity(s, u.Turn())
						}
						if len(s.Subagents) == 0 && len(u.subagents) > 0 {
							s.Subagents = agysubagent.Apply(s.SessionID, n.agyRuntimeSubagentStopped(s, conversation), u.subagents, now)
						}
					}
				}
			}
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
	port := bgw9bPort{n: n, pass: pass}
	flow, procs := claude.NewBgFlow(port), port.LiveClaudes()
	for _, s := range flow.SessionsIn(procs, out, seen, livePanes, outsidePaneGrace, paneClaudeForget) { // claudes outside Persona's panes (claudebg.go)
		out = append(out, s)
		seen[s.SessionID] = true
	}
	for _, id := range stoppedTraex {
		if !seen[id] {
			n.traexRefreshHistory(id)
		}
	}
	for _, s := range n.traexSessionsIn(seen, pass) {
		out = append(out, s)
		seen[s.SessionID] = true
	}
	n.forgetDialogs(livePanes) // after every row that reads a pane's dialog, the tmux claudes' too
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
	n.markInterruptedIn(out[from:], seen, pass) // the restart cut these off (#1917)
	// The offline JSONL scan is the last real Claude source. Its rows join the dedup ledger only after markInterrupted
	// (which reads seen as "ids covered by live sources"), so the fileless snapshot below skips an id with a real row (#24951).
	for _, s := range out[from:] {
		seen[s.SessionID] = true
	}
	// omp's stopped sessions (ompdisk.go)
	out = append(out, n.ompOfflineRows(seen)...)
	// Cursor CLI's conversations, once Cursor is on for this computer (cursor_history.go); a running companion's rows
	// and the ones a Cursor pane runs are seen already.
	n.cursorPanes.setLinked(cursorLinked)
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
	n.listRows.Store(int32(max(peak, len(out))))
	// Terminal-owned Codex parents were already seen before history was added: over the whole list, before any row goes.
	n.linkCodexSidesIn(out, pass)
	reparentClaimedAgy(out, agyClaims, agyRuntimeIDs)
	resolveCodexHierarchy(out)
	// A conversation that moved between Claude Code and Codex is one row, the session running it now: the sessions it
	// ran in before are left out (engine_switch.go).
	var earlier map[string]bool
	if chains := n.state.engineHistories(); chains != nil {
		earlier = joinStretches(out, chains)
	}
	// The rows kept move down over the dropped ones, in order.
	own := func() ownPersona { return pass.ownPersona(n) } // asked only for a row in an assistant's directory (#22961)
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
		if sess := n.paneHerdrSession(s.PaneID); n.herdrSessionBlocked(sess) && !n.isAssistantSessionIn(s.SessionID, pass) && !n.keptSessions()[s.SessionID] {
			n.noteHerdrSessionID(s.SessionID, sess)
			continue
		}
		if n.listBlockedIn(s.SessionID, s.Cwd, pass) {
			continue
		}
		if s.Status == proto.StatusWorking && (s.Agent == "" || s.Agent == "claude" || s.Agent == "codex") {
			s.ToolLoop = n.toolLoopOfIn(s.SessionID, pass)
		}
		// The row leaves with a title it can show (#16343): whatever source named it may hold a whole opening prompt,
		// which the list would otherwise carry everywhere. Every lookup by title above has read the whole one already.
		s.Title = transcript.ListTitle(s.Title)
		if pass == nil || !pass.unavailable[s.SessionID] {
			_, live := agents[s.SessionID]
			n.enrichListedWorkspace(s, live, func() {
				s.WorkspaceCwd = n.sessionWorkspaceCwd(s.Cwd)
				gitops.FillGitPlace(s) // project, worktree and branch for the apps' tree (gitplace.go)
				// Only a live pane agent can carry a stale start cwd: its row Cwd is the shell's directory, while a Bash
				// `cd` moves the transcript's latest cwd. Offline/transcript/runtime rows already carry their latest cwd
				// (#2368), so they need no current_* pass and must not pay a transcript lookup per row.
				if a, live := agents[s.SessionID]; live {
					gitops.FillCurrentGitPlace(s, n.currentCwdForRow(s, a, pass)) // where the agent works now (#26986)
				}
			})
			s.CanFork = n.forkableIn(*s, pass) // "Branch to New Chat" (fork.go)
			if !s.CanFork && s.SourceKind == proto.SourceRuntime {
				clearForkCap(s)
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
		// No row kept is nil, as the list always was: sessions.changed and sessions.list say null, not [], and the manager
		// takes [] from a sessions.list as a list emptied (devices.go), null as none given.
		n.foregroundStall.observe(nil, now, nil)
		return nil
	}
	out = out[:j]
	n.nameAgyAliases(out, agyConversations)     // the ids an agy conversation went by, on the row listing it (agyaliases.go)
	n.markAgyStopped(out, agyRuntimeIDs)        // and one the user closed, stopped by them (agystopped.go)
	n.markAgyExitedIn(out, pass)                // and one whose agy CLI exited outside Persona, offline (agyexited.go)
	n.listAgySwarms(out, agyConversations, now) // a Swarm's working workers, its coordinator's background work (agyswarm.go)
	// The desktop app's sessions once each: a transcript one went on from folds into its current row (#14394).
	if folds := n.offlineFolds(); len(folds.earlier) > 0 {
		if out = foldDesktopEarlier(out, folds, n.alwaysListed()); len(out) == 0 {
			n.foregroundStall.observe(nil, now, nil)
			return nil // as above
		}
	}
	for i := range out {
		s := &out[i]
		if !s.Assistant && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) && (s.Agent == "" || s.Agent == "claude") &&
			(s.SourceKind == proto.SourceClaudeDesktop || s.AgentSurface == transcript.SurfaceDesktop) &&
			n.offlineDesktopArchived(s.SessionID) {
			settleDownstreamArchived(s)
		}
	}
	parents, origins := n.offlineDesktop()
	linkSideSessions(out, parents)             // the desktop app's side sessions under the sessions that started them (#5935)
	linkPersonaSides(out, n.state.sideLinks()) // and the side chats opened here under theirs (fork_side.go, #19005)
	// Orca's workers as their coordinator's children (orcaworkers.go, #25242).
	linkOrcaWorkers(out, orcaWorkerSigns{agents: agents, chats: n.orcaChatSessions(),
		dispatched: func(s *proto.Session) (string, bool) { return n.orcaDispatchedRow(s, agyRuntimeIDs) }})
	linkHostChildren(out, agents)            // herdr's sub-agent terminals under the pane that started them
	linkOrcaBotRuns(out, n.orcaBotHomes())   // an Orca bot's own runs under its Home Chat (orcabots.go, #16891)
	placeClaudeDesktop(out, origins, n.home) // and in their projects (#8521)
	n.joinFolderSpaces(out, agents)          // one folder, one space, whichever app placed a session there (folderspace.go)
	if n.peer != nil {
		n.noteCheckpointEnds(out)
	}
	n.attachSessionRoutes(out, agents)
	if probe := n.foregroundStall.observe(out, now, func(s *proto.Session) bool {
		return pass != nil && pass.unavailable[s.SessionID] || n.waitsForInput(s.SessionID)
	}); probe != nil {
		go n.captureForegroundStall(probe)
	}
	sortNewestFirst(out)
	return out
}

// settleDownstreamArchived marks a resting session archived in its downstream harness as archived and idle,
// clearing any pending question markers so decorateAwaits / archiveread.Settle never leave it unread or awaiting reply (#23113).
func settleDownstreamArchived(s *proto.Session) {
	if s.Status == proto.StatusDone {
		s.Status = proto.StatusIdle
	}
	s.Archived = true
	s.Asks, s.AsksRead = "", true
	s.CanFork = false
	clearForkCap(s)
}

// sortNewestFirst sorts list by UpdatedAt, newest first, ties in coming order (stable): it sorts the rows' positions and
// moves each row once, instead of moving each 1,520-byte row over and over (250 us -> 50 us on a 300-row list).
func sortNewestFirst(list []proto.Session) {
	order := make([]int32, len(list))
	for i := range order {
		order[i] = int32(i)
	}
	slices.SortStableFunc(order, func(a, b int32) int {
		return cmp.Or(list[b].UpdatedAt.Compare(list[a].UpdatedAt), cmp.Compare(list[a].SessionID, list[b].SessionID))
	})
	// Row i takes the row at order[i]: each cycle of the permutation is followed once, its first row held aside.
	for i := range order {
		if order[i] < 0 || int(order[i]) == i {
			continue
		}
		held := list[i]
		j := i
		for {
			k := int(order[j])
			order[j] = -1 // in place
			if k == i {
				list[j] = held
				break
			}
			list[j] = list[k]
			j = k
		}
	}
}

func (n *Node) decorate(s *proto.Session) { n.decorateIn(s, nil) }

// decorateIn is decorate looking up through a list pass (codexListPass; nil: each time).
func (n *Node) decorateIn(s *proto.Session, pass *codexListPass) {
	s.AlsoOpenIn = n.alsoOpenIn(s.SessionID) // live in another host too (ownership.go)
	if s.PaneID != "" && s.Host == "" {
		s.Host = host.ParsePane(s.PaneID).Kind // the host it runs in (#2576)
	}
	st, hasState := n.decorateState(s, true)
	if hasState {
		s.Compaction = st.Compaction
		s.SetEngineHistory(st.EngineHistory) // engine_switch.go
	}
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
	n.applyLauncherContextWindow(s, pass)
	n.addContextInventory(s, pass)
	if s.Title == "" && s.HerdrTabName() == "" {
		s.Title = filepath.Base(s.Cwd)
	}
	if (s.Agent == "" || s.Agent == "claude") && s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted {
		s.BypassAvailable, _ = n.canBypassKnownIn(nil, s.SessionID, pass) // modes.go claudeCanBypass
	} else {
		s.BypassAvailable = n.hooks.CanBypass(s.SessionID)
	}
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
		if s.Agent == agyAgent && strings.HasPrefix(st.Launcher, agyProfilePrefix) {
			s.SetQuotaScope(proto.AgyAccountScope(st.Launcher, ""))
		}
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
		if st.DispatchReadonly && (s.Agent == "" || s.Agent == "claude") {
			s.PermissionMode = proto.ModePlan
		}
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

func (n *Node) recordStartSubagent(s *proto.Session, parentSID, parentMID, origin string) {
	if s == nil || s.SessionID == "" {
		return
	}
	if n.state != nil {
		found := false
		n.state.update(s.SessionID, func(st *sessionState) bool {
			found = true
			if st.IsSubagent && st.ParentSessionID == parentSID && st.ParentMachineID == parentMID && st.SubagentOrigin == origin {
				return false
			}
			st.IsSubagent = true
			st.ParentSessionID = parentSID
			st.ParentMachineID = parentMID
			st.SubagentOrigin = origin
			return true
		})
		if !found {
			n.state.put(s.SessionID, sessionState{
				Launcher:        s.Launcher,
				Cwd:             s.Cwd,
				StartedAt:       time.Now().UTC(),
				IsSubagent:      true,
				ParentSessionID: parentSID,
				ParentMachineID: parentMID,
				SubagentOrigin:  origin,
			})
		}
	}
	n.applySubagentState(s, parentSID, parentMID, origin)
}

func snippet(s string) string {
	return snippetLimit(s, 200)
}

// approvalContextText is the assistant's explanation attached to a permission card as its background. It keeps
// more of the message than the one-line preview (the card folds the rest), but stays bounded for the wire and store.
func approvalContextText(last string) string {
	return snippetLimit(last, approvalContextMaxRunes)
}

const approvalContextMaxRunes = 1200

func snippetLimit(s string, most int) string { return hooks.Snippet(s, most) }

const (
	pollFailBackoffFirst = 2 * time.Second
	pollFailBackoffMax   = 30 * time.Second
)

// hostFailBackoff throttles repeated snapshot attempts for a host that is failing to answer (for example herdr on a
// computer where it is not installed or not running). A watcher kick or a successful snapshot resets the host at once.
type hostFailBackoff struct {
	gap     map[string]time.Duration
	retryAt map[string]time.Time
}

func newHostFailBackoff() *hostFailBackoff {
	return &hostFailBackoff{gap: map[string]time.Duration{}, retryAt: map[string]time.Time{}}
}

func (b *hostFailBackoff) skip(kind string, now time.Time, kicked bool) bool {
	if kicked {
		delete(b.gap, kind)
		delete(b.retryAt, kind)
		return false
	}
	until, ok := b.retryAt[kind]
	return ok && now.Before(until)
}

func (b *hostFailBackoff) record(kind string, failed bool, now time.Time) {
	if !failed {
		delete(b.gap, kind)
		delete(b.retryAt, kind)
		return
	}
	next := min(max(2*b.gap[kind], pollFailBackoffFirst), pollFailBackoffMax)
	b.gap[kind] = next
	b.retryAt[kind] = now.Add(next)
}

// pollAgents refreshes the hosts' state every second (only those due) and pushes sessions.changed on visible changes. Each
// watcher host is snapshotted on its own stream's changes and at most every slowSnapshot while live, independently of the
// other hosts: a herdr-core event never snapshots herdr and vice versa.
func (n *Node) pollAgents(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	last := map[string]time.Time{} // host kind → its last snapshot
	backoff := newHostFailBackoff()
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
			if backoff.skip(h.Kind(), now, kicked[h.Kind()]) {
				continue
			}
			if n.hostDue(h.Kind(), last[h.Kind()], kicked[h.Kind()]) {
				due = append(due, h)
			}
		}
		// The transcripts (revs) are checked every tick regardless; a host that does not answer (not installed or not
		// running) does not stop the list: runtimes, the assistant and the transcripts do not need it. Its agents stay
		// as last seen (refreshHosts).
		if len(due) > 0 {
			failed, _ := n.refreshHostsWithFailures(ctx, due...)
			now = time.Now()
			for _, h := range due {
				last[h.Kind()] = now
				backoff.record(h.Kind(), failed[h.Kind()], now)
			}
		}
		gen := n.outsideListGen.Load()
		pass := n.newPollListPass()
		list := n.sessionListIn(ctx, false, pass)
		listed = time.Now()
		if n.outsideListGen.Load() != gen {
			gen = n.outsideListGen.Load()
			pass = n.newPollListPass()
			list = n.sessionListIn(ctx, false, pass)
			listed = time.Now()
		}
		if revs := n.publishGen(list, gen, n.sessionListIncomplete(pass, true)); len(revs) > 0 {
			n.kickPorts() // a tool call ran: it may have started (or stopped) a server (ports.go)
		}
		n.feedOwnerLines(list, pass) // the lines the Agents' transcripts gained, for the manager alone (ownerlines.go)
	}
}

// publish pushes a rebuilt list to the hub: the whole list when anything it shows changed, else only the revs that
// moved (a transcript grew: a few bytes instead of the list, so the app can pull those sessions). It returns the
// revs that moved. Runtimes (runtimes.go) publish through it too when their list changes. Nothing goes while the hub
// has yet to say whether botmux's sessions are listed (botmuxPending), nor a list the manager holds already, byte for
// byte (sessions_sent.go).
func (n *Node) publish(list []proto.Session, incomplete bool) map[string]int64 {
	return n.publishChecked(list, incomplete, false, 0)
}

// publishGen is publish that drops a pollAgents snapshot if outsideListGen advanced while the list was being built or
// before it reached the wire, preventing a stale Approve=false snapshot from overwriting a freshly flushed list.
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
	n.mu.Lock()
	size := len(n.lastList)
	n.mu.Unlock()
	key := nodekit.ListKeyWithCompleteness(list, size, incomplete)
	n.mu.Lock()
	if checkGen && n.outsideListGen.Load() != gen {
		n.mu.Unlock()
		return nil
	}
	n.rememberSessionProbeListLocked(list, incomplete)
	changed := key != n.lastList
	n.lastList = key
	revs := n.revsChanged(list)
	n.mu.Unlock()
	if n.peer == nil {
		return revs
	}
	if changed {
		n.sendSessions(list, incomplete, checkGen, gen)
	} else if len(revs) > 0 {
		n.sendRevs(revs)
	}
	return revs
}

// rememberSessionProbeList retains the node-built visible inventory for the
// non-blocking sessions.exists probe. Rows and their referenced data are treated
// as immutable after listing, as they are for the manager's own list copies.
// An incomplete result invalidates the previous answer immediately. Keeping its
// timestamp would still allow a false negative for a newly started session.
func (n *Node) rememberSessionProbeListLocked(list []proto.Session, incomplete bool) {
	if incomplete {
		n.sessionProbeList, n.sessionProbeAt = nil, time.Time{}
		return
	}
	n.sessionProbeList, n.sessionProbeAt = list, time.Now()
}

func (n *Node) rememberSessionProbeList(list []proto.Session, incomplete bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.rememberSessionProbeListLocked(list, incomplete)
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

// revsChanged records the list's revs and returns those that differ from the last pushed. Callers hold n.mu.
func (n *Node) revsChanged(list []proto.Session) map[string]int64 {
	var out map[string]int64
	next := make(map[string]int64, len(list))
	for _, s := range list {
		next[s.SessionID] = s.Rev
		if s.Rev != 0 && n.lastRevs[s.SessionID] != s.Rev {
			if out == nil {
				out = map[string]int64{}
			}
			out[s.SessionID] = s.Rev
		}
	}
	n.lastRevs = next
	return out
}

// listBlocked: the live list leaves session sid out for its working folder cwd: a blocked Agent folder or Claude config
// folder, except the assistant's own conversations and the sessions the hub keeps.
func (n *Node) listBlocked(sid, cwd string) bool {
	return n.listBlockedIn(sid, cwd, nil)
}

func (n *Node) listBlockedIn(sid, cwd string, pass *codexListPass) bool {
	if n.herdrSessionIDBlocked(sid) {
		return true
	}
	return cwd != "" && n.cwdBlocked(cwd) && !n.isAssistantSessionIn(sid, pass) && !n.keptSessions()[sid]
}

// Keep the start response and later inventory snapshots in step with the owning daemon.
func (n *Node) codexPaneControls(s *proto.Session, rollout quickMeta) {
	id := s.SessionID
	owner, ownerThread, ownerErr := n.codexOwner(id)
	if ownerErr == nil {
		ownerThread.checklist.apply(s, rollout.codexPlanAt)
		if ownerThread.model != "" {
			s.Model = ownerThread.model
		}
	}
	n.codexRewindRow(id, s)
	// Send now reconciles through a ready app-server route (steer + queue removal, #21867).
	// Rows without one leave the pointer nil so the Web agent fallback still offers the action
	// and the node answers send_now_unsupported honestly.
	if ownerErr == nil && owner != nil && owner.wire != nil && ownerThread.id != "" && s.Capabilities != nil {
		s.Capabilities.QueueSendNow = proto.Bool(true)
		// Project the app-server persistent queue (warmed by queue/add and thread/queue/changed)
		// so Web renders queued rows and Send now on the default terminal route too (#21867).
		if q := n.codexQueuedTexts(ownerThread.id); len(q) > 0 {
			s.Queued = q
		}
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
	localAgy := h != nil && !h.isDaemon() && !h.remoteAgent() && h.id() == agyRuntimeID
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
