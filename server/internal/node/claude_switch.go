package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Claude Code's own part of a switch: what leaving, coming back, resuming on a launcher and starting again for a mode
// take (sessionexec/switchflow), and what it needs to know of the claude process that runs a session.

// ownLauncher is the launcher session id runs on, as its row says it, and whether that is known: Persona's record, a
// runtime's row, the one its process's environment names (inferLauncher); else plain claude, as the apps take it, not
// known.
func (n *Node) ownLauncher(id string) (string, bool) {
	if st, ok := n.state.Get(id); ok && st.Launcher() != "" {
		return st.Launcher(), true
	}
	if s, _, listed := n.runtimes.rowOf(id); listed && s.Launcher != "" {
		return s.Launcher, true
	}
	if l := n.inferLauncher(id); l != "" {
		return l, true
	}
	return "claude", false
}

// switchCwd is the directory session id's conversation belongs to, which `claude --resume` must run in: Claude Code
// finds a conversation by the project folder named after the directory it started in (sessionassistant.ClaudeProjectName). The first of
// the record's directory, the agent's, and the one its transcript names whose name (or its real path's) is the
// transcript's project folder; "" when none is. With no transcript yet (it starts under its id), the record's or the
// agent's.
func (n *Node) switchCwd(id string, a host.Agent) string {
	st, _ := n.state.Get(id)
	return modelswitch.ProjectCwd(n.transcriptPath(id), st.Cwd(), a.Cwd, n.metaOf(id).cwd)
}

// checkSwitchLauncher checks that launcher can resume session id: it is on this computer, runs Claude Code, takes
// model when one is given, and keeps Claude Code's data where the conversation is. It returns that config directory
// and whether it could be told (launcherClaudeDir).
func (n *Node) checkSwitchLauncher(ctx context.Context, id, launcher, model string) (string, bool, error) {
	rid, err := n.launcherRuntime(ctx, launcher)
	if err != nil {
		return "", false, err
	}
	if rid != "" {
		return "", false, refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s belongs to a runtime, not to Claude Code", launcher), nil)
	}
	if isDesktopLauncher(launcher) {
		return "", false, refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s starts a new session in Claude's desktop app, not this one in its terminal", launcher), nil)
	}
	if agent := n.launcherModelsAgent(ctx, launcher, ""); agent != "claude" {
		return "", false, refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s runs %s, not Claude Code", launcher, agent), nil)
	}
	if err := n.launcherTakes(ctx, launcher, model); err != nil {
		return "", false, err
	}
	dir, known := n.launcherClaudeDir(ctx, launcher)
	return dir, known, n.checkSwitchConfigDir(id, launcher, dir, known)
}

// launcherTakes refuses launcher when it would not run model ("": its own).
func (n *Node) launcherTakes(ctx context.Context, launcher, model string) error {
	if model != "" {
		if _, err := n.launcherModelCheck(ctx, launcher, model); err != nil {
			return refusal(proto.CodeSwitchModelLocked, fmt.Sprintf("launcher %s would not run model %s: %v", launcher, model, err), nil)
		}
	}
	return nil
}

// checkSwitchConfigDir refuses launcher for session id when its Claude config directory dir does not hold the
// conversation at its latest (the newest copy, transcriptPath): --resume there would not find it, or would go on from
// an older point. A directory that cannot be told (known false) passes: its start fails safely and the switch rolls
// back. So does a session with no transcript yet (it starts under its id).
func (n *Node) checkSwitchConfigDir(id, launcher, dir string, known bool) error {
	msg := modelswitch.CheckSwitchConfigDir(id, n.transcriptPath(id), launcher, dir, known, n.logf)
	if msg == "" {
		return nil
	}
	return refusal(proto.CodeSwitchConfigDir, msg, nil)
}

// loginShellConfigDir is $CLAUDE_CONFIG_DIR of the interactive login shell ("" when it sets none), and whether the
// shell answered: what a launcher that sets no directory of its own runs claude with in a terminal. A variable so tests
// stay shell-free.
var loginShellConfigDir = func(ctx context.Context) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, claude.OnboardingShellEnvTimeout)
	defer cancel()
	out, err := oneShot(loginShell(ctx, localEnvironmentRead("CLAUDE_CONFIG_DIR", "__PERSONA_CONFIG_DIR__"))).Output()
	if err != nil {
		return "", false
	}
	return modelswitch.MarkedConfigDir(string(out), "__PERSONA_CONFIG_DIR__")
}

// launcherClaudeDir is the Claude config directory a terminal Agent started through launcher runs with: the one the
// launcher sets (a managed provider's environment, the machine's start directory for plain claude, what the probe saw a
// shell launcher export, ~/.claude when it unsets the variable), else the shell's ($CLAUDE_CONFIG_DIR of the login
// shell, else ~/.claude). known false when it cannot be told: a launcher the probe cannot follow or that is a script on
// PATH (read, not run), a login shell that did not answer, a value that is empty or relative. The environment of the
// pane's own shell is not read: it is taken to be the login shell's.
func (n *Node) launcherClaudeDir(ctx context.Context, launcher string) (string, bool) {
	in := modelswitch.ClaudeDirInput{Home: n.home, IsPlainClaude: launcher == "claude",
		LoginShell: func() (string, bool) { return loginShellConfigDir(ctx) },
		Probe: func() (modelswitch.ProbeView, bool) {
			p, err := n.launcherProbe(ctx, launcher)
			return modelswitch.ProbeView{Agent: p.Agent, Args: p.Args, Env: p.Env, Shell: p.Shell, Unset: p.Unset}, err == nil && p.Shell != nil
		}}
	if n.sessionScope != nil {
		in.SessionScopeDir, in.SessionScopeOK = n.sessionScope.claude, true
	}
	if l, managed := n.managed.Launcher(launcher); managed {
		in.Managed, in.Local = true, l.Local
		if d, set := providerEnv(l, "", "", false)["CLAUDE_CONFIG_DIR"]; set {
			in.ManagedConfigDir, in.ManagedConfigSet = d, true
		}
	}
	if launcher == "claude" {
		if d := n.claudeStartDir.Load(); d != nil {
			in.ClaudeStartDir = *d
		}
	}
	return modelswitch.ResolveClaudeConfigDir(in)
}

// switchModel is the model a switch to launcher starts the conversation in cwd with when none was picked: what a new
// session of that launcher runs (resumeModelOf; its settings read in dir, the default one when that cannot be told),
// "" when the launcher names its model itself. ok false when that cannot be seen: a managed provider that names no
// model, a launcher the probe cannot follow.
func (n *Node) switchModel(launcher, cwd, dir string, dirKnown bool) (string, bool) {
	if l, managed := n.managed.Launcher(launcher); managed {
		env := providerEnv(l, "", "", false)
		for _, k := range nodeassistant.ClaudeModelVars() {
			if env[k] != "" {
				return "", true
			}
		}
		return "", modelswitch.LocalNamesModel(l)
	}
	if !dirKnown {
		dir = n.claudeDirsOwner().DefaultDir()
	}
	return n.resumeModelOf(launcher, cwd, "", dir)
}

func pickModelRefusal(launcher string) error {
	return refusal(proto.CodeSwitchPickModel, fmt.Sprintf("what launcher %s runs by default cannot be seen: pick one of its models", launcher), nil)
}

// ranExecution is what session id runs now on its own launcher, to bring it back with after a failed switch: the model
// last switched to from the app (model_switch.go's /model, kept for the node's lifetime), else the record's (prev; ""
// lets --resume bring back the model the conversation last ran), and the mode a plan goes on in. Not the transcript's
// model: a gateway may answer under another name than the id it takes.
func (n *Node) ranExecution(id string, prev *record.LaunchRestore) modelExecution {
	return modelExecution{Execution: modelswitch.RanExecution(modelswitch.SourceModel{
		ModelSource: prev.ModelSource(), Model: prev.Model(), ModelFingerprint: prev.ModelFingerprint(),
		PlanThen: prev.PlanThen(), DispatchReadonly: prev.DispatchReadonly(),
	}, n.pickedModel(id))}
}

func (c claudeCLI) Own(id string) (string, bool) { return c.n.ownLauncher(id) }

func (c claudeCLI) Busy(ctx context.Context, id string) string { return c.n.switchBusy(ctx, id) }

func (c claudeCLI) Folder(id string, a host.Agent) string { return c.n.switchCwd(id, a) }

func (c claudeCLI) StillOpen(id string) error {
	if c.n.openElsewhereRefusal(id) != nil {
		return errors.New("a claude still has the conversation open")
	}
	return nil
}

func (c claudeCLI) CheckBack(ctx context.Context, id, own string) error {
	_, _, err := c.n.checkSwitchLauncher(ctx, id, own, "")
	return err
}

func (c claudeCLI) RanWith(id string, prev record.View) switchflow.Ran {
	r := c.n.resumeWith(id, sendOpts{})
	return switchflow.NewRan(r.mode, r.effort, claudeRelaunch{c.n.ranExecution(id, prev.LaunchRestore()).Execution}, r.mode)
}

// ComeBack brings the agent back as a launcher switch does (#5035): the model it last switched to, its modes, and the
// record put back as it was.
func (c claudeCLI) ComeBack(ctx context.Context, m *switchflow.Move) error {
	m.RestoreRecord(c.n.state)
	ran := m.Ran()
	_, err := c.n.start(ctx, m.Folder(), m.Own(), "", m.ID(), m.Site().Agent().WorkspaceID, ran.BackMode(), ran.Effort(), "", "", "claude", modelExecution{Execution: ran.Launch().(claudeRelaunch).Execution})
	m.RestoreRecord(c.n.state) // the start wrote a new record, whether it came up or not
	return err
}

func (claudeCLI) CheckEffort(effort string) error {
	return modelswitch.ValidEngineEffort("claude", effort)
}

func (c claudeCLI) CheckLauncher(ctx context.Context, launcher, model string) error {
	if err := c.n.launcherRuns(ctx, launcher, "claude"); err != nil {
		return err
	}
	if err := c.n.codexFunctionLauncher(ctx, launcher, true); err != nil {
		return refusal(proto.CodeSwitchOtherAgent, err.Error(), nil)
	}
	return c.n.launcherTakes(ctx, launcher, model)
}

func (claudeCLI) Fresh(_ context.Context, ps proto.PendingSwitch) (model, effort string, err error) {
	return ps.Model, "", nil
}

// claudeRelaunch is how a claude starts again (switchflow.Relaunch).
type claudeRelaunch struct{ modelswitch.Execution }

func (l claudeRelaunch) ModelName() string { return l.Model }

// freshExecution is what a fresh session of a switch runs with, under the task's own bounds.
func freshExecution(m *switchflow.Move) modelExecution {
	return modelExecution{Execution: modelswitch.Execution{Model: m.FreshModel(), Effort: m.Effort(), TaskInstructions: m.Before().TaskInstructions(), EnforceReadonly: m.Before().DispatchReadonly()}}
}

// Parked: a Claude Code session needs its transcript, its project's folder, nothing having it open, and a launcher
// whose config directory holds its newest copy (checkSwitchConfigDir); without a model picked, one the launcher runs by
// default that can be seen, unless the session ran on that launcher (--resume brings back the model it ran last, #2487).
func (c claudeCLI) Parked(ctx context.Context, p *switchflow.Plan, id string) (cwd, model, why string) {
	n := c.n
	if !nodeclient.ValidSessionID(id) {
		return "", "", "not a Claude Code session"
	}
	if n.transcriptPath(id) == "" {
		return "", "", "its transcript is gone"
	}
	if _, live := n.agent(id); live {
		return "", "", "it runs"
	}
	if r := n.openElsewhereRefusal(id); r != nil {
		return "", "", r.Error()
	}
	if cwd, why = modelswitch.ParkedFolder(n.switchCwd(id, host.Agent{})); why != "" {
		return "", "", why
	}
	dir, known := n.launcherClaudeDir(ctx, p.Launcher())
	if err := n.checkSwitchConfigDir(id, p.Launcher(), dir, known); err != nil {
		return "", "", err.Error()
	}
	if p.Model() != "" {
		return cwd, p.Model(), ""
	}
	model, ok := n.switchModel(p.Launcher(), cwd, dir, known)
	if st, _ := n.state.Get(id); !ok && st.Launcher() != p.Launcher() {
		return "", "", "the model launcher " + p.Launcher() + " runs by default cannot be seen"
	}
	return cwd, model, ""
}

// StartLeg: a claude that came up behind a dialog of its own has its first message held back (firstPrompt); the handoff
// waits on its record for the next message sent to it (PendingHandoff, send.go), so the words the user sends again do not
// go without it.
func (c claudeCLI) StartLeg(ctx context.Context, m *switchflow.Move, h *recordwire.Handoff, cwd, prompt string) (string, error) {
	n, ps, began, workspace := c.n, m.Pick(), time.Now(), m.Site().Agent().WorkspaceID
	id := m.Parked()
	if h.Resumed {
		s, err := n.start(ctx, cwd, ps.Launcher, prompt, id, workspace, m.Mode(), ps.Effort, "", "", "claude", modelExecution{Execution: modelswitch.Execution{Model: m.ResumeModel(), EnforceReadonly: m.Before().DispatchReadonly()}})
		if err == nil && s.PaneID != m.Site().Agent().PaneID {
			// it came up somewhere else meanwhile: start found it running and typed nothing
			err = fmt.Errorf("session %s runs in %s", id, s.PaneID)
		}
		if err != nil {
			return id, err
		}
	} else {
		id = newUUID()
		_, err := n.start(ctx, cwd, ps.Launcher, prompt, "", workspace, m.Mode(), ps.Effort, "", id, "claude", freshExecution(m))
		if err != nil && !maybeDelivered(err) {
			n.state.TransferEngineHistory(id, nil)
		}
		if err != nil {
			return id, err
		}
	}
	if n.firstPromptHeldBack(id, began) {
		n.logf("session %s: its first message was held back by a dialog: the handoff waits for the next message", id)
		held := *h
		held.At = began.UTC()
		n.state.HoldHandoff(id, held)
	}
	return id, nil
}

// firstPromptHeldBack: session id's start, from began on, did not type its first message (a dialog of claude's own
// had the keyboard, held for it or not, the ultracode command may sit in the box: firstPrompt, start).
func (n *Node) firstPromptHeldBack(id string, began time.Time) bool {
	lost, ok := n.lostFirst.get(id)
	return ok && !lost.at.Before(began) && (lost.why == lostDialog || lost.why == lostDialogHeld || lost.why == lostUltracode)
}

func (c claudeCLI) AcceptedModel(m *switchflow.Move, newID string) {
	switchConnection{c.n}.NoteSwitchedModel(newID, m.Pick())
}

func (c claudeCLI) Off(id string) bool { return c.n.offLauncher(id) }

// PlanLauncher works out the conversation's directory, the launcher's checks, and the model to start with when none was
// picked.
func (c claudeCLI) PlanLauncher(ctx context.Context, id string, site switchflow.Site, ps proto.PendingSwitch) (cwd string, forward switchflow.Relaunch, err error) {
	n := c.n
	if _, known := n.ownLauncher(id); !known {
		return "", nil, switchflow.SwitchUnsupported("Persona cannot tell which launcher it runs on (it did not start it, and its environment names none), so it could not bring it back on it")
	}
	if cwd = n.switchCwd(id, site.Agent()); cwd == "" {
		return "", nil, switchflow.SwitchUnsupported("Persona cannot tell which folder its conversation belongs to")
	}
	dir, dirKnown, err := n.checkSwitchLauncher(ctx, id, ps.Launcher, ps.Model)
	if err != nil {
		return "", nil, err
	}
	st, _ := n.state.Get(id)
	run := modelswitch.Execution{Source: st.ModelSource(), Model: ps.Model, PlanThen: n.planThen(id)}
	if run.Model == "" && st.Launcher() == ps.Launcher && n.offLauncher(id) {
		run.Model = st.Model()
	}
	if run.Model == "" {
		var ok bool
		if run.Model, ok = n.switchModel(ps.Launcher, cwd, dir, dirKnown); !ok {
			return "", nil, pickModelRefusal(ps.Launcher)
		}
	}
	return cwd, claudeRelaunch{run}, nil
}

func (c claudeCLI) PlanStopped(ctx context.Context, id, launcher, model string) (string, error) {
	dir, known, err := c.n.checkSwitchLauncher(ctx, id, launcher, model)
	if err != nil || model != "" {
		return model, err
	}
	model, ok := c.n.switchModel(launcher, c.n.switchCwd(id, host.Agent{}), dir, known)
	if !ok {
		return "", pickModelRefusal(launcher)
	}
	return model, nil
}

func (c claudeCLI) Relaunch(ctx context.Context, id, launcher, cwd, workspace string, as switchflow.Ran) (string, error) {
	s, err := c.n.start(ctx, cwd, launcher, "", id, workspace, as.Mode(), as.Effort(), "", "", "claude", modelExecution{Execution: as.Launch().(claudeRelaunch).Execution})
	if err != nil {
		return "", err
	}
	return s.PaneID, nil
}

// Starting again for a mode no key reaches (switchflow.Restarter).

func (c claudeCLI) Turn(ctx context.Context, id string) (func(), error) {
	return c.n.inputTurn(ctx, id)
}

func (c claudeCLI) Process(ctx context.Context, id string) switchflow.Process {
	p := c.n.liveClaudeProcessInfo(ctx, id)
	return switchflow.NewProcess(p.PID(), p.Start(), p.Pane(), p.PanePID())
}

// Gone: a process in a PID namespace the node cannot see into, known by its pane and its pid there, is confirmed through
// the terminal host when sure.
func (c claudeCLI) Gone(ctx context.Context, id string, t switchflow.RestartTicket, sure bool) (why, code string, err error) {
	n := c.n
	hp, hs := n.hooks.Process(id)
	a, _ := n.agent(id)
	why, code = t.Gone(processAlive(t.Proc().PID(), t.Proc().Start()), a.PaneID, hp, hs, hp > 0 && processAlive(hp, hs))
	if why != "" || !sure || t.Proc().PID() > 0 {
		return why, code, nil
	}
	procs, _, _, err := n.paneForegroundProcesses(ctx, t.Proc().Pane())
	if err != nil && !paneGone(err) || slices.ContainsFunc(procs, func(p herdr.Process) bool {
		return p.PID == t.Proc().PanePID() && claude.RawHerdrProcessIsClaude(p, claude.IsClaudeCmd)
	}) {
		return "", "", nil
	}
	why, code = t.Exited()
	return why, code, nil
}

func (c claudeCLI) Allowed(id string) error {
	if guest, _, _, _, _ := c.n.guests(nil).Resolve(id, ""); guest || c.n.isDispatchReadonly(id) {
		return modelpool.RestartRefusal(guest, assistantguest.ErrAgent)
	}
	return nil
}

func (c claudeCLI) SignedIn(ctx context.Context, id, own string) error {
	prev, _ := c.n.state.Get(id)
	return c.n.claudeStartSignInRefusal(ctx, own, modelExecution{Execution: c.n.ranExecution(id, prev.LaunchRestore()).Execution})
}

func (c claudeCLI) AtRest(ctx context.Context, id, pane string) error {
	n := c.n
	if pane == "" {
		if n.switchBusy(ctx, id) != "" || n.terminalAwaitingInput(id) {
			return switchflow.ErrRestartLater
		}
		return nil
	}
	if n.terminalAwaitingInput(id) || n.agentsListRefusal(id) != nil || n.isDriving(id) {
		return switchflow.ErrRestartLater
	}
	if a, err := n.terminalEdits().RefreshAgent(ctx, id, pane); err != nil || !modelpool.ModelAtRest(a.AgentStatus) {
		return switchflow.ErrRestartLater
	}
	return nil
}

func (c claudeCLI) BoxFree(ctx context.Context, _, pane string) error {
	if err := c.n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: true}); err != nil {
		return switchflow.ErrRestartLater
	}
	return nil
}

func (c claudeCLI) BeforeKeys(ctx context.Context, id, pane string) error {
	if text, err := c.n.readPane(ctx, pane, "visible", 60); err != nil || terminalInputHeld(text) || c.n.terminalAwaitingInput(id) {
		return switchflow.ErrRestartLater
	}
	return nil
}

func (c claudeCLI) Report(id, mode, outcome, reason string) {
	c.n.reportModeRestart(id, mode, outcome, reason)
}

// reportModeRestart tells the manager what became of session id's restart in mode and why (a ModeRestartReason… code,
// #10297): kept with the session's mode changes.
func (n *Node) reportModeRestart(id, mode, outcome, reason string) {
	if n.peer == nil {
		return
	}
	_ = n.peer.Notify(proto.EventModeRestart, proto.ModeRestartEvent{SessionID: id, Mode: mode, Outcome: outcome, Reason: reason})
}

// errRestartProcessUnknown: Allow All by a restart is refused where Persona cannot tell which claude process the pick
// is for, so it could not tell when that process is gone (#10296). Coded so the hub returns 409 instead of 502.
var errRestartProcessUnknown = refusal(
	proto.CodeModesProcessUnknown,
	"Persona cannot tell which Claude Code process runs this session, so it cannot restart it in Full access; check the terminal or stop and resume the session, then try again",
	map[string]any{"delivered": "none", "retryable": true},
)

// needsModeRestart: mode can reach session id's running agent only by starting it again (Allow All for a claude whose
// process has no bypass flag).
func (n *Node) needsModeRestart(id, mode string) bool {
	if mode != proto.ModeBypass {
		return false
	}
	canBypass, _ := n.canBypassKnownIn(nil, id, nil)
	return !canBypass
}

func (n *Node) canBypassKnownIn(ctx context.Context, id string, pass *claudeRound) (canBypass, known bool) {
	if n.hooks.CanBypass(id) {
		return true, true
	}
	if hp, hs := n.hooks.Process(id); hp > 0 && processAlive(hp, hs) {
		return false, true
	}
	var proc claude.LiveProc
	if ctx != nil {
		proc = n.liveClaudeProcessInfo(ctx, id)
	} else {
		pid, start := n.agentProcessIn(id, pass)
		proc = claude.NewLiveProc(pid, start, "", 0, nil)
	}
	if proc.PID() > 0 && n.hooks != nil {
		n.hooks.Agent(id, proc.PID(), proc.Start(), time.Now())
		if n.hooks.CanBypass(id) {
			return true, true
		}
	}
	return proc.Known() && liveClaudeCanBypass(proc), proc.Known()
}

// modesAnswer is session.modes' answer once it took a pick (#10297): applied "restart" when a restart into it
// waits for the turn to end, "resume" when recorded on a stopped session for its next Resume, "now" otherwise.
func (n *Node) modesAnswer(id, mode, applied string) map[string]any {
	out := map[string]any{"ok": true}
	if applied != "" {
		out["applied"] = applied
		return out
	}
	if mode == "" {
		return out
	}
	out["applied"] = "now"
	if n.books().Switches().Restarts().Ticket(id).Mode() == mode {
		out["applied"] = "restart"
	}
	return out
}

// switchBusy says why a switch of session id waits for a later message, "" when it can go now: its agent works, waits
// for the user or still starts, or has background work that quitting it would end (backgroundWork).
func (n *Node) switchBusy(ctx context.Context, id string) string {
	_ = n.refreshHosts(ctx)
	return n.switchActivity(id)
}

func (n *Node) switchActivity(id string) string {
	a, ok := n.agent(id)
	if !ok {
		return ""
	}
	if a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked {
		return "the agent is " + a.AgentStatus
	}
	if n.switching().Starting(id) {
		return "the agent is starting"
	}
	return n.backgroundWork(id)
}

// backgroundWork says what background work session id's agent has going, "" when none: what a quit would end. A
// background task counts from its claude process's start on (its process boundary, agentexec/claude/ultracode), however long ago,
// where the session list leaves out the ones started over a day ago (backgroundTasks); a session whose process is not
// known gets that rule. A transcript whose first read has not finished counts as busy: what runs is not known yet.
func (n *Node) backgroundWork(id string) string {
	p := n.transcriptPath(id)
	fi, err := os.Stat(p)
	if err != nil {
		return "" // no transcript
	}
	m := n.meta(p, fi)
	c := 0
	if !m.bgWait {
		c = n.liveBackground(p, n.ultraSwitches().Since(id))
	}
	wf, sub := n.backgroundAgents(id, m, false)
	return modelswitch.BackgroundWorkDecision(m.bgWait, c, wf, sub, m.loop != nil)
}

// backgroundAgents says whether session id has a workflow running, and a subagent (background: one in the background).
func (n *Node) backgroundAgents(id string, m quickMeta, background bool) (workflow, sub bool) {
	s := proto.Session{SessionID: id}
	n.setBackground(&s, m)
	workflow = slices.ContainsFunc(s.Workflows, func(w proto.Workflow) bool { return w.Running })
	return workflow, slices.ContainsFunc(n.subagentsInPass(id, nil), func(a proto.Subagent) bool { return a.Running && (a.Background || !background) })
}

// turnOver: session id's Claude Code in a pane is at rest as far as the node knows (its turn ended: not working, not
// waiting on the user, not starting or moving to another launcher). From what the node holds, without asking the host.
func (n *Node) turnOver(id string) bool {
	a, ok := n.agent(id)
	return modelswitch.TurnOver(a.Agent, ok, a.AgentStatus, n.switching().UnderWay(id))
}

// backgroundRuns: session id is known to have background work running: a background command, a workflow or a
// background subagent. False while that is not known (the transcript's background work still being read): a Stop on a
// session at rest is then answered as it always was.
func (n *Node) backgroundRuns(id string) bool {
	p := n.transcriptPath(id)
	fi, err := os.Stat(p)
	if err != nil {
		return false
	}
	m := n.meta(p, fi)
	_, _, _, pending := n.backgroundTasks(p)
	if m.bgWait || pending {
		return false
	}
	wf, sub := n.backgroundAgents(id, m, true)
	return modelswitch.BackgroundRunsDecision(m.bgWait, pending, n.liveBackground(p, n.ultraSwitches().Since(id)), wf, sub)
}

// liveBackground counts the background commands and monitors path's transcript has going (its last scan, brought up
// to date): those started since its process did (since), or within a day when that is not known; a Monitor past its
// expiry has stopped. Background subagents and workflows are counted elsewhere (backgroundWork).
func (n *Node) liveBackground(path string, since time.Time) int {
	_, _, _, pending := n.backgroundTasks(path)
	n.mu.Lock()
	sc := n.transcriptMetaCache.Scans().Value(path)
	n.mu.Unlock()
	if sc == nil {
		return modelswitch.CountLiveBackground(nil, pending, since, time.Now())
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return modelswitch.CountLiveBackground(sc.meta.Background, pending || sc.pending, since, time.Now())
}

// Which claude process runs a session.

// listUserProcessArgv is the machine-wide process argv scan used when locating an unmapped live Claude process;
// tests override it to avoid scanning the host's live process table.
var listUserProcessArgv = userProcessArgv

// paneForegroundProcesser is an optional host capability (herdr) that returns raw foreground process entries
// including full argv and how the host's Linux PID namespace relates to this node's.
type paneForegroundProcesser interface {
	PaneForegroundProcesses(ctx context.Context, pane host.PaneRef) ([]herdr.Process, classic.PIDNSState, string, error)
}

// liveClaudeCanBypass says that the claude process p was started with a bypass flag.
func liveClaudeCanBypass(p claude.LiveProc) bool {
	return p.PID() > 0 && claudeCanBypass(p.PID()) || modelpool.ArgsCanBypass(p.Argv())
}

func (n *Node) agentProcessIn(id string, pass *claudeRound) (pid int, start string) {
	if pid, start := n.hooks.Process(id); pid > 0 && processAlive(pid, start) {
		return pid, start
	}
	if c, ok := n.liveClaudeByIDIn(id, pass); ok {
		return c.pid, claudeFileStart(c.ProcStart)
	}
	if r, ok := n.claudeDirsOwner().SessionRun(id); ok && r.RunPID() > 0 && processAlive(r.RunPID(), r.RunStart()) {
		return r.RunPID(), r.RunStart()
	}
	n.mu.Lock()
	a, ok := n.panes.View().AgentOK(id)
	var cached int
	if ok && a.PaneID != "" {
		cached = n.panePIDs[a.PaneID].pid
	}
	n.mu.Unlock()
	if cached > 0 && n.claudePIDMatchesSession(cached, id) {
		return cached, procStartMark(cached)
	}
	return 0, ""
}

var listProcessTable = listProcs

func (n *Node) paneForegroundProcesses(ctx context.Context, pane string) ([]herdr.Process, classic.PIDNSState, string, error) {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return nil, classic.PIDNSUnknown, "", err
	}
	fp, ok := h.(paneForegroundProcesser)
	if !ok {
		return nil, classic.PIDNSUnknown, "", host.ErrUnsupported
	}
	return fp.PaneForegroundProcesses(ctx, ref)
}

// paneFromMetadata looks up a pane belonging to session id across cached terminal layouts, pane bindings,
// and persisted state when the live rows has not mapped it yet.
func (n *Node) paneFromMetadata(id string) string {
	if !validID(id) {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	for _, layout := range v.Layouts() {
		for p := range layout.Panes() {
			if p.PaneID != "" && (p.SessionID() == id || p.Tokens[personaTabToken] == id || v.Session(p.PaneID) == id) {
				return p.PaneID
			}
		}
	}
	for pane, sid := range v.All() {
		if sid == id && pane != "" {
			return pane
		}
	}
	if n.state != nil {
		if st, ok := n.state.Get(id); ok && st.Pane() != "" {
			for _, layout := range v.Layouts() {
				for p := range layout.Panes() {
					if p.PaneID == st.Pane() {
						return st.Pane()
					}
				}
			}
		}
	}
	return ""
}

// liveClaudeProcessInfo is agentProcessIn, falling back to the terminal host's live foreground processes,
// Linux PID-namespace translation (NSpid), pane metadata/descendants, and machine-wide session-ID scan
// (--session-id / --resume / open transcript fd) when hooks and session files do not identify the running
// claude process yet.
func (n *Node) liveClaudeProcessInfo(ctx context.Context, id string) claude.LiveProc {
	if pid, start := n.agentProcessIn(id, nil); pid > 0 {
		return claude.NewLiveProc(pid, start, "", 0, nil)
	}
	if ctx == nil {
		return claude.LiveProc{}
	}
	pane, paneLive := "", false
	if a, ok := n.agent(id); ok && a.PaneID != "" {
		pane, paneLive = a.PaneID, true
	} else if pane = n.paneFromMetadata(id); pane == "" {
		if p, err := n.paneFor(ctx, id); err == nil {
			pane = p
		}
	}
	if pane == "" {
		return n.findLiveClaudeBySessionID(id, "", "")
	}
	transcriptPath := n.transcriptPath(id)
	var hostPIDs []int
	rawByHost := map[int]herdr.Process{}
	var raw herdr.Process // the pane's claude as the terminal host names it, exact when its own argv names id
	var exact bool
	raws, state, ns, err := n.paneForegroundProcesses(ctx, pane)
	if err != nil {
		state, ns = classic.PIDNSUnknown, ""
		hostPIDs, _ = n.paneProcesses(ctx, pane)
	}
	for _, rp := range raws {
		if rp.PID <= 0 || err != nil {
			continue
		}
		if argID, ok := claude.RawSession(rp, validID); ok && (argID == "" || argID == id) {
			// Only inspect host sessions/<pid>.json when herdr is confirmed in this node's PID namespace.
			var c claudeProc
			verified := false
			if state == classic.PIDNSSame {
				c, verified = n.liveClaudeForPID(rp.PID)
			}
			if named := argID == id && !exact; (!verified || c.SessionID == id) && (named || raw.PID == 0) {
				raw, exact = rp, exact || named
			}
		}
		// In an unknown PID namespace (for example a sibling container) herdr's PID is never looked up in this
		// machine's process table as if it were a host PID.
		pid := 0
		if state == classic.PIDNSForeign {
			pid = translateNSPID(rp.PID, ns)
		} else if state == classic.PIDNSSame && processAlive(rp.PID, "") {
			pid = rp.PID
		}
		if pid > 0 {
			hostPIDs = append(hostPIDs, pid)
			rawByHost[pid] = rp
		}
	}
	if len(hostPIDs) > 0 {
		if table, err := listProcessTable(ctx); err == nil {
			parents := make(map[int]int, len(table))
			for pid, p := range table {
				parents[pid] = p.ppid
			}
			hostPIDs = append(hostPIDs, claude.Descendants(parents, hostPIDs)...)
		}
	}
	found := func(pid int, argv []string) claude.LiveProc {
		return claude.NewLiveProc(pid, procStartMark(pid), pane, rawByHost[pid].PID, argv)
	}
	// Pass 1: exact session match (verified sessions/<pid>.json, --session-id/--resume argv, or open transcript fd).
	for _, pid := range hostPIDs {
		if pid <= 0 || !processAlive(pid, "") {
			continue
		}
		if c, ok := n.liveClaudeForPID(pid); ok {
			if c.SessionID == id {
				return found(pid, rawByHost[pid].Argv)
			}
			continue
		}
		argv, err := processArgv(pid)
		if err != nil {
			continue
		}
		if argID, ok := claude.ArgvSession(argv, validID); ok && (argID == id || argID == "" && transcriptPath != "" && hostproc.HasOpenFile(pid, transcriptPath)) {
			return found(pid, argv)
		}
	}
	// Pass 2: live Claude running in this session's pane without contradicting session id.
	for _, pid := range hostPIDs {
		if n.claudePIDMatchesSession(pid, id) {
			return found(pid, rawByHost[pid].Argv)
		}
	}
	// Pass 3: machine-wide live Claude scan matching session id by verified sessions/<pid>.json, --session-id/--resume, or open transcript fd.
	if p := n.findLiveClaudeBySessionID(id, pane, ns); p.Known() {
		return p
	}
	// Pass 4: host-invisible foreign PID namespace fallback when herdr itself confirmed a live Claude process in the pane.
	// When the PID namespace is unknown, require herdr's own argv to name id so an unverified process is never adopted.
	if raw.PID > 0 && state != classic.PIDNSSame && (exact || paneLive && state == classic.PIDNSForeign) {
		return claude.NewLiveProc(0, "", pane, raw.PID, raw.Argv)
	}
	return claude.LiveProc{}
}

// findLiveClaudeBySessionID scans this user's live processes for a Claude Code process matching session id
// via start-time-verified sessions/<pid>.json (including container inner NSpid via liveClaudeForPID),
// --session-id / --resume argv, or an open transcript fd.
func (n *Node) findLiveClaudeBySessionID(id, wantPane, wantNS string) claude.LiveProc {
	if !validID(id) {
		return claude.LiveProc{}
	}
	procs, _, ok := listUserProcessArgv(true)
	if !ok {
		return claude.LiveProc{}
	}
	transcriptPath := n.transcriptPath(id)
	var matches []claude.LiveCandidate
	for pid, argv := range procs {
		argID, ok := claude.ArgvSession(argv, validID)
		if pid <= 0 || !ok || !processAlive(pid, "") {
			continue
		}
		if c, verified := n.liveClaudeForPID(pid); verified {
			if c.SessionID == id && c.Kind != "bg" {
				matches = append(matches, claude.NewLiveCandidate(pid, argv, 0))
			}
			continue // start-time-verified sessions/<pid>.json is authoritative (e.g. after /clear)
		}
		if argID == id {
			matches = append(matches, claude.NewLiveCandidate(pid, argv, 1))
		} else if argID == "" && transcriptPath != "" && hostproc.HasOpenFile(pid, transcriptPath) {
			matches = append(matches, claude.NewLiveCandidate(pid, argv, 2))
		}
	}
	best, ok := claude.PickLiveCandidate(matches, wantPane, wantNS, n.panesOfPID, hostproc.ProcPIDNSOf)
	if !ok {
		return claude.LiveProc{}
	}
	return best.Proc(procStartMark(best.PID()), claude.NamedPane(n.panesOfPID(best.PID()), wantPane))
}

// claudePIDMatchesSession reports whether pid is a live Claude Code process that does not belong to another session.
func (n *Node) claudePIDMatchesSession(pid int, id string) bool {
	if pid <= 0 || !processAlive(pid, "") {
		return false
	}
	if c, verified := n.liveClaudeForPID(pid); verified {
		return c.SessionID == id
	}
	argv, err := processArgv(pid)
	argID, ok := claude.ArgvSession(argv, validID)
	return err == nil && ok && (argID == "" || argID == id)
}

// paneProcessStopped reports whether session id's recorded terminal pane no longer hosts a live Claude Code
// process (for example a stale herdr pane left in status "unknown" after Claude exited back to its shell,
// or a pane the host reports gone/finished). Live panes in idle/working/blocked/done states return false so
// modes_process_unknown and modes_no_composer still apply to unmapped live processes.
func (n *Node) paneProcessStopped(ctx context.Context, id, pane string) bool {
	if pane == "" {
		return true
	}
	a, live := n.agent(id)
	if live && !slices.Contains([]string{proto.StatusUnknown, proto.StatusOffline, proto.StatusInterrupted}, a.AgentStatus) {
		return false
	}
	if n.liveClaudeProcessInfo(ctx, id).Known() {
		return false
	}
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return true
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return false
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil {
		return paneGone(err)
	}
	if len(names) == 0 || !allShells(names) {
		return false
	}
	if !live {
		return true
	}
	text, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil {
		return paneGone(err)
	}
	return !modelpool.TuiComposerVisible(text) && screen.ParseDialog(text) == nil && !screen.Choosing(text)
}
