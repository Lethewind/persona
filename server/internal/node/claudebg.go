package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Outside/bg Claude sessions (background daemons, the desktop app, and cli
// claudes in terminals no engine owns): this file collects the evidence, writes
// their rows and delivers to them. What a process is, what its row may offer and
// which way a message goes are the rules of node/agentexec/claude; the placement
// rationale is at OutsideSource there.

const claudeAgentsList = "这个标签停在 Claude Code 的 agents 列表上：打开终端，用方向键选中一个会话、回车进去后再发消息"

// parkedClaudeSessions are the sessions only parked claudes have open, each with the background job it went to.
func parkedClaudeSessions(procs []claudeProc) map[string]claude.ParkedJob {
	in := make([]claude.ParkedProcess, 0, len(procs))
	for _, c := range procs {
		in = append(in, claude.NewParkedProcess(c.Kind, c.JobID, c.ParkedJobID, c.SessionID, c.Name))
	}
	return claude.ParkedSessions(in)
}

// agentsListRefusal refuses a message to a parked session whose pane is on the agents list, nil for any other.
func (n *Node) agentsListRefusal(id string) error {
	if !n.panes.View().OnAgentsList(id) {
		return nil
	}
	return refusal(openElsewhere, claudeAgentsList+"。这次没有发送。", map[string]any{"where": claude.WhereAgentsList})
}

// claudeEvidence is what the rules of node/agentexec/claude read of live claude c.
func claudeEvidence(c claudeProc) claude.BgProc {
	return claude.NewBgProc(
		c.pid, c.SessionID, c.Entrypoint, c.Cwd, c.Name, c.NameSource, c.Kind, c.Status,
		c.StatusUpdatedAt, c.ParkedJobID, c.JobID, c.Spare, c.StartedAt, c.ProcStart,
		c.MessagingSocketPath, c.PeerProtocol, c.Tmux, c.dir,
	)
}

// paneHostEnabled reports whether the host pane is in is on.
func (n *Node) paneHostEnabled(pane string) bool {
	kind := host.ParsePane(pane).Kind
	return kind != "" && n.hosts != nil && n.hosts.Get(kind) != nil
}

// outsideSource is the source a live claude outside Persona's panes lists under.
func (n *Node) outsideSource(c claudeProc) string {
	source := claude.OutsideSource(claudeEvidence(c))
	if source == proto.SourceClaudeTerminal && n.claudeInPane(c) {
		return ""
	}
	return source
}

// claudeInPane reports whether the claude runs in a pane an enabled engine lists. A pane variable alone is not enough;
// a short grace keeps a freshly started claude on its engine's row until the engine reports it.
func (n *Node) claudeInPane(c claudeProc) bool {
	panes := n.panesOfPID(c.pid)
	if len(panes) == 0 {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if claude.ListedIn(n.panes.View().HostAgents(), panes) {
		return true
	}
	return n.paneClaudes.Observe(c.pid, c.ProcStart, time.Now(), outsidePaneGrace, paneClaudeForget)
}

// unplacedBusyCLI: claudeInPane suppresses an outside row even if the host has lost the session binding. Such a busy
// session stays visible without claiming that pane.
func (n *Node) unplacedBusyCLI(c claudeProc) bool {
	if !claude.BusyCLI(claudeEvidence(c)) {
		return false
	}
	panes := n.panesOfPID(c.pid)
	if len(panes) == 0 {
		return false
	}
	v := n.panes.View()
	last, listed := v.LastPane(c.SessionID), claude.ListedIn(v.HostAgents(), panes)
	return listed || last != "" && slices.Contains(panes, last) && n.paneHostEnabled(last)
}

// recoverPaneActivity puts a busy claude's status on its pane row when the host has none to give. Session and pane both
// have to match before the CLI is trusted.
func (n *Node) recoverPaneActivity(rows []proto.Session, procs []claudeProc, pass *listRound) {
	pending := map[string]*proto.Session{}
	for i := range rows {
		if s := &rows[i]; claude.LacksPaneActivity(*s) {
			pending[s.SessionID] = s
		}
	}
	for _, c := range procs {
		s := pending[c.SessionID]
		if s == nil || !claude.BusyCLI(claudeEvidence(c)) || !slices.Contains(n.panesOfPID(c.pid), s.PaneID) {
			continue
		}
		s.Status = proto.StatusWorking
		// The pane projection omitted queued prompts while the host status was uncertain. Reuse the list pass and keep
		// the same revision.
		if s.Rev > 0 {
			path := n.transcriptPathIn(s.SessionID, pass)
			if st, err := pass.files().stat(path); err == nil && st.Size() == s.Rev {
				s.Queued = n.meta(path, st).queue
			}
		}
		delete(pending, c.SessionID)
	}
}

// inBlockedHerdrSession reports, and remembers, a claude that runs inside a blocked named herdr session.
func (n *Node) inBlockedHerdrSession(c claudeProc, pass *listRound) bool {
	if c.pid <= 0 {
		return false
	}
	env := paneEnvOfPID(c.pid)
	sess := herdr.EnvSession(func(name string) string { return env[name] })
	if !n.herdrSessionBlocked(sess) || n.isAssistantSessionIn(c.SessionID, pass) || n.listPolicy.KeepHas(c.SessionID) {
		return false
	}
	n.noteHerdrSessionID(c.SessionID, sess)
	return true
}

// claudeSessions lists the live claudes in procs that run outside Persona's panes and are not in seen, including
// placeholders before their first transcript: background sessions, the desktop app's and sessions in other terminals. It
// is the only writer of their rows. It also reconciles the pane rows listed so far and returns read-only rows for busy
// sessions with a lost binding. The panes it reads a dialog from are added to livePanes.
func (n *Node) claudeSessions(procs []claudeProc, rows []proto.Session, seen, livePanes map[string]bool, pass *listRound) []proto.Session {
	n.recoverPaneActivity(rows, procs, pass)
	var out []proto.Session
	listed := map[string]bool{}
	var index desktop.ClaudeDesktopIndex // read once, when a desktop session is listed
	indexRead := false
	projects := map[string]string{}
	for _, c := range procs {
		id := c.SessionID
		if _, exists := listed[id]; seen[id] || exists {
			continue // a pane lists it (and a cli claude's environment is not read for nothing)
		}
		if n.inBlockedHerdrSession(c, pass) {
			continue
		}
		source := n.outsideSource(c)
		if source == "" && !n.unplacedBusyCLI(c) {
			continue
		}
		proc := claudeEvidence(c)
		p := n.transcriptPathIn(id, pass)
		var m quickMeta // stays empty before the first transcript
		read := false
		updatedAt, rev := claude.OutsideUpdatedAt(proc), int64(0)
		if p != "" {
			st, err := pass.files().stat(p)
			if err == nil {
				m, read = n.meta(p, st), true
				updatedAt, rev = lastUsed(m, st), st.Size()
			} else if !os.IsNotExist(err) {
				continue
			}
		}
		status := claude.OutsideStatus(proc)
		archived := false
		endAsk := "" // its turn ended on the app's end-of-turn question to the owner, marked blocked
		if source == proto.SourceClaudeDesktop {
			if !indexRead {
				index, indexRead = desktop.ReadIndex(n.home), true
			}
			archived = index.Archived(id)
			if !archived && status == proto.StatusIdle {
				if n.desktopSeen.TurnUnread(n.dir, id, index, desktop.AttendedNow, func() int64 { return time.Now().UnixMilli() }) {
					status = proto.StatusDone // its last turn ended while nobody looked: Unread until it is seen
				}
				if p != "" {
					if endAsk = claude.EndOfTurnAsk(p); endAsk != "" {
						status = proto.StatusBlocked
					}
				}
			}
		}
		s := proto.Session{
			SessionID: id, Cwd: c.Cwd, Status: status, Agent: "claude", Title: m.title, SourceKind: source,
			Model: n.shownModel(id, m.model), LastText: snippet(m.lastText), UpdatedAt: updatedAt, Rev: rev, AgentSurface: m.surface,
		}
		if source == "" {
			s = claude.UnboundRow(s)
			n.decorateIn(&s, pass)
			out = append(out, s)
			listed[id] = false // deduplicate without advertising an outside delivery route
			continue
		}
		listed[id] = true
		s.Capabilities, s.ReadOnlyReason = claude.OutsideCapabilities(proc)
		plugin := claude.NewBgPluginCaps(n.ccPluginInput(id, c.pid), n.ccPluginSettingsCapable(id, c.pid), n.ccPluginPermissionsCapable(id, c.pid),
			n.ccPluginClassicPassedOver(id, c.pid), n.ccPlugins.interruptCapable(id, c.pid))
		s = plugin.Apply(s, proc)
		if pane := outsidePane(c); pane != "" {
			livePanes[pane] = true // its dialog read is kept while the claude lives
			dialog := ""
			if status != proto.StatusWorking {
				dialog = n.dialogOn(id, pane)
			}
			s = claude.OutsidePaneRow(s, pane, dialog)
		}
		if source == proto.SourceClaudeTerminal && claude.CanStopOutsideProc(proc, claude.NewSystemWriterPort(processArgv)) {
			s.Capabilities.Close = proto.Bool(true)
		}
		if endAsk != "" && s.AttentionReason == "" {
			s.AttentionReason = endAsk
		}
		if archived && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) {
			runtimeextras.SettleDownstreamArchived(&s)
		}
		hasCard := n.activeAskTable().Active(id) || n.ccPlugins.hasActivePermission(id)
		asked := s.Capabilities.Send && s.PaneID == "" && n.cx.hasOutsideAsk(id)
		// Reconcile the pane-less held records before deriving the card capability.
		held := s.PaneID == "" && n.heldConfirmed(id, c)
		if hasCard || asked || held {
			s.Capabilities.Approve = true
		}
		if status == proto.StatusBlocked && s.AttentionReason == "" && !hasCard {
			s.AttentionReason = plugin.ComputerAttention(source)
			if plugin.ReplyAnswers(s) && (asked || n.pendingOutsideAsk(c) != nil) {
				s.AttentionReason = proto.AttentionClaudeAnswer
				s.Capabilities.Approve = true
			}
		}
		if s.Cwd == "" {
			s.Cwd = m.cwd
		}
		// The transcript's title first, then a chosen name, then the first message.
		if s.Title == "" && c.NameSource != "derived" {
			s.Title = c.Name
		}
		untitled(&s, m)
		if s.Title == "" {
			s.Title = c.Name
		}
		if read {
			n.setSessionContext(&s, m)
			n.orcaHeads.note(id, m.first, p) // a worker Orca dispatched
		}
		if m.agentIntroduced || index.Scheduled[id] || transcript.ClaudeOneShot(c.Entrypoint) && source != proto.SourceClaudeDesktop {
			s.SetAgentIntroduced(true)
		}
		if c.pid > 0 {
			env := paneEnvOfPID(c.pid)
			if s.ContextTokens > 0 {
				claude.SetClaudeProcessWindow(&s, env)
			}
			if agentIntroducedByEnv(env, "claude", id) {
				s.SetAgentIntroduced(true)
			}
		}
		var level string
		var observedAt time.Time
		if source == proto.SourceClaudeDesktop {
			if observed, pid := n.ccPlugins.observedEffort(id); pid != 0 && pid == c.pid {
				level, observedAt = observed.Level, time.UnixMilli(observed.AtMS)
			}
		}
		s.PermissionMode, s.Effort = n.currentModesWithEffort(id, m, level, observedAt)
		if read {
			s.ModelFallback = m.modelFallback
			m.putActivity(&s)
			m.turnErr.set(&s)
			if status == proto.StatusWorking || status == proto.StatusBlocked {
				s.Queued = m.queue
			}
			s.WokeByTask = m.wake
			s.Loop, s.Goal, s.Plan = m.loop, m.goal, m.plan
			n.setBackground(&s, m)
		}
		n.backgroundWatch.Settle(&s, n.backgroundClaudes)
		s.Subagents = n.subagentsInPass(id, pass.files())
		if source == proto.SourceClaudeDesktop {
			n.decorateClaudeDesktop(&s, index, projects)
		}
		n.decorateIn(&s, pass)
		out = append(out, s)
	}
	n.listPolicy.ReplaceOutside(listed)
	return out
}

// heldConfirmed reports whether session id has a message its claude c holds for approval at the computer.
func (n *Node) heldConfirmed(id string, c claudeProc) bool {
	at := time.Now()
	if n.heldSends.HasRecords(id) {
		n.heldSends.Reconcile(id, n.transcriptPath(id), c.Status, at)
	}
	return n.heldSends.HasConfirmed(id, at)
}

// outsidePane is the tmux pane an outside claude runs in, "" when none.
func outsidePane(c claudeProc) string { return claude.OutsidePane(c.Tmux, paneEnvOfPID(c.pid)) }

// outsidePaneOf is the tmux pane a session outside Persona's panes runs in.
func (n *Node) outsidePaneOf(id string) string {
	c, ok := n.outsideClaude(id)
	if !ok {
		return ""
	}
	return outsidePane(c)
}

// outsideClaude is the live claude outside Persona's panes that has id open.
func (n *Node) outsideClaude(id string) (claudeProc, bool) { return n.outsideClaudeOf(id, false) }

// outsideClaudeOf is outsideClaude, where the desktop app may own the session (its index or Persona's launcher names it).
// The app warms the claude of a session nothing has been typed in yet and keeps it marked spare until its first turn
// (#37657): for such a session it also finds that claude, so the app's send path can reach its inbox. Listing
// (outsideSource) is unchanged, so unrelated warm spares stay off the list.
func (n *Node) outsideClaudeOf(id string, desktopOwned bool) (claudeProc, bool) {
	if !validID(id) {
		return claudeProc{}, false
	}
	for _, c := range n.liveClaudes() {
		if c.SessionID == id && (n.outsideSource(c) != "" || desktopOwned && claude.DesktopAppSpare(claudeEvidence(c))) {
			return c, true
		}
	}
	return claudeProc{}, false
}

// sendOutside sends text to an outside Claude through its plugin or peer inbox.
func (n *Node) sendOutside(ctx context.Context, id, text string, images []proto.Image) (handled bool, err error) {
	return n.sendOutsidePriority(ctx, id, text, images, "")
}

// sendOutsidePriority is sendOutside with a priority the caller established from the transcript's full items ("": the
// quick-metadata question check in sendOutsideOf decides).
func (n *Node) sendOutsidePriority(ctx context.Context, id, text string, images []proto.Image, forced string) (handled bool, err error) {
	return n.sendOutsideOf(ctx, id, text, images, forced, false)
}

// sendOutsideOf is sendOutsidePriority to the claude outsideClaudeOf finds.
func (n *Node) sendOutsideOf(ctx context.Context, id, text string, images []proto.Image, forced string, desktopOwned bool) (bool, error) {
	if len(images) > 0 {
		text = n.attachOriginalImageNotes(text, images)
	}
	c, ok := n.outsideClaudeOf(id, desktopOwned)
	if !ok {
		return false, nil
	}
	pane, owner := outsidePane(c), ownerDeliveryOf(ctx)
	slash := strings.HasPrefix(strings.TrimSpace(text), "/")
	if slash && !claude.PluginTakesCommand(text, forced, pane, owner != nil, len(images)) {
		return true, refusal(peerCommand, peerCommandMsg, nil)
	}
	if forced == "" && pane != "" && owner != nil {
		return false, nil // the owner's own words go through send's ordinary tmux-pane checks
	}
	if len(images) > 0 {
		paths, err := n.saveImages(images)
		if err != nil {
			return true, uncertain(err)
		}
		text = claude.AttachImages(text, paths)
	}
	// A session waiting on a question it asked takes the message as its answer: at priority now it ends that wait and
	// runs the message; queued, it waits behind the question. A permission/dialog wait queues as before.
	anchor := peer.NewTranscriptAnchor("")
	priority := cmp.Or(forced, peerNext)
	if path := n.transcriptPath(id); path != "" {
		anchor = peer.NewTranscriptAnchor(path)
		if anchor.Identity != nil && forced == "" && !slash && n.pendingOutsideAsk(c) != nil {
			priority = peerNow
		}
	}
	noteWait := func() { // it took the message while a dialog only the computer answers is up
		if now, ok := n.outsideClaudeOf(id, desktopOwned); ok && claude.MapBgStatus(now.Status) == proto.StatusBlocked {
			claude.NoteComputerWait(ctx)
		}
	}
	// The owner's message goes in as their input through Persona's plugin when it has it; otherwise through the inbox.
	if owner != nil && forced == "" && priority == peerNext {
		took, why := n.ccPluginSend(ctx, c, id, text)
		if took {
			log.Printf("send %s: claude %d (%s) took it as the user's input through Persona's plugin", id, c.pid, c.Entrypoint)
			noteWait()
			owner.as, owner.reason = deliveredUserInput, ""
			return true, nil
		}
		owner.as, owner.reason = deliveredRelayed, why
	}
	if slash {
		// A missing, outdated or refusing plugin must not relay a command as text.
		return true, refusal(peerCommand, peerCommandMsg, nil)
	}
	p, has := peerOf(c)
	if !has {
		if pane != "" {
			return true, refusal(peerUnsupported, peerNoInboxMsg, nil)
		}
		return false, nil
	}
	taken, refused, err := n.putInInbox(ctx, c, p, id, text, priority, peer.QuotedExecutable(n.bin, n.exe), anchor)
	switch {
	case refused != nil:
		log.Printf("send %s: claude %d's inbox refused: %v", id, c.pid, err)
		return true, refused
	case taken:
		log.Printf("send %s: claude %d (%s) took it through its inbox (%s)", id, c.pid, c.Entrypoint, priority)
		if priority == peerNext {
			obs := peer.ObservePeerTranscriptFileContext(ctx, anchor, text)
			if claude.VerifyPeerEnqueueLive(obs) {
				markSendQueued(ctx)
			}
			noteWait()
		}
		return true, nil
	case err != nil:
		log.Printf("send %s: claude %d's inbox: %v", id, c.pid, err)
		return true, uncertain(err)
	}
	if owner == nil {
		// Keep the hold notice with the record so the pane-less held card shows the reason and is projected once known.
		at := time.Now()
		cause, held := peer.HeldNotice(n.transcriptPath(id), anchor.Offset)
		n.heldSends.Add(id, text, peer.RelayFromOf(ctx), cause, held, at, anchor.Offset)
	}
	_, held := peer.HeldNotice(n.transcriptPath(id), anchor.Offset)
	if held {
		log.Printf("send %s: written to claude %d's inbox, not taken within %s: it holds it for approval at the computer", id, c.pid, peerConfirmWait)
	} else {
		log.Printf("send %s: written to claude %d's inbox, not taken within %s (held or dropped there)", id, c.pid, peerConfirmWait)
	}
	return true, inboxUntaken(held)
}

// putInInbox writes text to the peer inbox p of claude c and waits for session id's transcript to show it past offset.
// refused is the inbox's answer when nothing reached the session. The owner's own words read as the user's; any other
// message names its sender, with executable for the reply.
func (n *Node) putInInbox(ctx context.Context, c claudeProc, p peer.Peer, id, text, priority, executable string, anchor peer.TranscriptAnchor) (taken bool, refused, err error) {
	voice := peer.NewVoice(true, "", "", "", "")
	if ownerDeliveryOf(ctx) == nil {
		from := peer.RelayFromOf(ctx)
		voice = peer.NewVoice(false, from.From, peer.RelayMachineOf(ctx), from.FromSession, executable)
	}
	p = p.WithFromMode(n.peerAttest(ctx, c, id)).WithVoice(voice)
	err = peerSendAt(ctx, p, id, text, priority)
	var pe *peer.SendError
	if errors.As(err, &pe) {
		return false, refusal(pe.Code(), pe.Message(), map[string]any{"pid": c.pid}), err
	}
	return peer.Taken(ctx, func() string { return n.transcriptPath(id) }, anchor.Offset, text, peerConfirmWait), nil, err
}

// inboxUntaken is the error of a message written to an inbox and not taken in time: held there for approval, or not known.
func inboxUntaken(held bool) error {
	b, _ := json.Marshal(map[string]any{"delivered": deliveredUnknown})
	if held {
		return &rpc.Error{Code: peerHeld, Message: peerHeldMsg, Data: b}
	}
	return &rpc.Error{Code: peerUnconfirmed, Message: peerUnconfirmedMsg, Data: b}
}

// peerAttest is the from-mode the node states for a message to session id.
func (n *Node) peerAttest(ctx context.Context, c claudeProc, id string) string {
	if ownerDeliveryOf(ctx) == nil {
		mode, _ := ctx.Value(sourceDeliveryKey{}).(string)
		return mode
	}
	if peerSessionClass(ctx, n, c, id) == peerModeBypass {
		return peerModeBypass
	}
	return ""
}

// peerSessionClass classifies the session's permission mode. It also accepts plan mode for owner delivery when the
// destination can switch to bypass.
func peerSessionClass(ctx context.Context, n *Node, c claudeProc, id string) string {
	mode := peerSessionModeAt(ctx, n, c, id)
	if mode == proto.ModePlan && c.pid > 0 && claudeCanBypass(c.pid) {
		return peerModeBypass
	}
	return claude.PermissionClass(mode)
}

// peerSessionModeAt reads the current permission mode: a live footer is freshest, then the newest transcript copy, then
// argv/settings evidence.
func peerSessionModeAt(ctx context.Context, n *Node, c claudeProc, id string) string {
	if pane := n.liveClaudePane(c, id); pane != "" {
		readCtx, cancel := ctx, context.CancelFunc(func() {})
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			readCtx, cancel = context.WithTimeout(ctx, 2*time.Second)
		}
		text, err := n.readPane(readCtx, pane, "visible", 60)
		cancel()
		if err == nil {
			if mode := claude.ScreenMode(text); mode != "" {
				return mode
			}
		}
	}
	configDir := filepath.Dir(c.dir)
	var mode string
	var at time.Time
	if path, st := claude.NewestTranscript(configDir, id); st != nil {
		m := n.metaNow(path, st)
		mode, at = claude.TranscriptMode(path, st.Size(), m.mode, m.modeAt, m.modeFromHead)
	}
	if claude.LaunchDecidesMode(claudeEvidence(c), mode, at) {
		if args, err := processArgv(c.pid); err == nil {
			if launched := claude.ArgsPermissionMode(args); launched != "" {
				return launched
			}
			return cmp.Or(n.claudeSettingsDefaultMode(args, c.Cwd, configDir), mode)
		}
	}
	return mode
}

// liveClaudePane returns a readable terminal pane hosting claude c, or "". Persona-managed panes only match an
// interactive CLI Claude that owns the pane.
func (n *Node) liveClaudePane(c claudeProc, id string) string {
	if pane := outsidePane(c); pane != "" {
		return pane
	}
	if c.Entrypoint != "cli" {
		return ""
	}
	canRead := func(pane string) bool {
		if pane == "" || n.hosts == nil {
			return false
		}
		h, _ := n.hosts.Pane(pane)
		return h != nil && drivesScreen(h)
	}
	own := "" // the pane a host shows this session's claude in
	if ag, ok := n.agent(id); ok && ag.Agent == "claude" {
		own = ag.PaneID
	}
	if c.pid > 0 {
		for _, pane := range n.panesOfPID(c.pid) {
			if !canRead(pane) {
				continue
			}
			if pane == own {
				return pane
			}
			caller := n.paneCaller(pane)
			n.mu.Lock()
			panePID := n.panePIDs[pane].pid
			n.mu.Unlock()
			if claude.OwnsPane(claudeEvidence(c), id, caller, panePID) {
				return pane
			}
		}
	}
	if canRead(own) {
		return own
	}
	return ""
}

// askTool is Claude Code's question tool.
const askTool = "AskUserQuestion"

func (n *Node) isOutsideListed(id string) bool {
	return n.listPolicy.OutsideHas(id)
}

// pokeOutsideSessionsAsync wakes the session watcher and schedules a serialized flush.
func (n *Node) pokeOutsideSessionsAsync() <-chan struct{} {
	if n.events != nil {
		n.events.Poke(true)
	}
	if n.peer == nil || n.botmuxPending() {
		done := make(chan struct{})
		close(done)
		return done
	}
	return n.notifySessionsSoon()
}

// flushOutsideSessions pokes the watcher and waits until the push is written.
func (n *Node) flushOutsideSessions(ctx context.Context) {
	done := n.pokeOutsideSessionsAsync()
	t := time.NewTimer(listPushWait)
	defer t.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-t.C:
	}
}

// interruptOutside stops an outside Claude's turn through its inbox at priority now. handled is false for a session
// outside the cluster or one a tmux pane runs; a session at rest is a handled no-op.
func (n *Node) interruptOutside(ctx context.Context, id string) (handled bool, err error) {
	c, ok := n.outsideClaude(id)
	if !ok || outsidePane(c) != "" {
		return false, nil
	}
	owner := ownerDeliveryOf(ctx) != nil
	if owner && c.Status == "busy" && n.ccPluginInterrupt(ctx, c, id) {
		return true, nil
	}
	p, has := peerOf(c)
	if !has {
		return true, refusal(peerUnsupported, peerNoInboxMsg, nil)
	}
	if !claude.TurnHeld(c.Status) {
		return true, nil // at rest: nothing to stop, nothing sent
	}
	anchor := peer.NewTranscriptAnchor(n.transcriptPath(id))
	// The owner's Stop says the user pressed it; any other says Persona asked.
	stop := prompts.PeerStop()
	if !owner {
		stop = prompts.PeerRelayStop()
	}
	taken, refused, err := n.putInInbox(ctx, c, p, id, stop, peerNow, "", anchor)
	switch {
	case refused != nil:
		return true, refused
	case taken:
		log.Printf("interrupt %s: claude %d took the stop through its inbox", id, c.pid)
		return true, nil
	case err != nil:
		return true, uncertain(err)
	}
	_, held := peer.HeldNotice(n.transcriptPath(id), anchor.Offset)
	return true, inboxUntaken(held)
}

// outsidePaneGrace: how long a claude in an engine pane no engine lists yet is
// left to its engine (a var: tests set it to 0). paneClaudeForget drops stale entries.
var outsidePaneGrace = 5 * time.Second

const paneClaudeForget = time.Minute

// drivenClaudePane is the pane of an enabled engine whose live claude has the
// session id open and Persona can type into. It applies start-time ownership
// verification for a lagging pane row.
func (n *Node) drivenClaudePane(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	var panes []string
	pids, others := map[string]int{}, map[string]bool{} // which claude names a pane; the panes other live sessions run in
	add := func(pid int) {
		for _, pane := range n.panesOfPID(pid) {
			panes = append(panes, pane)
			pids[pane] = pid
		}
	}
	for _, c := range n.liveClaudes() {
		if !claude.ClaimsPane(claudeEvidence(c)) {
			continue
		}
		if c.SessionID == id {
			add(c.pid)
		} else if c.SessionID != "" {
			for _, pane := range n.panesOfPID(c.pid) {
				others[pane] = true
			}
		}
	}
	if len(panes) == 0 {
		if found := n.findLiveClaudeBySessionID(id, "", ""); found.PID() > 0 {
			add(found.PID())
		}
	}
	panes = slices.DeleteFunc(panes, func(pane string) bool { return !n.paneHostEnabled(pane) })
	if len(panes) == 0 {
		return "", false
	}
	v := n.panes.View()
	last := v.LastPane(id)
	current, otherSession, otherRuntime := claude.ListedPanes(v.HostAgents(), id)
	panes = slices.DeleteFunc(panes, func(pane string) bool {
		if others[pane] || otherRuntime[pane] {
			return true
		}
		if !otherSession[pane] {
			return false
		}
		// Only a start-time-verified session file can supersede a lagging pane row.
		live, ok := n.liveClaudeForPID(pids[pane])
		return !ok || !claude.ProvesSession(claudeEvidence(live), id)
	})
	return claude.PreferredPane(panes, last, current)
}

// enginePaneRefs are the panes a process's engine pane variables name, as the hosts write PaneIDs.
func (n *Node) enginePaneRefs(env map[string]string) []string {
	return claude.EnginePaneRefs(env, n.envPane,
		claude.NewEngineEnvNames(herdrCorePaneEnv, orcaPaneEnv, orcaLegacyPaneEnv, botmuxPaneEnv, ternPaneEnv, rexPaneEnv))
}

const (
	ternPaneEnv = nodeclient.TernPaneEnv
	rexPaneEnv  = nodeclient.RexPaneEnv
)

// tmuxEnv is tmux's own variable in a pane's processes.
const tmuxEnv = "TMUX"

// paneEnvKeys returns the variables read from a process's environment.
func paneEnvKeys() []string {
	return []string{
		herdrPaneEnv, herdrSessionEnv, herdrSocketEnv, herdrCorePaneEnv,
		orcaPaneEnv, orcaLegacyPaneEnv, botmuxPaneEnv, ternPaneEnv, rexPaneEnv,
		tmuxEnv, "CODEX_THREAD_ID",
	}
}

// claudeCLI is Claude Code. A row that names no agent is one too.
type claudeCLI struct{ plainCLI }

func (claudeCLI) readsClaudeFile() bool { return true }

func (claudeCLI) owner(m paneSend) paneOwner { return claudeSend{m} }
func (claudeCLI) live(r *listedPane) liveRow { return claudePaneRow{r} }
func (claudeCLI) resumable() bool            { return true }

func (claudeCLI) owesTranscript(status string) bool {
	return status == proto.StatusWorking || status == proto.StatusDone
}
func (claudeCLI) restored(s *proto.Session, st record.View) { showReadonlyAsPlan(s, st) }

func (c claudeCLI) canBypass(s *proto.Session, pass *listRound) bool {
	if s.Status == proto.StatusOffline || s.Status == proto.StatusInterrupted {
		return c.plainCLI.canBypass(s, pass)
	}
	can, _ := c.n.canBypassKnownIn(nil, s.SessionID, pass.claudeFacts()) // modes.go claudeCanBypass
	return can
}

func (c claudeCLI) toolLoop(s *proto.Session, pass *listRound) {
	s.ToolLoop = c.n.toolLoopOfIn(s.SessionID, pass)
}
func (c claudeCLI) desktopArchived(id string) bool { return c.n.offlineDesktopArchived(id) }

func (c claudeCLI) contextSources(s *proto.Session, detail bool) (profile, transcriptPath string, tools, deferred []string) {
	n := c.n
	if s.Agent == "" {
		return // no configuration is claimed for a row that names no agent
	}
	if detail {
		transcriptPath = n.transcriptPath(s.SessionID)
	}
	if env, ok := n.claudeDirsOwner().SessionEnvCached(s.SessionID); ok {
		profile = env.ConfigDir
	}
	if profile == "" && !s.Assistant && (n.sessionScope != nil || os.Getenv("CLAUDE_CONFIG_DIR") != "") {
		profile = n.claudeDirsOwner().DefaultDir()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if transcriptPath != "" {
		deferred = n.transcriptMetaCache.Metas().Value(transcriptPath).contextStats.DeferredMCPTools()
	}
	return profile, transcriptPath, n.assistantState.ctxTools[s.SessionID], deferred
}

// claudePaneRow is the row of a live Claude Code pane.
type claudePaneRow struct{ *listedPane }

func (r claudePaneRow) dialog(rested string) string {
	// Resting is what its host says, before a lost first message marks the row blocked: the dialog that kept the
	// message out is read and named, not only the generic sentence.
	resting := restingClaude(r.a, rested)
	if osc := r.a.OSC7501; resting || osc != nil && osc.Authoritative && osc.State == dialogwire.OSC7501Blocked {
		r.watched = true
		return r.n.claudeDialogOn(r.id, r.a, resting)
	}
	if r.s.Status == proto.StatusBlocked {
		r.n.lookForPluginAsk(r.id, r.a) // the read above skips it: only for "Turn on the plugin …?" (claudeplugin_ask.go)
	}
	return ""
}

func (r claudePaneRow) settled() {
	if r.parked { // the list's prompt is no suggestion of its
		return
	}
	r.s.Suggestion = r.n.noteStatus(r.id, r.a.PaneID, r.s.Status) // suggestion.go
	r.n.atRest(r.id, r.s.Status)
}

func (r claudePaneRow) said(m quickMeta) (title, model string) {
	r.meta.turnOpen = m.claudeTurn // Claude stores its open turn separately from Codex.
	return r.listedPane.said(m)
}

func (r claudePaneRow) workingOverBlocked(ctx context.Context, since time.Time) bool {
	return r.n.claudeTranscriptWorkingOverBlocked(ctx, r.id, r.a, r.path, r.meta, since, r.now)
}

func (r claudePaneRow) merge() {
	r.n.claudeTerminalSpeedRow(&r.s, r.meta)
	r.introducedAs(r.id)
}

func (r claudePaneRow) decorated() {
	r.n.adoptClaudeTerminalModel(&r.s, r.meta, r.pass) // a /model confirmed in it (#34074)
}
