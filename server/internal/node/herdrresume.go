package node

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"runtime"
	"time"

	classicherdr "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	herdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// Herdr resume_argv reporting: herdr restarts panes with its bare built-in command,
// dropping Persona's launcher credentials/settings/MCP/hooks. The command
// text, quoting, version gate, launch records and backfill claims are
// agentexec/termhost/herdr's (LaunchBook); this file resolves launchers and
// settings and drives a report or a backfill step by step.

// agentLaunch is what an agent in a pane was started with; the core exports the
// shape (Launch) with unexported fields. The alias keeps launch maps/call sites unchanged.
type agentLaunch = herdr.Launch

type claudeLaunch = agentLaunch

// dquote quotes s for a POSIX shell without apostrophes (herdr refuses them); body in herdr/resume_core.go.
var dquote = herdr.Dquote

// claudeCommandLine is the command that starts Claude for spec with args (--session-id / --resume …, mode flags),
// quoting with q.
func (n *Node) claudeCommandLine(spec claudeLaunch, args string, q func(string) string) string {
	launcher := ""
	if runtime.GOOS == "windows" {
		q = powerShellQuote
	}
	switch {
	case spec.Managed:
		launcher = q(n.bin) + " launch " + spec.Launcher
		if runtime.GOOS == "windows" {
			launcher = "& " + q(n.bin) + " launch " + q(spec.Launcher)
		}
		if spec.ConfigDir != "" {
			launcher = nodeassistant.CommandInProfile(launcher, spec.ConfigDir, q)
		}
	case spec.ConfigDir != "":
		launcher = n.profiles().LauncherCommand(spec.Launcher, spec.ConfigDir, q)
	default:
		launcher = n.launcherCommandQ(spec.Launcher, q)
	}
	skills, readonlyHooks := "", ""
	if spec.Plugins && !spec.Visitor {
		skills = n.pluginDir() // read once: the tools and --plugin-dir name the same version
	}
	// Refresh the shared mcp.json from the same snapshot the allowedTools list reads, so a resumed Agent registers
	// exactly the namespace set it is permitted. Best effort; the start boundary writes it authoritatively.
	if err := n.writeAgentMCPConfig(); err != nil {
		n.logf("write agent mcp config for claude command: %v", err)
	}
	line := herdr.NewClaudeLine(launcher, args)
	if spec.Visitor {
		line = line.WithMCP(n.agentMCPConfig(), n.assistantTools(), "")
	} else {
		recorded, _ := n.state.Get(spec.ID)
		exposure := mcpcatalog.NewAgentExposure(n.dir, n.home, n.logf)
		line = line.WithMCP(n.agentMCPConfig(), n.agentAllowedToolsWith(skills), exposure.ClaudeFlags(spec.ID, spec.MCPPolicy, spec.Cwd, spec.ConfigDir, recorded, q))
	}
	if spec.Hooks != "" && spec.DispatchReadonly {
		readonlyHooks = n.readonlyHooksPlugin(spec.Hooks)
	}
	return line.WithPlugins(skills, readonlyHooks).Command(spec, q)
}

// claudeResumeArgv builds Claude's resume_argv (--resume id). It resumes in spec.Mode so a restart does not drop
// bypassPermissions back to the profile default (#18250).
func (n *Node) claudeResumeArgv(spec claudeLaunch, id string) (argv []string, ok bool) {
	if !validID(id) || validModes(spec.Mode, spec.Effort) != nil || validModes(spec.PlanThen, "") != nil {
		return nil, false
	}
	args := "--resume " + id + modelpool.ModeFlags(spec.Mode, spec.Effort) + secgate.PlanThenFlags(spec.Mode, spec.PlanThen, proto.PermissionModes)
	return n.resumeArgv(spec.ResumeCwd, func(q func(string) string) string {
		return withHerdrAgent(resumeHerdrAgent("claude"),
			herdr.WithVisitorEnv(herdr.WithDispatchReadonlyEnv(n.claudeCommandLine(spec, args, q), spec.DispatchReadonly), spec.Visitor))
	})
}

// resumeArgv is the resume_argv that runs command in dir ("" stays) in the shell herdr opens the restored pane with: a
// script for PowerShell, eval "<command>" for any other. command quotes with q.
func (n *Node) resumeArgv(dir string, command func(q func(string) string) string) (argv []string, ok bool) {
	if shells := herdrRestoreShells(n.home); powerShellPane(shells...) {
		cmd := n.agentStartCommand(command(powerShellQuote), powerShellQuote, shells...)
		return herdr.PowerShellResumeArgvIn(n.dir, herdr.CdResume(dir, cmd, powerShellQuote, shells...))
	}
	if runtime.GOOS == "windows" {
		return nil, false
	}
	shell := herdrPaneShell()
	return herdr.EvalResumeArgv(herdr.CdResume(dir, n.agentCommand(command(dquote), dquote, shell), dquote, shell))
}

// windowsRestoreShells selects only PowerShell 7 for Windows restore scripts;
// a config naming a legacy shell cannot register a POSIX eval fallback.
func windowsRestoreShells(home string) []string {
	return windowsPaneShellDecision(true, "", nil, classicherdr.TerminalDefaultShell(home))
}

// Keep alias credentials out of herdr's persisted command: a restore re-reads the launcher words via the same resolver
// as a file-based start.
func (n *Node) herdrCodexLauncher(spec agentLaunch, q func(string) string) string {
	name, prefix := spec.Launcher, ""
	if !spec.Visitor {
		argv, _ := n.codexArgv(name)
		if n.readonlyReportsReasonOn(runtime.GOOS, name, argv, spec.Mode, spec.DispatchReadonly) == "" {
			prefix = readonlyreport.HerdrRestoreFlag + " "
		}
	}
	words, _ := mprobe.DefaultDiscovery.CodexArgv(name)
	managed := ""
	if _, ok := n.managed.Launcher(name); ok {
		managed = q(n.bin) + " launch " + q(name)
	}
	return prefix + codexstart.RestoreLauncher(name, words, managed, q)
}

func herdrCodexRestore(args []string) (codexStartFile, error) {
	argv, token, err := readonlyreport.RestoreCodexArgs(args, func(name string) ([]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		out, err := scanLaunchers(ctx, append(codexPaneEnv(&herdrHost{}), codexStartMarker)...)
		if err != nil {
			return nil, err
		}
		_, launchers, _, _ := mergeLaunchers(string(out))
		words := codexstart.RestoredLauncher(name, launchers)
		if words == nil {
			return nil, fmt.Errorf("%s Codex launcher %q not found", codexStartError, name)
		}
		return words, nil
	}, readonlyreport.NewRestorePorts(
		runtime.GOOS, launchhook.Configured(os.Environ()), codexOnRemote, readonlyreport.HerdrPaneFromEnv(),
		func(session, pane string) (string, string, error) {
			key, err := readLaunchKey(nodeclient.LaunchKeyPath())
			if err != nil {
				return "", "", err
			}
			return readonlyreport.RequestHerdrReissue(context.Background(), nodeclient.Dial, key, session, pane)
		},
		func() string { exe, _ := os.Executable(); return exe },
		func(format string, a ...any) { codexstart.StartNotef(os.Stderr, format, a...) },
	))
	if err != nil {
		return codexStartFile{}, err
	}
	return codexStartFile{Argv: argv, Agent: herdrAgentName("codex"), ReadonlyReportToken: token}, nil
}

// agentResumeArgv builds the resume_argv for any Persona-started agent, as herdr's restore starts its kind again.
func (n *Node) agentResumeArgv(spec agentLaunch, id string) (argv []string, ok bool) {
	restore := herdr.RestoreOf(spec.Agent)
	switch {
	case restore.IsClaude():
		return n.claudeResumeArgv(spec, id)
	case restore.ByFile():
		file := n.ompKnownFile(id)
		if file == "" {
			return nil, false
		}
		return n.resumeArgv("", func(q func(string) string) string {
			return n.launcherCommandQ(spec.Launcher, q) + " --resume " + q(file)
		})
	}
	if !validID(id) && !runtimeIDRe.MatchString(id) {
		return nil, false
	}
	return n.resumeArgv("", func(q func(string) string) string {
		if restore.ByCodexStart() {
			return localInvocation(n.bin, q) + " codex-start --herdr-resume " + n.herdrCodexLauncher(spec, q) +
				codexTaskFlags(spec.TaskInstructions, q) + " resume " + id
		}
		command := ""
		if _, program, ok := workAgent(spec.Agent); ok {
			command = n.workAgentRestore(spec, restore, program, id, q)
		} else {
			command = n.launcherCommandQ(spec.Launcher, q) + codexTaskFlags(spec.TaskInstructions, q) + " resume " + id
		}
		return withHerdrAgent(resumeHerdrAgent(spec.Agent), command)
	})
}

// workAgentRestore is the command that resumes session id of a work agent.
func (n *Node) workAgentRestore(spec agentLaunch, restore herdr.Restore, program, id string, q func(string) string) string {
	launcher, model, effort, resumeID := spec.Launcher, spec.Model, spec.Effort, id
	if restore.ByConversation() {
		launcher, resumeID = n.agyPaneLauncherQ(launcher, q), spec.AgyConversation
		model, _ = n.agyRuntimeModelEffort(spec.Launcher, model, effort)
		if proto.IsOrchestratorModelID(model) { // orchestrator model ids run without an explicit effort
			effort = ""
		}
	}
	command := workAgentResume(spec.Agent, workAgentCommand(launcher, program, model, effort, spec.Mode), resumeID)
	if spec.Visitor && restore.BehindVisitor() {
		command = nodekit.VisitorTyped(n.bin, id, command, program, q)
	}
	return command
}

// resumeHerdrAgent returns HERDR_AGENT for a shell that takes VAR=val cmd; Windows and PowerShell panes emit none.
func resumeHerdrAgent(kind string) string {
	if !takesAssign(herdrPaneShell()) {
		return ""
	}
	return herdrAgentName(kind)
}

// classicHerdr is the classic herdr host resume commands are reported to; ok is false without one.
func (n *Node) classicHerdr() (h *herdrHost, ok bool) {
	h, ok = n.hosts.Get(host.Herdr).(*herdrHost)
	return h, ok && h.Client() != nil
}

// holdResume records how the pane's agent was started and reports its resume command; non-herdr hosts are a no-op.
func (n *Node) holdResume(ctx context.Context, launch host.Launcher, pane, id string, spec claudeLaunch) {
	h, ok := launch.(*herdrHost)
	if !ok || h.Client() == nil {
		return
	}
	spec.ID = id
	if herdr.RestoreOf(spec.Agent).ByConversation() {
		n.ensureAgyHooksForLaunch()
		spec.AgyConversation = n.agyConversation(id, pane)
	}
	n.mu.Lock() // with the pane bindings a backfill or a scan judges by
	n.launches.Hold(pane, spec)
	n.mu.Unlock()
	n.reportResume(ctx, h, pane, spec)
}

// reportResume tells herdr the resume command of the pane's agent. Reports of one pane take turns, and each says the
// newest record when its turn comes.
func (n *Node) reportResume(ctx context.Context, h *herdrHost, pane string, spec claudeLaunch) {
	defer n.launches.Turn(pane)()
	if cur, ok := n.launches.Of(pane); ok {
		spec = cur
	}
	restore := herdr.RestoreOf(spec.Agent)
	if restore.ByConversation() {
		spec.AgyConversation = n.agyConversation(spec.ID, pane)
		n.launches.NoteConversation(pane, spec.ID, spec.AgyConversation)
		if spec.AgyConversation != "" {
			n.noteAgyConversationMode(spec.ID, spec.AgyConversation, spec.Mode)
		}
	}
	guard := ""
	if launchhook.Configured(nil) {
		guard = launchhook.EnvVar
	}
	argv, ok := n.agentResumeArgv(spec, spec.ID)
	if !ok && guard != "" && (restore.ByCodexStart() || spec.Managed || n.managedLauncher(spec.Launcher)) {
		n.logf("herdr resume: %s (%s) reporting fail-closed refusal while %s is active", pane, spec.ID, guard)
		argv, ok = launchhook.RefuseBareResumeArgv(), true
	}
	switch {
	case ok:
		n.launches.Report(ctx, h, pane, spec, argv, guard, n.logf)
	case restore.ByFile() && n.ompKnownFile(spec.ID) == "":
		n.logf("herdr resume: %s (%s) is an omp with no known session file: no resume command reported", pane, spec.ID)
	default:
		n.logf("herdr resume: %s (%s) not given a resume command (herdr would refuse it: an apostrophe, a control character or too long; or PowerShell 7 / its restore script is unavailable)", pane, spec.ID)
	}
}

func (n *Node) managedLauncher(name string) bool {
	_, ok := n.managed.Launcher(name)
	return ok
}

// reportResumeLater reports a changed record in the background. movedFrom is the session the pane's agent moved from,
// when it did: the terminal's mark follows it.
func (n *Node) reportResumeLater(pane string, spec agentLaunch, movedFrom ...string) {
	h, ok := n.classicHerdr()
	if !ok || host.ParsePane(pane).Kind != host.Herdr {
		return
	}
	n.resumeWait.Go(func() {
		n.reportResume(context.Background(), h, pane, spec)
		for _, prevID := range movedFrom {
			n.updatePersonaTabOnSessionMove(context.Background(), h, pane, prevID, spec.ID)
		}
	})
}

// resumeOnSessionStart follows a Persona-started agent to its new session.
func (n *Node) resumeOnSessionStart(pane, id string) {
	if pane == "" || !validID(id) {
		return
	}
	n.mu.Lock()
	prev, _ := n.launches.Of(pane)
	spec, moved := agentLaunch{}, false
	if prev.ID != id {
		spec, moved = n.launches.Move(pane, prev.ID, id, false)
	}
	n.mu.Unlock()
	if moved {
		n.reportResumeLater(pane, spec, prev.ID)
	}
}

// launchMove is a pane whose agent a scan found in another session than its record says; again reports its command anew.
type launchMove struct {
	pane, from, to string
	again          bool
}

// reportCursorResumeMove updates Cursor's resume command and Persona tab marker after a native-conversation move.
func (n *Node) reportCursorResumeMove(m launchMove, spec agentLaunch) {
	if cursor.EIsCursorSessionID(m.to) {
		spec.ID, spec.Server = m.to, ""
		n.reportResumeLater(m.pane, spec, m.from)
	}
}

// followClaudeResumeMode keeps the resume command of a Claude Persona started in an explicit mode on the mode it runs in
// now; pick is the owner's own choice of it.
func (n *Node) followClaudeResumeMode(id, mode string, pick bool) {
	if mode == "" || !validID(id) || validModes(mode, "") != nil {
		return
	}
	readonly := n.isDispatchReadonly(id)
	mode = record.ClaudeStartMode(mode, readonly)
	if pane, spec, ok := n.launches.FollowMode(id, mode, pick); ok {
		n.state.FollowStoredMode(id, record.StoredClaudeMode(mode, readonly))
		n.reportResumeLater(pane, spec)
	}
}

// noteAgyConversationMode records the companion row the pane's session still needs (herdr.AgyCompanion).
func (n *Node) noteAgyConversationMode(paneSessionID, conversation, mode string) {
	st, _ := n.resumeState(paneSessionID)
	if id, ok := herdr.AgyCompanion(st, conversation, mode, func(id string) bool { _, known := n.resumeState(id); return known }); ok {
		n.state.StartAgyCompanion(id, st.Launcher, st.Cwd, st.Model, st.ModelEffort, mode, st.StartedAt)
	}
}

// resumeState is what session id's record says of its resume; known is false without one.
func (n *Node) resumeState(id string) (view herdr.BackfillState, known bool) {
	if n.state == nil {
		return herdr.BackfillState{}, false
	}
	st, ok := n.state.Get(id)
	if !ok {
		return herdr.BackfillState{}, false
	}
	return herdr.BackfillState{
		PersonaTab: st.PersonaTab(), Pane: st.Pane(), Launcher: st.Launcher(), Model: st.Model(),
		ModelEffort: st.ModelEffort(), AppMode: st.AppMode(), AppModeExplicit: st.AppModeExplicit(), AppModeValid: validModes(st.AppMode(), "") == nil,
		DispatchReadonly: st.DispatchReadonly(), Visitor: st.Visitor(), SkipLiveReplies: st.SkipLiveReplies(), PlanThen: st.PlanThen(), ConfigDir: st.ConfigDir(),
		Cwd: st.Cwd(), TaskInstructionFile: st.TaskInstructionFile(), TaskInstructions: st.TaskInstructions(),
		TaskInstructionChannel: st.TaskInstructionChannel(), MCPPolicy: st.MCPPolicy(), StartedAt: st.StartedAt(),
	}, true
}

// claimResumes reads the running agents against their records and claims what a backfill has to do. n.mu keeps the pane
// bindings as they are read until the claim is made.
func (n *Node) claimResumes(agents []host.Agent) *herdr.BackfillPlan {
	conversations := map[string]string{}
	for _, a := range agents {
		if id, ok := herdr.ResumeSession(a, ""); ok && herdr.RestoreOf(a.Agent).ByConversation() {
			conversations[a.PaneID] = n.agyConversation(id, a.PaneID)
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	tabs := map[string]string{}
	layout, _ := v.LayoutOf(host.Herdr)
	for p := range layout.Panes() {
		tabs[p.PaneID] = p.Tokens[personaTabToken]
	}
	var rows []herdr.ResumeRow
	for _, a := range agents {
		if id, ok := herdr.ResumeSession(a, v.Session(a.PaneID)); ok {
			st, known := n.resumeState(id)
			rows = append(rows, herdr.NewResumeRow(a, id, conversations[a.PaneID], st, known).WithTab(tabs[a.PaneID], n.herdrTabMarks[a.PaneID].id))
		}
	}
	return n.launches.Claim(rows)
}

// backfillResume reports resume commands for Persona agents found running in herdr that lack one, or whose server or
// directory is another one now.
func (n *Node) backfillResume(agents []host.Agent) {
	h, ok := n.classicHerdr()
	if !ok {
		return
	}
	plan := n.claimResumes(agents)
	n.launches.Recheck(plan, h)
	if plan.Empty() {
		return
	}
	n.resumeWait.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		marked := maps.Collect(plan.Tabs())
		for pane, id := range plan.Tabs() {
			n.restorePersonaTab(ctx, h, pane, id)
		}
		for _, pane := range plan.Moved() {
			if spec, ok := n.launches.Of(pane); ok {
				n.logf("herdr resume: %s (%s) is on a new herdr server: its resume command again", pane, spec.ID)
				if st, _ := n.resumeState(spec.ID); marked[pane] == "" && st.PersonaTab && st.Pane == pane {
					n.restorePersonaTab(ctx, h, pane, spec.ID)
				}
				n.reportResume(ctx, h, pane, spec)
			}
		}
		for _, pane := range plan.Changed() {
			if spec, ok := n.launches.Of(pane); ok {
				n.reportResume(ctx, h, pane, spec)
			}
		}
		for _, u := range plan.Drifted() {
			configDir, resumeCwd := n.claudeDrift(u)
			if spec, changed := n.launches.CheckedDrift(u, configDir, resumeCwd); changed {
				n.reportResume(ctx, h, u.Pane(), spec)
			}
		}
		for _, u := range plan.Starts() {
			spec, ok := u.Launch()
			if !ok {
				var err error
				if spec, err = n.resolveClaudeResume(ctx, u, spec); err != nil {
					n.logf("herdr resume: %v", err)
					if launchhook.Configured(nil) && n.managedLauncher(spec.Launcher) {
						_ = h.PaneReportResume(ctx, host.ParsePane(u.Pane()), herdr.ResumeSource, "claude", spec.ID, launchhook.RefuseBareResumeArgv())
					}
					continue
				}
			}
			if n.launches.Resolved(u, spec) {
				n.reportResume(ctx, h, u.Pane(), spec)
			}
		}
	})
}

// claudeDrift is the profile a running Claude's transcript is in and the directory to resume it from, "" for neither.
func (n *Node) claudeDrift(u herdr.Unreported) (configDir, resumeCwd string) {
	spec, _ := u.Launch()
	return claude.DriftResumeInfo(n.claudeTranscript(spec.ID, true), n.home, spec.Launcher, spec.Cwd, u.Cwd(), n.isAssistantSession(spec.ID), n.transcriptMeta, n.claudePinsOtherProfile, sessionassistant.ClaudeProjectName, nodeassistant.SameScopePath)
}

// resolveClaudeResume makes the settings a running Claude's resume command needs, as its start would now. On an error
// there is none to report: the spec still says whose it is.
func (n *Node) resolveClaudeResume(ctx context.Context, u herdr.Unreported, spec claudeLaunch) (claudeLaunch, error) {
	st := u.State()
	configDir, resumeCwd := n.claudeDrift(u)
	spec.ConfigDir, spec.ResumeCwd = cmp.Or(st.ConfigDir, configDir), resumeCwd
	var profile []string
	if spec.ConfigDir != "" {
		profile = []string{spec.ConfigDir}
	}
	var err error
	spec.Settings, spec.Hooks = n.claudeStartSettings(ctx, st.Launcher, "claude", st.Cwd, profile...)
	if spec.Settings, err = n.claudePowerShellStartSettings(ctx, st.Launcher, st.Cwd, spec.Settings); err != nil {
		return spec, fmt.Errorf("Claude shell policy could not be prepared: %w", err)
	}
	if !st.SkipLiveReplies {
		spec.Display = n.liveRepliesPlugin(spec.Hooks)
	}
	spec.Model, spec.Plugins = n.claudeModelArg(st.Launcher, st.Model), n.claudeLoadsPlugins(ctx) && !st.Visitor
	if spec.Visitor {
		spec.Mode, spec.PlanThen, spec.MCPPolicy = proto.ModeDefault, "", mcpcatalog.VisitorPolicy()
		if spec.Settings, err = n.isolatedSettingsFile(spec.ID, st.Cwd, spec.ConfigDir, spec.Settings, spec.Hooks == "", true); err != nil {
			return spec, fmt.Errorf("visitor settings could not be prepared for %s: %w", spec.ID, err)
		}
	} else if spec.Settings, spec.AdditionalDirs, err = n.localWorkspace().ApplySpaceClaudeLaunch(ctx, localWorkspaceHost{n: n}, spaceLaunchSettings(n), st.Launcher, st.Cwd, spec.Settings, nil); err != nil {
		return spec, fmt.Errorf("Space isolation could not be restored for %s: %w", spec.ID, err)
	}
	if spec.DispatchReadonly && spec.Hooks == "" {
		if spec.Settings, err = n.claudeReadonlyStartSettings(spec.Settings); err != nil {
			return spec, fmt.Errorf("readonly hook settings could not be prepared for %s: %w", spec.ID, err)
		}
	}
	return spec, nil
}
