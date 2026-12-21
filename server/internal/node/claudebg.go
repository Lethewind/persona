package node

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Outside/bg Claude sessions (background daemons, the desktop app, and cli
// claudes in terminals no engine owns) are classified, projected and delivered
// by agentexec/claude.BgFlow behind the BgHost port. The placement rationale
// lives with that type. This file keeps the exact node signatures white-box
// tests and callers depend on, the bgw9bPort adapter, and the rpc/map effects.

const sourceClaudeBg = proto.SourceClaudeBg

const claudeAgentsList = "这个标签停在 Claude Code 的 agents 列表上：打开终端，用方向键选中一个会话、回车进去后再发消息"

// claudeBgStatus maps a claude's sessions/<pid>.json status to the node's: waiting is a question or dialog of its
// own, answered on the computer. shell (Claude Code 2.1.31x and later) is a turn that ended while a background command
// or Monitor still runs, which older builds wrote as idle; the commands come from the transcript (#6363). Anything else
// is unknown.
var claudeBgStatus = map[string]string{
	"busy": proto.StatusWorking, "idle": proto.StatusIdle, "shell": proto.StatusIdle, "waiting": proto.StatusBlocked,
}

// parkedClaudeSessions are the sessions only parked claudes have open, each with the background job it went to. The
// selection state machine lives in agentexec/claude (ParkedSessions); this adapts the node process registry and keeps
// the node parkedJob shape the placement code reads.
func parkedClaudeSessions(procs []claudeProc) map[string]parkedJob {
	in := make([]claude.ParkedProcess, 0, len(procs))
	for _, c := range procs {
		in = append(in, claude.NewParkedProcess(c.Kind, c.JobID, c.ParkedJobID, c.SessionID, c.Name))
	}
	core := claude.ParkedSessions(in)
	out := make(map[string]parkedJob, len(core))
	for id, j := range core {
		out[id] = parkedJob{SessionID: j.SessionID(), Name: j.Name()}
	}
	return out
}

// parkedJob is the live background session a parked session went to: its id and name ("" when it is not running).
type parkedJob struct{ SessionID, Name string }

// shownIn is the job's session when the pane shows it (its name is the pane's title), else "".
func (j parkedJob) shownIn(a host.Agent) string {
	if j.SessionID == "" || !validID(j.SessionID) || j.Name == "" || a.Title != j.Name {
		return ""
	}
	return j.SessionID
}

// onAgentsList is a parked session's pane on the agents list, idle: the state herdr reads off the title is not its.
func onAgentsList(a host.Agent) host.Agent {
	a.AgentStatus = proto.StatusIdle
	return a
}

// agentsListRefusal refuses a message to a parked session whose pane is on the agents list, nil for any other.
func (n *Node) agentsListRefusal(id string) error {
	n.mu.Lock()
	listed := n.onAgentsList[id]
	n.mu.Unlock()
	if !listed {
		return nil
	}
	return refusal(openElsewhere, claudeAgentsList+"。这次没有发送。", map[string]any{"where": whereAgentsList})
}

// bgw9bToProc maps the node process registry value to the sink DTO.
func bgw9bToProc(c claudeProc) claude.BgProc {
	return claude.NewBgProc(
		c.pid, c.SessionID, c.Entrypoint, c.Cwd, c.Name, c.NameSource, c.Kind, c.Status,
		c.StatusUpdatedAt, c.ParkedJobID, c.JobID, c.Spare, c.StartedAt, c.ProcStart,
		c.MessagingSocketPath, c.PeerProtocol, c.Tmux, c.dir,
	)
}

// bgw9bFromProc maps a sink DTO back to the node process value for host calls.
func bgw9bFromProc(p claude.BgProc) claudeProc {
	return claudeProc{
		pid: p.Pid(), SessionID: p.SessionID(), Entrypoint: p.Entrypoint(), Cwd: p.Cwd(),
		Name: p.Name(), NameSource: p.NameSource(), Kind: p.Kind(), Status: p.Status(),
		StatusUpdatedAt: p.StatusUpdatedAt(), ParkedJobID: p.ParkedJobID(), JobID: p.JobID(),
		Spare: p.Spare(), StartedAt: p.StartedAt(), ProcStart: p.ProcStart(),
		MessagingSocketPath: p.MessagingSocketPath(), PeerProtocol: p.PeerProtocol(),
		Tmux: p.Tmux(), dir: p.Dir(),
	}
}

// quickMeta implements the sink BgMetaView read surface directly; the getters
// live here so the projection sees the same meta value the node builds.
func (m quickMeta) Title() string                      { return m.title }
func (m quickMeta) Model() string                      { return m.model }
func (m quickMeta) Surface() string                    { return m.surface }
func (m quickMeta) Cwd() string                        { return m.cwd }
func (m quickMeta) First() string                      { return m.first }
func (m quickMeta) Queue() []string                    { return m.queue }
func (m quickMeta) Wake() bool                         { return m.wake }
func (m quickMeta) Loop() *proto.LoopInfo              { return m.loop }
func (m quickMeta) Goal() *proto.GoalInfo              { return m.goal }
func (m quickMeta) Plan() *proto.PlanInfo              { return m.plan }
func (m quickMeta) ModelFallback() *proto.ModelRefusal { return m.modelFallback }
func (m quickMeta) LastText() string                   { return m.lastText }
func (m quickMeta) AgentIntroduced() bool              { return m.agentIntroduced }
func (m quickMeta) Mode() string                       { return m.mode }
func (m quickMeta) ModeFromHead() bool                 { return m.modeFromHead }
func (m quickMeta) ModeAt() time.Time                  { return m.modeAt }

func bgw9bMetaOf(v claude.BgMetaView) quickMeta {
	m, _ := v.(quickMeta)
	return m
}

// bgw9bDesktopIndex adapts the node desktop index to the sink view.
type bgw9bDesktopIndex struct{ d claudeDesktopIndex }

func (x *bgw9bDesktopIndex) Archived(id string) bool  { return x.d.Archived(id) }
func (x *bgw9bDesktopIndex) Scheduled(id string) bool { return x.d.Scheduled[id] }

// bgw9bPort is the node adapter for claude.BgHost. It carries the optional
// list pass the projection runs under.
type bgw9bPort struct {
	n    *Node
	pass *codexListPass
}

var _ claude.BgHost = bgw9bPort{}

func bgw9bEngineNames() claude.EngineEnvNames {
	return claude.NewEngineEnvNames(herdrCorePaneEnv, orcaPaneEnv, orcaLegacyPaneEnv, botmuxPaneEnv, ternPaneEnv, rexPaneEnv)
}

func (a bgw9bPort) Home() string                          { return a.n.home }
func (a bgw9bPort) ProcessArgv(pid int) ([]string, error) { return processArgv(pid) }
func (a bgw9bPort) CanBypass(pid int) bool                { return claudeCanBypass(pid) }
func (a bgw9bPort) PermissionClass(mode string) string    { return permissionClass(mode) }
func (a bgw9bPort) TuiMode(text string) string            { return tuiMode(text) }
func (a bgw9bPort) TuiPromptingScreen(text string) bool   { return tuiPromptingScreen(text) }

func (a bgw9bPort) ManagedSettingsFiles() []string { return claudeManagedSettingsFiles() }
func (a bgw9bPort) ManagedSettingsDirs() [][]string {
	return [][]string{claudeManagedSettingsDirs, claudeLinuxManagedSettingsDirs}
}
func (a bgw9bPort) ReadSettingsMode(f, cwd, home string) (string, string, error) {
	s, err := readLauncherSettings(f, cwd, home)
	if err != nil {
		return "", "", err
	}
	perms, _ := s["permissions"].(map[string]any)
	if perms == nil {
		return "", "", nil
	}
	dm, _ := perms["defaultMode"].(string)
	db, _ := perms["disableBypassPermissionsMode"].(string)
	return dm, db, nil
}

func (a bgw9bPort) LiveClaudes() []claude.BgProc {
	ps := a.n.liveClaudes()
	out := make([]claude.BgProc, len(ps))
	for i, c := range ps {
		out[i] = bgw9bToProc(c)
	}
	return out
}
func (a bgw9bPort) FindLiveClaudeBySessionID(id string) claude.BgProc {
	// The driven-pane fallback only needs the pid this resolver verified.
	return claude.NewBgProc(a.n.findLiveClaudeBySessionID(id, "", "").pid, "", "", "", "", "", "", "", 0, "", "", false, 0, "", "", 0, "", "")
}
func (a bgw9bPort) LiveClaudeForPID(pid int) (claude.BgProc, bool) {
	c, ok := a.n.liveClaudeForPID(pid)
	return bgw9bToProc(c), ok
}
func (a bgw9bPort) ClaudeFileStart(start string) string { return claudeFileStart(start) }

func (a bgw9bPort) PaneEnvOfPID(pid int) map[string]string {
	if paneEnvOfPID == nil {
		return nil
	}
	return paneEnvOfPID(pid)
}
func (a bgw9bPort) PanesOfPID(pid int) []string { return a.n.panesOfPID(pid) }
func (a bgw9bPort) EnginePaneRefs(env map[string]string) []string {
	return claude.EnginePaneRefs(env, a.n.envPane, bgw9bEngineNames())
}
func (a bgw9bPort) HostKindEnabled(kind string) bool {
	return kind != "" && a.n.hosts != nil && a.n.hosts.Get(kind) != nil
}
func (a bgw9bPort) HostPaneReadable(pane string) bool {
	if a.n.hosts == nil {
		return false
	}
	h, _ := a.n.hosts.Pane(pane)
	return h != nil && drivesScreen(h)
}
func (a bgw9bPort) AgentPane(id string) (string, bool, bool) {
	ag, ok := a.n.agent(id)
	return ag.PaneID, ag.Agent == "claude", ok
}
func (a bgw9bPort) PaneCaller(pane string) string { return a.n.paneCaller(pane) }
func (a bgw9bPort) PanePID(pane string) int {
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	return a.n.panePIDs[pane].pid
}
func (a bgw9bPort) ClaudeAgentInRefs(refs []string) bool {
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	for _, agents := range a.n.hostAgents {
		for _, ag := range agents {
			if ag.Agent == "claude" && slices.Contains(refs, ag.PaneID) {
				return true
			}
		}
	}
	return false
}
func (a bgw9bPort) GraceObserve(pid int, start string, now time.Time, grace, forget time.Duration) bool {
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	if a.n.paneClaudes == nil {
		a.n.paneClaudes = map[int]paneClaudeSeen{}
	}
	return claude.ObservePaneGrace(a.n.paneClaudes, pid, start, now, grace, forget)
}
func (a bgw9bPort) LastPane(id string) string {
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	return a.n.lastPanes[id]
}
func (a bgw9bPort) PaneAgentMaps(id string) (current, otherSession, otherRuntime map[string]bool) {
	current, otherSession, otherRuntime = map[string]bool{}, map[string]bool{}, map[string]bool{}
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	for _, agents := range a.n.hostAgents {
		for _, ag := range agents {
			if ag.PaneID == "" {
				continue
			}
			if sid := ag.SessionID(); sid != "" && sid != id {
				if ag.Agent != "claude" {
					otherRuntime[ag.PaneID] = true
				}
				otherSession[ag.PaneID] = true
				continue
			}
			if ag.Agent == "claude" {
				current[ag.PaneID] = true
			}
		}
	}
	return current, otherSession, otherRuntime
}

func (a bgw9bPort) ReadVisiblePane(ctx context.Context, pane string) (string, error) {
	return a.n.readPane(ctx, pane, "visible", 60)
}
func (a bgw9bPort) MetaNow(path string, st os.FileInfo) claude.BgMetaView {
	return a.n.metaNow(path, st)
}
func (a bgw9bPort) LastTranscriptPermissionMode(path string, size int64) (string, time.Time) {
	return lastTranscriptPermissionMode(path, size)
}
func (a bgw9bPort) SourceDeliveryMode(ctx context.Context) string {
	mode, _ := ctx.Value(sourceDeliveryKey{}).(string)
	return mode
}

func (a bgw9bPort) SaveImages(images []proto.Image) ([]string, error) {
	return a.n.saveImages(images)
}
func (a bgw9bPort) AttachImages(text string, paths []string) string { return attachImages(text, paths) }
func (a bgw9bPort) TranscriptPath(id string) string                 { return a.n.transcriptPath(id) }
func (a bgw9bPort) PendingOutsideAsk(c claude.BgProc) bool {
	return a.n.pendingOutsideAsk(bgw9bFromProc(c)) != nil
}
func (a bgw9bPort) HasOwnerDelivery(ctx context.Context) bool { return ownerDeliveryOf(ctx) != nil }
func (a bgw9bPort) OwnerSetUserInput(ctx context.Context) {
	if o := ownerDeliveryOf(ctx); o != nil {
		o.as, o.reason = deliveredUserInput, ""
	}
}
func (a bgw9bPort) OwnerSetRelayed(ctx context.Context, reason string) {
	if o := ownerDeliveryOf(ctx); o != nil {
		o.as, o.reason = deliveredRelayed, reason
	}
}
func (a bgw9bPort) CcPluginSend(ctx context.Context, c claude.BgProc, id, text string) (bool, string) {
	return a.n.ccPluginSend(ctx, bgw9bFromProc(c), id, text)
}
func (a bgw9bPort) CcPluginInterrupt(ctx context.Context, c claude.BgProc, id string) bool {
	return a.n.ccPluginInterrupt(ctx, bgw9bFromProc(c), id)
}
func (a bgw9bPort) MarkSendQueued(ctx context.Context) { markSendQueued(ctx) }
func (a bgw9bPort) SendVoice(ctx context.Context) peer.Voice {
	return peerVoiceOf(ctx, a.n.bin, a.n.exe)
}
func (a bgw9bPort) StopVoice(ctx context.Context) peer.Voice { return peerVoiceOf(ctx) }
func (a bgw9bPort) PeerSendAt(ctx context.Context, p peer.Peer, id, text, priority string) error {
	return peerSendAt(ctx, p, id, text, priority)
}
func (a bgw9bPort) PeerTaken(ctx context.Context, find func() string, offset int64, text string, wait time.Duration) bool {
	return peerTaken(ctx, find, offset, text, wait)
}
func (a bgw9bPort) AddHeldSend(ctx context.Context, id, text string, offset int64, at time.Time) {
	path := a.n.transcriptPath(id)
	cause, held := peerHeldNotice(path, offset)
	a.n.heldSends.add(id, text, relayFromOf(ctx), cause, held, at, offset)
}
func (a bgw9bPort) PeerStopMessage() string      { return prompts.PeerStop() }
func (a bgw9bPort) PeerRelayStopMessage() string { return prompts.PeerRelayStop() }

func (a bgw9bPort) SetOutsideListed(listed map[string]bool) { a.n.setOutsideListed(listed) }
func (a bgw9bPort) ClaudeProcHerdrSession(c claude.BgProc) string {
	return a.n.claudeProcHerdrSession(bgw9bFromProc(c))
}
func (a bgw9bPort) HerdrSessionBlocked(name string) bool { return a.n.herdrSessionBlocked(name) }
func (a bgw9bPort) IsAssistantSessionIn(id string) bool  { return a.n.isAssistantSessionIn(id, a.pass) }
func (a bgw9bPort) KeptSessions() map[string]bool        { return a.n.keptSessions() }
func (a bgw9bPort) NoteHerdrSessionID(id, sess string)   { a.n.noteHerdrSessionID(id, sess) }
func (a bgw9bPort) TranscriptPathIn(id string) string    { return a.n.transcriptPathIn(id, a.pass) }
func (a bgw9bPort) PassStat(path string) (os.FileInfo, error) {
	return a.pass.stat(path)
}
func (a bgw9bPort) Meta(path string, st os.FileInfo) claude.BgMetaView {
	return a.n.meta(path, st)
}
func (a bgw9bPort) ZeroMeta() claude.BgMetaView { return quickMeta{} }
func (a bgw9bPort) LastUsed(m claude.BgMetaView, st os.FileInfo) time.Time {
	return lastUsed(bgw9bMetaOf(m), st)
}
func (a bgw9bPort) MapStatus(raw string) string { return claudeBgStatus[raw] }
func (a bgw9bPort) ReadDesktopIndex() claude.BgDesktopIndex {
	return &bgw9bDesktopIndex{d: readClaudeDesktopIndex(a.n.home)}
}
func (a bgw9bPort) DesktopTurnUnread(id string, idx claude.BgDesktopIndex) bool {
	x, ok := idx.(*bgw9bDesktopIndex)
	if !ok {
		return false
	}
	return a.n.desktopTurnUnread(id, x.d)
}
func (a bgw9bPort) ShownModel(id, model string) string    { return a.n.shownModel(id, model) }
func (a bgw9bPort) CcPluginInput(id string, pid int) bool { return a.n.ccPluginInput(id, pid) }
func (a bgw9bPort) CcPluginSettingsCapable(id string, pid int) bool {
	return a.n.ccPluginSettingsCapable(id, pid)
}
func (a bgw9bPort) CcPluginPermissionsCapable(id string, pid int) bool {
	return a.n.ccPluginPermissionsCapable(id, pid)
}
func (a bgw9bPort) CcPluginClassicPassedOver(id string, pid int) bool {
	return a.n.ccPluginClassicPassedOver(id, pid)
}
func (a bgw9bPort) CcPluginsInterruptCapable(id string, pid int) bool {
	return a.n.ccPlugins.interruptCapable(id, pid)
}
func (a bgw9bPort) ObservedEffort(id string) (string, int64, int) {
	obs, pid := a.n.ccPlugins.observedEffort(id)
	return obs.Level, obs.AtMS, pid
}
func (a bgw9bPort) DialogOn(id, pane string) string { return a.n.dialogOn(id, pane) }
func (a bgw9bPort) ActiveAsk(id string) bool        { return a.n.activeAskTable().Active(id) }
func (a bgw9bPort) HasActivePermission(id string) bool {
	return a.n.ccPlugins.hasActivePermission(id)
}
func (a bgw9bPort) HasOutsideAsk(id string) bool  { return a.n.cx.hasOutsideAsk(id) }
func (a bgw9bPort) HeldHasRecords(id string) bool { return a.n.heldSends.hasRecords(id) }
func (a bgw9bPort) HeldHasConfirmed(id string, at time.Time) bool {
	return a.n.heldSends.hasConfirmed(id, at)
}
func (a bgw9bPort) ReconcileHeld(id string, c claude.BgProc) {
	a.n.reconcileHeldSends(id, bgw9bFromProc(c))
}
func (a bgw9bPort) SetSessionContext(s *proto.Session, m claude.BgMetaView) {
	a.n.setSessionContext(s, bgw9bMetaOf(m))
}
func (a bgw9bPort) OrcaNote(id, first, path string) { a.n.orcaHeads.note(id, first, path) }
func (a bgw9bPort) AgentIntroducedByEnv(env map[string]string, agent, id string) bool {
	return agentIntroducedByEnv(env, agent, id)
}
func (a bgw9bPort) SetClaudeProcessWindow(s *proto.Session, env map[string]string) {
	setClaudeProcessWindow(s, env)
}
func (a bgw9bPort) CurrentModesWithEffort(id string, m claude.BgMetaView, level string, at time.Time) (string, string) {
	return a.n.currentModesWithEffort(id, bgw9bMetaOf(m), level, at)
}
func (a bgw9bPort) MetaPutActivity(s *proto.Session, m claude.BgMetaView) {
	bgw9bMetaOf(m).putActivity(s)
}
func (a bgw9bPort) MetaTurnErrSet(s *proto.Session, m claude.BgMetaView) {
	mm := bgw9bMetaOf(m)
	mm.turnErr.set(s)
}
func (a bgw9bPort) SetBackground(s *proto.Session, m claude.BgMetaView) {
	a.n.setBackground(s, bgw9bMetaOf(m))
}
func (a bgw9bPort) SetBackgroundWait(s *proto.Session) { a.n.setBackgroundWait(s) }
func (a bgw9bPort) SubagentsInPass(id string) []proto.Subagent {
	return a.n.subagentsInPass(id, a.pass)
}
func (a bgw9bPort) DecorateClaudeDesktop(s *proto.Session, idx claude.BgDesktopIndex, projects map[string]string) {
	x, ok := idx.(*bgw9bDesktopIndex)
	if !ok {
		return
	}
	a.n.decorateClaudeDesktop(s, x.d, projects)
}
func (a bgw9bPort) DecorateIn(s *proto.Session)               { a.n.decorateIn(s, a.pass) }
func (a bgw9bPort) SettleDownstreamArchived(s *proto.Session) { settleDownstreamArchived(s) }
func (a bgw9bPort) Untitled(s *proto.Session, m claude.BgMetaView) {
	untitled(s, bgw9bMetaOf(m))
}
func (a bgw9bPort) Snippet(s string) string { return snippet(s) }

// bgw9bOutcomeError translates a sink delivery outcome into the node error the
// callers and white-box tests observe, keeping map payload construction here.
func bgw9bOutcomeError(o claude.BgSendOutcome) (bool, error) {
	switch o.Kind() {
	case claude.BgOutcomeOK:
		return o.Handled(), nil
	case claude.BgOutcomeRefusal:
		var data map[string]any
		if o.PidPayload() {
			data = map[string]any{"pid": o.Pid()}
		}
		return true, refusal(o.Code(), o.Message(), data)
	case claude.BgOutcomeUncertain:
		return true, uncertain(o.Err())
	case claude.BgOutcomeHeld:
		return true, heldOnComputer()
	case claude.BgOutcomeUnconfirmed:
		return true, unconfirmed()
	default:
		return o.Handled(), nil
	}
}

// outsideSource is the source a live claude outside Persona's panes lists under.
func (n *Node) outsideSource(c claudeProc) string {
	return claude.NewBgFlow(bgw9bPort{n: n}).OutsideSource(bgw9bToProc(c), outsidePaneGrace, paneClaudeForget)
}

// claudeInPane reports whether the claude runs in a pane an enabled engine lists.
func (n *Node) claudeInPane(c claudeProc) bool {
	return claude.NewBgFlow(bgw9bPort{n: n}).ClaudeInPane(bgw9bToProc(c), outsidePaneGrace, paneClaudeForget)
}

// claudeSessions lists live claudes outside Persona's panes that are not in seen.
func (n *Node) claudeSessions(procs []claudeProc, seen map[string]bool, livePanes map[string]bool) []proto.Session {
	return n.claudeSessionsIn(procs, seen, livePanes, nil)
}

func (n *Node) claudeSessionsIn(procs []claudeProc, seen map[string]bool, livePanes map[string]bool, pass *codexListPass) []proto.Session {
	bg := make([]claude.BgProc, len(procs))
	for i, c := range procs {
		bg[i] = bgw9bToProc(c)
	}
	return claude.NewBgFlow(bgw9bPort{n: n, pass: pass}).SessionsIn(bg, seen, livePanes, outsidePaneGrace, paneClaudeForget)
}

// outsideCapabilities: read always; send when its peer inbox is usable.
func outsideCapabilities(c claudeProc) (*proto.SessionCapabilities, string) {
	return claude.OutsideCapabilities(bgw9bToProc(c))
}

// outsidePane is the tmux pane an outside claude runs in, "" when none.
func outsidePane(c claudeProc) string {
	return claude.NewBgFlow(bgw9bPort{}).OutsidePane(bgw9bToProc(c))
}

// outsidePaneOf is the tmux pane a session outside Persona's panes runs in.
func (n *Node) outsidePaneOf(id string) string {
	c, ok := n.outsideClaude(id)
	if !ok {
		return ""
	}
	return outsidePane(c)
}

// outsideClaude is the live claude outside Persona's panes that has id open.
func (n *Node) outsideClaude(id string) (claudeProc, bool) {
	c, ok := claude.NewBgFlow(bgw9bPort{n: n}).OutsideClaude(id, outsidePaneGrace, paneClaudeForget)
	if !ok {
		return claudeProc{}, false
	}
	return bgw9bFromProc(c), true
}

// sendOutside sends text to an outside Claude through its plugin or peer inbox.
func (n *Node) sendOutside(ctx context.Context, id, text string, images []proto.Image) (handled bool, err error) {
	return n.sendOutsidePriority(ctx, id, text, images, "")
}

// sendOutsidePriority is sendOutside with an established priority.
func (n *Node) sendOutsidePriority(ctx context.Context, id, text string, images []proto.Image, forced string) (handled bool, err error) {
	o := claude.NewBgFlow(bgw9bPort{n: n}).SendOutsidePriority(
		ctx, id, text, images, forced, peerConfirmWait, outsidePaneGrace, paneClaudeForget,
	)
	return bgw9bOutcomeError(o)
}

// peerAttest is the from-mode the node states for a message to session id.
func (n *Node) peerAttest(ctx context.Context, c claudeProc, id string) string {
	return claude.NewBgFlow(bgw9bPort{n: n}).PeerAttest(ctx, bgw9bToProc(c), id)
}

// peerSessionClass is the classifier without a send context.
func peerSessionClass(n *Node, c claudeProc, id string) string {
	return peerSessionClassAt(context.Background(), n, c, id)
}

// peerSessionClassAt also accepts plan mode for owner delivery when bypass is possible.
func peerSessionClassAt(ctx context.Context, n *Node, c claudeProc, id string) string {
	return claude.NewBgFlow(bgw9bPort{n: n}).PeerSessionClassAt(ctx, bgw9bToProc(c), id)
}

// liveClaudePane returns a readable terminal pane hosting claude c, or "".
func (n *Node) liveClaudePane(c claudeProc, id string) string {
	return claude.NewBgFlow(bgw9bPort{n: n}).LiveClaudePane(bgw9bToProc(c), id)
}

// claudeSettingsDefaultMode reads permissions.defaultMode from the effective settings hierarchy.
func claudeSettingsDefaultMode(args []string, cwd, configDir, home string) string {
	return claude.NewBgFlow(bgw9bPort{}).SettingsDefaultMode(args, cwd, configDir, home)
}

// peerSessionModeAt reads the current permission mode from pane, transcript or argv evidence.
func peerSessionModeAt(ctx context.Context, n *Node, c claudeProc, id string) string {
	return claude.NewBgFlow(bgw9bPort{n: n}).PeerSessionModeAt(ctx, bgw9bToProc(c), id)
}

// withComputerWait gives sendOutside somewhere to say the message waits behind a computer-only dialog.
func withComputerWait(ctx context.Context) (context.Context, *bool) {
	return claude.WithComputerWait(ctx)
}

// askTool is Claude Code's question tool.
const askTool = "AskUserQuestion"

// askingOutside reports whether outside claude c waits on an open AskUserQuestion.
func (n *Node) askingOutside(c claudeProc) bool {
	return n.pendingOutsideAsk(c) != nil
}

func (n *Node) setOutsideListed(listed map[string]bool) {
	n.mu.Lock()
	if len(listed) == 0 {
		n.outsideListed = nil
	} else {
		n.outsideListed = listed
	}
	n.mu.Unlock()
}

func (n *Node) isOutsideListed(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.outsideListed[id]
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
	n.awaitOutsideSessionPush(ctx, n.pokeOutsideSessionsAsync())
}

func (n *Node) awaitOutsideSessionPush(ctx context.Context, done <-chan struct{}) {
	t := time.NewTimer(listPushWait)
	defer t.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-t.C:
	}
}

// interruptOutside stops an outside Claude's turn through its inbox at priority now.
func (n *Node) interruptOutside(ctx context.Context, id string) (handled bool, err error) {
	o := claude.NewBgFlow(bgw9bPort{n: n}).InterruptOutside(
		ctx, id, peerConfirmWait, outsidePaneGrace, paneClaudeForget,
	)
	return bgw9bOutcomeError(o)
}

// heldOnComputer is the outcome of a message the session held for computer approval.
func heldOnComputer() error {
	b, _ := json.Marshal(map[string]any{"delivered": deliveredUnknown})
	return &rpc.Error{Code: peerHeld, Message: peerHeldMsg, Data: b}
}

// unconfirmed is the outcome of a message the inbox read but the session has not taken.
func unconfirmed() error {
	b, _ := json.Marshal(map[string]any{"delivered": deliveredUnknown})
	return &rpc.Error{Code: peerUnconfirmed, Message: peerUnconfirmedMsg, Data: b}
}

// paneClaudeSeen is the node alias of the sink grace-book entry; the map field
// in node.go keeps this type.
type paneClaudeSeen = claude.PaneGraceSeen

// outsidePaneGrace: how long a claude in an engine pane no engine lists yet is
// left to its engine (a var: tests set it to 0). paneClaudeForget drops stale entries.
var outsidePaneGrace = 5 * time.Second

const paneClaudeForget = time.Minute

// drivenClaudePane is the pane of an enabled engine whose live claude has the
// session id open and Persona can type into.
func (n *Node) drivenClaudePane(id string) (string, bool) {
	return claude.NewBgFlow(bgw9bPort{n: n}).DrivenClaudePane(id)
}

// enginePaneRefs are the panes a process's engine pane variables name, as the hosts write PaneIDs.
func (n *Node) enginePaneRefs(env map[string]string) []string {
	return claude.EnginePaneRefs(env, n.envPane, bgw9bEngineNames())
}

const (
	ternPaneEnv = nodeclient.TernPaneEnv
	rexPaneEnv  = nodeclient.RexPaneEnv
)

// enginePaneEnvs are the variables Persona's engines set in their panes' processes.
var enginePaneEnvs = []string{herdrPaneEnv, herdrSessionEnv, herdrSocketEnv, herdrCorePaneEnv, orcaPaneEnv, orcaLegacyPaneEnv,
	botmuxPaneEnv, ternPaneEnv, rexPaneEnv}

// tmuxEnv is tmux's own variable in a pane's processes.
const tmuxEnv = "TMUX"

// paneEnvKeys are the variables read from a process's environment.
var paneEnvKeys = append(append([]string{}, enginePaneEnvs...), tmuxEnv, "CODEX_THREAD_ID")
