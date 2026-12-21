package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	herdr "github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	classicherdr "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Herdr resume_argv reporting: herdr restarts panes with its bare built-in command,
// dropping Persona's launcher credentials/settings/MCP/hooks. The command
// construction, quoting, version gate and report state machine live in
// agentexec/termhost/herdr; this file keeps the historical node names as aliases
// and thin Node-bound delegates.

// resumeSource is the reporter Persona sends resume_argv as (a custom source: herdr's own integration keeps its own).
const resumeSource = herdr.ResumeSource

// agentLaunch is what an agent in a pane was started with; the core exports the
// shape (Launch) with unexported fields. The alias keeps launch maps/call sites unchanged.
type agentLaunch = herdr.Launch

type claudeLaunch = agentLaunch

// claudeCommandLine starts Claude for spec with args; the body is herdr.ClaudeCommandLine.
func (n *Node) claudeCommandLine(spec claudeLaunch, args string, q func(string) string) string {
	return herdr.ClaudeCommandLine(resumeBuildDeps{n: n}, spec, args, q)
}

func withDispatchReadonlyEnv(cmd string, readonly bool) string {
	if readonly {
		return localEnvironment(nodeclient.DispatchReadonlyEnv, "1", cmd)
	}
	return cmd
}

// dquote quotes s for a POSIX shell without apostrophes (herdr refuses them); body in herdr/resume_core.go.
var dquote = herdr.Dquote

// claudeResumeArgv builds Claude's resume_argv (--resume id, model/version and
// shell-sayability gates). It resumes in spec.Mode so a restart does not drop
// bypassPermissions back to the profile default (#18250).
func (n *Node) claudeResumeArgv(spec claudeLaunch, id string) (argv []string, ok bool) {
	return herdr.ClaudeResumeArgv(resumeBuildDeps{n: n}, spec, id)
}

// resumeArgv builds the eval "<command>" or Windows PowerShell/Git Bash handoff; body in herdr.ResumeArgv.
func (n *Node) resumeArgv(command func(q func(string) string) string) (argv []string, ok bool) {
	return herdr.ResumeArgv(resumeBuildDeps{n: n}, command)
}

// windowsRestoreShells selects only PowerShell 7 for Windows restore scripts;
// a config naming a legacy shell cannot register a POSIX eval fallback.
func windowsRestoreShells(home string) []string {
	return windowsPaneShellDecision(true, "", nil, classicherdr.TerminalDefaultShell(home))
}

// powerShellResumeArgv registers a retained private script with a short Herdr-safe
// invocation; the writer is in herdr/resume_core.go, resolver wired below.
var (
	powerShellResumeArgv   = herdr.PowerShellResumeArgv
	powerShellResumeArgvIn = herdr.PowerShellResumeArgvIn
)

// maxResumeArgv is herdr's resume_argv total-length limit (agent_resume.rs, v0.9.5).
const maxResumeArgv = herdr.MaxResumeArgv

// resumeArgvMinHerdr is the first herdr keeping a reported resume_argv; an older
// server drops the field and restarts with bare `claude --resume <id>` (#11792).
var resumeArgvMinHerdr = herdr.ResumeArgvMinHerdr

// herdrDropsResume reports whether a named server version is older than the gate; parser/gate in the core.
var herdrDropsResume = herdr.DropsResume

// resumeSayable reports whether herdr takes cmd as eval's argument; rule in herdr/resume_core.go.
var resumeSayable = herdr.Sayable

// Keep alias credentials out of herdr's persisted command: a restore re-reads the launcher words via the same resolver
// as a file-based start.
func (n *Node) herdrCodexLauncher(name string, q func(string) string) string {
	launcherCache.Lock()
	words := launcherCache.codex[name]
	launcherCache.Unlock()
	if len(words) == 0 {
		if _, managed := n.managedLauncher(name); managed {
			return q(n.bin) + " launch " + q(name)
		}
		if name == "codex" {
			return "codex" // codex-start resolves the stock CLI even before discovery
		}
	}
	if name == "codex" && len(words) == 1 && (words[0] == "codex" || filepath.IsAbs(words[0])) {
		return q(words[0])
	}
	// Rediscover custom launcher words in the marked shell on restore.
	return "--launcher " + q(name)
}

func herdrCodexRestore(args []string) (codexStartFile, error) {
	if len(args) >= 2 && args[0] == "--launcher" {
		name := args[1]
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		env := append(codexPaneEnv(&herdrHost{}), codexStartMarker)
		out, err := scanLaunchers(ctx, env...)
		if err != nil {
			return codexStartFile{}, err
		}
		_, launchers, _, _ := mergeLaunchers(string(out))
		words := launchers[name]
		if len(words) == 0 {
			if name != "codex" {
				return codexStartFile{}, fmt.Errorf("%s Codex launcher %q not found", codexStartError, name)
			}
			words = []string{"codex"} // a function or PATH entry only the marked shell sees
		}
		args = append(words, args[2:]...)
	}
	return codexStartFile{Argv: args, Agent: herdrAgentName("codex")}, nil
}

// agentResumeArgv builds the resume_argv for any Persona-started agent; the per-agent command rules live in
// herdr.AgentResumeArgv.
func (n *Node) agentResumeArgv(spec agentLaunch, id string) (argv []string, ok bool) {
	return herdr.AgentResumeArgv(resumeBuildDeps{n: n}, spec, id)
}

// resumeHerdrAgent returns HERDR_AGENT for a shell that takes VAR=val cmd; Windows and PowerShell panes emit none.
func resumeHerdrAgent(kind string) string {
	if !takesAssign(herdrPaneShell()) {
		return ""
	}
	return herdrAgentName(kind)
}

// holdResume reports the pane's resume command and remembers its Claude launch; non-herdr hosts are a no-op.
func (n *Node) holdResume(ctx context.Context, launch host.Launcher, pane, id string, spec claudeLaunch) {
	h, ok := launch.(*herdrHost)
	if !ok || h.Client() == nil {
		return
	}
	herdr.HoldResume(resumeBuildDeps{n: n}, ctx, h, pane, id, spec)
}

// reportResume runs the per-pane turn-taking report/arbitration core.
func (n *Node) reportResume(ctx context.Context, h *herdrHost, pane string, spec claudeLaunch) {
	herdr.ReportResume(resumeBuildDeps{n: n}, ctx, h, pane, spec)
}

// resumeOnSessionStart follows a Persona-started Claude to its new session; the move and background report are core.
func (n *Node) resumeOnSessionStart(pane, id string) {
	herdr.ResumeOnSessionStart(resumeBuildDeps{n: n}, pane, id, validID)
}

// reportCursorResumeMove updates Cursor's resume command and Persona tab marker after a native-conversation move.
func (n *Node) reportCursorResumeMove(pane, prevID, id string, spec agentLaunch) {
	herdr.ReportCursorResumeMove(resumeBuildDeps{n: n}, pane, prevID, id, spec, cursor.EIsCursorSessionID)
}

// backfillResume reports resume commands for Persona agents found running in herdr that lack one; planning is core.
func (n *Node) backfillResume(agents []host.Agent) {
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || h.Client() == nil {
		return
	}
	herdr.Backfill(resumeBuildDeps{n: n}, agents, h, cursor.EIsCursorSessionID)
}

// agyBackfillMode is the historical node name for the pure mode decider.
func agyBackfillMode(kind, mode string) string { return herdr.AgyBackfillMode(kind, mode) }

// backfillMode wraps the core mode decider with the sessionState shape; the
// node-owned read-only/explicit rule is injected from secgate.
func backfillMode(kind string, st sessionState) string {
	return herdr.BackfillMode(kind, st.AppMode, st.AppModeExplicit, st.DispatchReadonly, validModes(st.AppMode, "") == nil, secgate.BackfillClaudeMode)
}

// backfillPlanThen wraps the core plan-then decider with the sessionState shape.
func backfillPlanThen(kind string, st sessionState) string {
	return herdr.BackfillPlanThen(kind, st.PlanThen, st.DispatchReadonly)
}

// followClaudeResumeMode is the Node binding for the core launch-map arbitration/report.
func (n *Node) followClaudeResumeMode(id, mode string, pick bool) {
	herdr.FollowClaudeResumeMode(resumeBuildDeps{n: n}, id, mode, pick)
}

// noteAgyConversationMode is the Node binding for the core companion-state move.
func (n *Node) noteAgyConversationMode(paneSessionID, conversation, mode string) {
	herdr.NoteAgyConversationMode(resumeBuildDeps{n: n}, paneSessionID, conversation, mode)
}

// resumeLocks is the per-pane report turn-taker; the body lives in the
// execution-domain core (termhost/herdr/resume_core.go).
type resumeLocks = herdr.ResumeLocks

// resumeBuildDeps adapts the Node's resume command construction and report
// orchestration capabilities to the execution-domain herdr.BuildDeps /
// herdr.ResumeDeps / Backfill / Follow / Recovery / Start ports. Package-level
// shell vars that tests swap (herdrPaneShell, herdrRestoreShells) are read
// through methods so a test reassignment is seen at call time.
type resumeBuildDeps struct{ n *Node }

var (
	_ herdr.BuildDeps    = resumeBuildDeps{}
	_ herdr.ResumeDeps   = resumeBuildDeps{}
	_ herdr.BackfillDeps = resumeBuildDeps{}
	_ herdr.FollowDeps   = resumeBuildDeps{}
	_ herdr.RecoveryDeps = resumeBuildDeps{}
	_ herdr.StartDeps    = resumeBuildDeps{}
)

func (d resumeBuildDeps) Logf(format string, args ...any) { d.n.logf(format, args...) }

func (d resumeBuildDeps) Bin() string  { return d.n.bin }
func (d resumeBuildDeps) Home() string { return d.n.home }
func (d resumeBuildDeps) Dir() string  { return d.n.dir }

func (d resumeBuildDeps) PSQuote(s string) string { return powerShellQuote(s) }

func (d resumeBuildDeps) LauncherQ(name string, q func(string) string) string {
	return d.n.launcherCommandQ(name, q)
}
func (d resumeBuildDeps) LauncherIn(name, dir string, q func(string) string) string {
	return d.n.launcherCommandIn(name, dir, q)
}
func (d resumeBuildDeps) CommandInProfile(cmd, dir string, q func(string) string) string {
	return commandInProfile(cmd, dir, q)
}

func (d resumeBuildDeps) PluginDir() string     { return d.n.pluginDir() }
func (d resumeBuildDeps) WriteMCPConfig() error { return d.n.writeAgentMCPConfig() }
func (d resumeBuildDeps) MCPConfigPath() string { return d.n.agentMCPConfig() }
func (d resumeBuildDeps) AllowedTools(plugin string) string {
	return d.n.agentAllowedToolsWith(plugin)
}
func (d resumeBuildDeps) ReadonlyHooksPlugin() string { return d.n.readonlyHooksPlugin() }
func (d resumeBuildDeps) MCPSuffix(spec herdr.Launch, q func(string) string) string {
	return d.n.agentMCPCommandSuffix(spec, q)
}
func (d resumeBuildDeps) LocalEnvironment(name, value, command string) string {
	return localEnvironment(name, value, command)
}
func (d resumeBuildDeps) AgentCommand(cmd string, q func(string) string, shells ...string) string {
	return d.n.agentCommand(cmd, q, shells...)
}
func (d resumeBuildDeps) AgentStartCommand(cmd string, q func(string) string, shells ...string) string {
	return d.n.agentStartCommand(cmd, q, shells...)
}
func (d resumeBuildDeps) RestoreShells(home string) []string { return herdrRestoreShells(home) }
func (d resumeBuildDeps) PaneShell() string                  { return herdrPaneShell() }
func (d resumeBuildDeps) PSPane(shells ...string) bool       { return powerShellPane(shells...) }

func (d resumeBuildDeps) ValidModes(mode, effort string) error { return validModes(mode, effort) }
func (d resumeBuildDeps) ModeFlags(mode, effort string) string { return modeFlags(mode, effort) }
func (d resumeBuildDeps) PlanThenFlags(mode, then string) string {
	return planThenFlags(mode, then)
}
func (d resumeBuildDeps) OmpKnownFile(id string) string { return d.n.ompKnownFile(id) }
func (d resumeBuildDeps) LocalInvocation(program string, q func(string) string) string {
	return localInvocation(program, q)
}
func (d resumeBuildDeps) CodexLauncher(name string, q func(string) string) string {
	return d.n.herdrCodexLauncher(name, q)
}
func (d resumeBuildDeps) CodexTaskFlags(text string, q func(string) string) string {
	return codexTaskFlags(text, q)
}
func (d resumeBuildDeps) WorkAgent(kind string) (string, string, bool) {
	return workAgent(kind)
}
func (d resumeBuildDeps) WorkAgentCommand(launcher, program, model, effort, mode string) string {
	return workAgentCommand(launcher, program, model, effort, mode)
}
func (d resumeBuildDeps) WorkAgentResume(kind, cmd, id string) string {
	return workAgentResume(kind, cmd, id)
}
func (d resumeBuildDeps) AgyPaneLauncherQ(launcher string, q func(string) string) string {
	return d.n.agyPaneLauncherQ(launcher, q)
}
func (d resumeBuildDeps) AgyRuntimeModelEffort(launcher, model, effort string) (string, string) {
	return d.n.agyRuntimeModelEffort(launcher, model, effort)
}
func (d resumeBuildDeps) HerdrAgentName(kind string) string { return herdrAgentName(kind) }
func (d resumeBuildDeps) WithHerdrAgent(agent, cmd string) string {
	return withHerdrAgent(agent, cmd)
}
func (d resumeBuildDeps) TakesAssign(shells ...string) bool { return takesAssign(shells...) }

func (d resumeBuildDeps) RuntimeIDMatch(id string) bool { return runtimeIDRe.MatchString(id) }

// --- ResumeDeps: shared node state and host seams -------------------------

func (d resumeBuildDeps) LockNode()   { d.n.mu.Lock() }
func (d resumeBuildDeps) UnlockNode() { d.n.mu.Unlock() }

func (d resumeBuildDeps) Launches() map[string]herdr.Launch { return d.n.launches }

func (d resumeBuildDeps) EnsureLaunches() {
	if d.n.launches == nil {
		d.n.launches = map[string]claudeLaunch{}
	}
}

func (d resumeBuildDeps) ResumeLock(pane string) func() { return d.n.resumes.Lock(pane) }

func (d resumeBuildDeps) AgyConversation(id, pane string) string {
	return d.n.agyConversation(id, pane)
}
func (d resumeBuildDeps) NoteAgyConversationMode(id, conversation, mode string) {
	d.n.noteAgyConversationMode(id, conversation, mode)
}
func (d resumeBuildDeps) EnsureAgyHooksForLaunch() { d.n.ensureAgyHooksForLaunch() }

func (d resumeBuildDeps) HookConfigured() bool { return launchhook.Configured(nil) }
func (d resumeBuildDeps) HookEnvVar() string   { return launchhook.EnvVar }
func (d resumeBuildDeps) RefuseBareResumeArgv() []string {
	return launchhook.RefuseBareResumeArgv()
}
func (d resumeBuildDeps) IsManagedLauncher(name string) bool {
	_, ok := d.n.managedLauncher(name)
	return ok
}

func (d resumeBuildDeps) WaitAdd(delta int) { d.n.resumeWait.Add(delta) }
func (d resumeBuildDeps) WaitDone()         { d.n.resumeWait.Done() }

func (d resumeBuildDeps) HerdrPaneReporter(pane string) (herdr.ResumeReporter, bool) {
	h, ok := d.n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || h.Client() == nil || host.ParsePane(pane).Kind != host.Herdr {
		return nil, false
	}
	return h, true
}

func (d resumeBuildDeps) UpdatePersonaTabMove(ctx context.Context, r herdr.ResumeReporter, pane, prevID, newID string) {
	d.n.updatePersonaTabOnSessionMove(ctx, r.(*herdrHost), pane, prevID, newID)
}

// DroppedResumeSeen / MarkDroppedResume operate on n.droppedResume; the H
// caller holds LockNode, matching the original warnDroppedResume critical
// section.
func (d resumeBuildDeps) DroppedResumeSeen(server string) bool {
	return d.n.droppedResume[server]
}
func (d resumeBuildDeps) MarkDroppedResume(server string) {
	if d.n.droppedResume == nil {
		d.n.droppedResume = map[string]bool{}
	}
	d.n.droppedResume[server] = true
}

// --- BackfillDeps / FollowDeps: state, layout and settings seams ----------

func (d resumeBuildDeps) StateView(id string) (herdr.BackfillState, bool) {
	if d.n.state == nil {
		return herdr.BackfillState{}, false
	}
	st, ok := d.n.state.get(id)
	if !ok {
		return herdr.BackfillState{}, false
	}
	return herdr.BackfillState{
		PersonaTab: st.PersonaTab, Pane: st.Pane, Launcher: st.Launcher, Model: st.Model,
		ModelEffort: st.ModelEffort, AppMode: st.AppMode, AppModeExplicit: st.AppModeExplicit,
		DispatchReadonly: st.DispatchReadonly, PlanThen: st.PlanThen, ConfigDir: st.ConfigDir,
		Cwd: st.Cwd, TaskInstructionFile: st.TaskInstructionFile, TaskInstructions: st.TaskInstructions,
		TaskInstructionChannel: st.TaskInstructionChannel, MCPPolicy: st.MCPPolicy, StartedAt: st.StartedAt,
	}, true
}

func (d resumeBuildDeps) PaneSession(pane string) string { return d.n.panes[pane] }

func (d resumeBuildDeps) LayoutTabTokens() map[string]string {
	out := map[string]string{}
	for _, p := range d.n.layouts[host.Herdr].panes {
		if tok := p.Tokens[personaTabToken]; tok != "" {
			out[p.PaneID] = tok
		}
	}
	return out
}

func (d resumeBuildDeps) TabMark(pane string) (string, bool) {
	m, ok := d.n.herdrTabMarks[pane]
	return m.id, ok
}

func (d resumeBuildDeps) OtherSession(a host.Agent) string { return otherSession(a) }
func (d resumeBuildDeps) LauncherAgentType(name string) string {
	return launcherAgentType(name)
}

func (d resumeBuildDeps) ClaudeStartSettings(ctx context.Context, launcher, kind, cwd string, profile ...string) (string, string) {
	return d.n.claudeStartSettings(ctx, launcher, kind, cwd, profile...)
}
func (d resumeBuildDeps) ClaudePowerShellStartSettings(ctx context.Context, launcher, cwd, settings string) (string, error) {
	return d.n.claudePowerShellStartSettings(ctx, launcher, cwd, settings)
}
func (d resumeBuildDeps) ClaudeModelArg(launcher, model string) string {
	return d.n.claudeModelArg(launcher, model)
}
func (d resumeBuildDeps) ClaudeLoadsPlugins(ctx context.Context) bool {
	return d.n.claudeLoadsPlugins(ctx)
}
func (d resumeBuildDeps) LiveRepliesPlugin(hooks string) string { return d.n.liveRepliesPlugin(hooks) }
func (d resumeBuildDeps) ApplySpaceClaudeLaunch(ctx context.Context, launcher, cwd, settings string, dirs []string) (string, []string, error) {
	return d.n.applySpaceClaudeLaunch(ctx, launcher, cwd, settings, dirs)
}
func (d resumeBuildDeps) ClaudeReadonlyStartSettings(settings string) (string, error) {
	return d.n.claudeReadonlyStartSettings(settings)
}
func (d resumeBuildDeps) RestorePersonaTab(ctx context.Context, h herdr.ResumeReporter, pane, id string) {
	d.n.restorePersonaTab(ctx, h.(*herdrHost), pane, id)
}

func (d resumeBuildDeps) IsDispatchReadonly(id string) bool { return d.n.isDispatchReadonly(id) }

// Mode rules live in node/secgate; the core calls them through these ports so it never imports node.
func (d resumeBuildDeps) ClaudeStartMode(mode string, readonly bool) string {
	return secgate.ClaudeStartMode(mode, readonly)
}
func (d resumeBuildDeps) StoredClaudeMode(mode string, readonly bool) string {
	return secgate.StoredClaudeMode(mode, readonly)
}
func (d resumeBuildDeps) BackfillClaudeMode(appMode string, explicit, readonly, valid bool) string {
	return secgate.BackfillClaudeMode(appMode, explicit, readonly, valid)
}

func (d resumeBuildDeps) UpdateClaudeStoredMode(id, storedMode string) {
	if d.n.state == nil {
		return
	}
	d.n.state.update(id, func(st *sessionState) bool {
		if st.Launcher == "" {
			return false
		}
		changed := preserveOrClearPlanThen(st, "", storedMode)
		if st.AppMode != storedMode || !st.AppModeExplicit {
			st.AppMode, st.AppModeExplicit, changed = storedMode, true, true
		}
		return changed
	})
}

func (d resumeBuildDeps) PutAgyCompanion(convID string, st herdr.BackfillState, mode string) {
	if d.n.state == nil {
		return
	}
	d.n.state.put(convID, sessionState{
		Launcher: st.Launcher, Cwd: st.Cwd, Model: st.Model, ModelEffort: st.ModelEffort,
		AppMode: mode, StartedAt: st.StartedAt,
	})
}

// --- RecoveryDeps: pane_not_found recycle seams ---------------------------

func (d resumeBuildDeps) StrictRefresh(ctx context.Context, h herdr.RecoveryHost) error {
	return d.n.refreshHostForPaneStrict(ctx, h.(*herdrHost), "")
}

func (d resumeBuildDeps) StartServer(ctx context.Context, h herdr.RecoveryHost, why string) error {
	return d.n.startHerdr(ctx, h.(*herdrHost), why)
}

func (d resumeBuildDeps) Alive(ctx context.Context, sock string) bool { return herdrAlive(ctx, sock) }

// --- StartDeps: classic server start seams -------------------------------

func (d resumeBuildDeps) Probe(ctx context.Context, sock string) (bool, bool) {
	return herdrProbe(ctx, sock)
}
func (d resumeBuildDeps) MkdirAll(dir string) error          { return os.MkdirAll(dir, 0o700) }
func (d resumeBuildDeps) LockDir(dir string) (func(), error) { return lockHerdrDir(dir) }
func (d resumeBuildDeps) FindBinary(ctx context.Context, bin string) string {
	return findHerdr(ctx, bin)
}
func (d resumeBuildDeps) Launch(ctx context.Context, bin, sock string) (<-chan error, error) {
	return launchHerdr(ctx, bin, sock)
}
func (d resumeBuildDeps) WaitReady(ctx context.Context, sock string, exited <-chan error) error {
	return waitHerdr(ctx, sock, exited)
}
func (d resumeBuildDeps) SessionNote(session string) string { return sessionNote(session) }
