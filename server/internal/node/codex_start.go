package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/shellcmd"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

// Starting a Codex from the phone (docs/integrations/codex.md "Starting from the phone"). A Codex launcher (plain `codex`, or an alias whose
// command is codex) runs in a new herdr tab with an optional first message as its prompt argument: Codex makes the thread
// itself — on the shared app-server daemon for a plain 0.163, where #220 joins it (codex_daemon.go); in its own process
// for 0.153 or a launcher with -c, on the terminal route. Launcher words (an alias can carry a key) stay in a private
// file: the tab runs `personad codex-start <file>`. The helper passes the message as one native argv value after
// "--" on every OS. Windows terminal input is a character stream and cannot carry a long first message reliably;
// no prompt is typed through it, and no shell parses the native argument. A start with a message answers once the new thread is known — the rollout in that directory, begun after the
// launch, whose first message is exactly this one — with that thread's id, so the phone opens the session that is
// there; it fails, with what the tab shows, when none comes in time. Without a message it returns a waiting row (codex_waiting.go).

// PERSONA_CODEX_START_WAIT is a positive Go duration such as "90s" or "4m" on the node.
const codexStartWaitEnv = codexstart.StartWaitEnv
const defaultCodexStartWait = codexstart.DefaultStartWait

// Fresh terminal starts wait for the composer or for the first message to appear in the thread.
var codexStartWait = codexStartWaitFromEnv()

func codexStartWaitFromEnv() time.Duration {
	return codexstart.WaitFromEnv(logf)
}

// logf is the package-level node logger used by environment parsing helpers.
func logf(format string, args ...any) { log.Printf(format, args...) }

// codexArgv is how a Codex launcher runs: plain codex, or an alias's words; ok false when the launcher is not Codex's.
func (n *Node) codexArgv(launcher string) ([]string, bool) {
	launcherCache.Lock()
	words, ok := launcherCache.codex[launcher]
	launcherCache.Unlock()
	if ok {
		return append([]string(nil), words...), true
	}
	if m, ok := n.managedLauncher(launcher); ok && m.AgentType() == "codex" {
		return []string{n.bin, "launch", launcher}, true
	}
	if launcher == "codex" {
		return []string{"codex"}, true
	}
	return nil, false
}

// codexLauncher is codexArgv for a start: the node reads its launcher list first when it has not since it started
// (the app keeps the list it got across a node restart, so a start can come before any launchers.list).
func (n *Node) codexLauncher(ctx context.Context, launcher string) ([]string, bool) {
	if nativeHerdrCoreHost(n.startKind(ctx)) {
		words, ok := n.codexArgv(launcher)
		if !ok && n.startAgentType(launcher, "") == "codex" {
			return []string{launcher}, true
		}
		return words, ok // Windows program starts never load POSIX rc files
	}
	launcherCache.Lock()
	loaded := !launcherCache.at.IsZero()
	launcherCache.Unlock()
	if !loaded && launcher != "claude" {
		_, _ = n.launchers(ctx)
	}
	return n.codexArgv(launcher)
}

// codexFunctionLauncher refuses a launcher that is a shell function running Codex (what the launcher probe found):
// from the phone a Codex starts only as plain codex or an alias running it, whose words codex-start can run without a
// shell; as a Claude it would only fail. nil for any other launcher. probe false: only what an earlier probe found
// (a probe sources ~/.zshrc, and startAsync answers at once; the start after it probes).
func (n *Node) codexFunctionLauncher(ctx context.Context, launcher string, probe bool) error {
	if runtime.GOOS == "windows" && n.startKind(ctx) == host.HerdrCore {
		return nil // profile launchers run through PowerShell with literal arguments
	}
	if launcher == "claude" {
		return nil
	}
	if _, managed := n.managedLauncher(launcher); managed {
		return nil
	}
	if _, ok := n.codexArgv(launcher); ok {
		return nil
	}
	var d proto.LauncherDetail
	if probe {
		d, _ = n.launcherProbeCached(ctx, launcher)
	} else {
		probeCache.Lock()
		if at, ok := probeCache.at[launcher]; ok && time.Since(at) < 10*time.Minute {
			d = probeCache.got[launcher]
		}
		probeCache.Unlock()
	}
	if d.Error != "" {
		return fmt.Errorf("launcher %q probe did not answer; refusing to start a session: %s", launcher, d.Error)
	}
	if d.Agent == "codex" {
		return refusal("codex_launcher", "启动器「"+launcher+"」是个跑 Codex 的 shell 函数：从手机新建 Codex 会话只支持 codex 本身和直接跑 codex 的 alias，换一个启动器再试。", nil)
	}
	return nil
}

// codexOwnProcess names the launcher flag that keeps a Codex off the shared app-server, "" for none (and for a
// launcher on an app-server of its own, --remote, whatever else it says).
func codexOwnProcess(argv []string) string { return codexstart.OwnProcess(argv) }

// A managed launcher's -- can precede every caller argument. Defer injection until Launch has assembled its argv.
const codexBypassEnv = "PERSONA_CODEX_BYPASS_PERMISSIONS"

func codexBypassArgs(argv []string) []string {
	return codexstart.BypassArgs(argv, codexValueFlags)
}

// codexBypassArgv is launcher's words argv with the flag that runs Codex without approvals or sandbox, for a start in
// bypassPermissions: a managed launcher whose own arguments end in "--" gets it through Launch (codexBypassEnv).
func (n *Node) codexBypassArgv(launcher string, argv []string) []string {
	if managed, ok := n.managedLauncher(launcher); ok && len(argv) >= 3 && slices.Equal(argv[:3], []string{n.bin, "launch", launcher}) {
		// Only this wrapper executes managed Args; a same-name shell alias takes precedence.
		args := append(slices.Clone(managed.Args), argv[3:]...)
		if len(codexBypassArgs(args)) == len(args) {
			return argv
		}
		if slices.Contains(managed.Args, "--") {
			return append([]string{codexBypassEnv + "=1"}, argv...)
		}
	}
	return codexBypassArgs(argv)
}

// insertBeforeDashDash puts extra in the option region of args, leaving the separator and prompt suffix in place.
func insertBeforeDashDash(args, extra []string) []string {
	return codexstart.InsertBeforeDashDash(args, extra)
}

// codexArgvHasModelOrProfile reports whether argv specifies a model, profile, or local-provider flag before "--".
func codexArgvHasModelOrProfile(argv []string) bool {
	return codexstart.HasModelOrProfile(argv, codexValueFlags)
}

func (n *Node) codexConfigHomeForArgv(argv []string) (codexHome string, plainCodex bool) {
	words := argv
	var codexEnv, homeEnv string
	for len(words) > 0 && shellcmd.AssignRe.MatchString(words[0]) {
		key, val, _ := strings.Cut(words[0], "=")
		switch key {
		case "CODEX_HOME":
			codexEnv = val
		case "HOME":
			homeEnv = val
		}
		words = words[1:]
	}
	if len(words) == 0 || filepath.Base(words[0]) != "codex" {
		return "", false
	}
	if codexEnv != "" {
		return proto.ExpandHome(codexEnv, firstNonEmpty(homeEnv, n.home)), true
	}
	if homeEnv != "" {
		return filepath.Join(homeEnv, ".codex"), true
	}
	return n.codexHome(), true
}

// codexExecutionArgs is a Codex launcher's words argv running model execution e: its model in place of any the words
// name, and its effort, which as the purpose's explicit choice takes precedence over the launcher's defaults.
func codexExecutionArgs(argv []string, e modelExecution) []string {
	return codexstart.ExecutionArgs(argv, e.Model, e.Effort, e.ServiceTier, agentexec.WithoutModelArgs)
}

// startCodex starts a Codex launcher in a new tab with the first message and returns its session once the thread is
// known, its record naming the model and effort asked for (execution), which a resume runs again (retire.go). With no message it returns the waiting row once Codex's input box is up (codex_waiting.go). In a pane it was
// given (adoptedPane: a switch from Claude Code, engine_switch.go) it starts there, and a start that fails leaves that
// pane open: what it left in front is for the caller to clear.
func (n *Node) startCodex(ctx context.Context, launch host.Launcher, cwd, launcher string, argv []string, execution modelExecution, prompt, ws, tabName, mode string) (*proto.Session, error) {
	if runtime.GOOS == "windows" && codexModeIsReadOnly(mode) && codexOnRemote(argv) {
		return nil, fmt.Errorf("%s", i18n.T(i18n.From(ctx), "node-codex-start.readonly_remote"))
	}
	if execution.Source.Role == "" {
		execution.Source.Role = "task_agent"
	}
	execution.Source.Session = "" // a fresh Codex thread has no Persona session ID yet
	if execution.Model == "" && !codexOnRemote(argv) && !codexArgvHasModelOrProfile(argv) {
		if codexHome, ok := n.codexConfigHomeForArgv(argv); ok {
			if err := validateCodexConfigModel(codexHome); err != nil {
				return nil, err
			}
		}
	}
	waiting := strings.TrimSpace(prompt) == ""
	if waiting {
		prompt = ""
	}
	if mode == "bypassPermissions" {
		argv = n.codexBypassArgv(launcher, argv)
	}
	if err := n.checkCodexWritableSymlinks(ctx, launch, launcher, argv, cwd); err != nil {
		return nil, err
	}
	key := cwd + "\x00" + launcher
	if err := n.closeAbandonedCodex(ctx, key); err != nil {
		return nil, err
	}
	runs := n.codexOwnEffort(ctx, argv, codexPaneEnv(launch), cwd, execution)
	var prepared *codexPreparedThread
	// Read-only Windows tools authenticate against the local Codex process.
	// A prepared shared thread would put its tool descendants under a daemon.
	// When an external launch-exec hook is active, skip prepared shared threads for the same reason.
	hookActive := launchhook.Configured(os.Environ())
	dedicatedInstructions := execution.TaskInstructions != "" && slices.Contains(argv, codexTaskConfig(execution.TaskInstructions))
	if execution.CodexEffortFallback == proto.CodexFallbackAnnounced {
		runs.Effort = execution.Effort
	} else if !hookActive && !(runtime.GOOS == "windows" && codexModeIsReadOnly(mode) && !codexOnRemote(argv)) && (clearingSession(ctx) != nil || execution.CompactHandoffID != "" || shouldPrepareCodexThread(argv, cwd, runs, dedicatedInstructions)) {
		var err error
		prepared, err = n.prepareCodexEffort(ctx, launch, argv, cwd, execution)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			if prepared != nil {
				prepared.discard()
			}
			return nil, err
		}
		if prepared == nil && runs.Effort != "" && execution.CodexEffortFallback == proto.CodexFallbackNotify && !codexOnRemote(argv) {
			return nil, refusal(proto.CodeCodexEffortTerminal, i18n.T(i18n.From(ctx), "assistant-tasks.codex_effort_terminal"), nil)
		}
	}
	localReports := prepared == nil && n.localReadonlyReports(launcher, argv, mode)
	if runtime.GOOS == "windows" {
		prompt = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(inertControls(prompt))
	}
	filePrompt := prompt
	keep := false
	anchor := ""
	if prepared != nil {
		anchor = prepared.public
		defer func() {
			if !keep && prepared != nil {
				prepared.discard()
			}
		}()
		if execution.CompactHandoffID != "" {
			var err error
			prompt, err = deliverCompactHandoff(ctx, prompt, execution.CompactHandoffID, prepared.injectHandoff)
			if err != nil {
				n.logf("could not confirm compact handoff import: %v", err)
				return nil, startreceipt.UnknownOutcome()
			}
		}
		argv = prepared.attachArgs(argv)
		filePrompt = ""
	} else {
		if localReports {
			runs.Effort = execution.Effort
		}
		argv = codexExecutionArgs(argv, runs)
		if localReports {
			argv = insertBeforeDashDash(argv, readonlyReportArgs(n.bin))
		}
		if hookActive && codexOnRemote(argv) {
			return nil, fmt.Errorf("codex --remote connects to an external app-server and cannot run while %s is active", launchhook.EnvVar)
		}
		if n.codexOnSharedDaemon(argv) && !hookActive {
			home, _ := n.codexConfigHomeForArgv(argv)
			if err := n.healCodexDaemonSocket(ctx, firstNonEmpty(home, n.codexHome())); err != nil {
				return nil, err // a new tab would only show Codex failing to connect after the startup wait
			}
		}
		if codexOnRemote(argv) {
			// A launcher on an explicit app-server (--remote) sends no directory unless told one.
			argv = append(argv, "-C", cwd)
		}
	}
	var reportToken string
	if localReports {
		var err error
		reportToken, err = n.issueReadonlyReports()
		if err != nil {
			return nil, err
		}
		defer func() {
			if !keep {
				n.revokeReadonlyReports(reportToken)
			}
		}()
	}
	dir, err := os.MkdirTemp(n.dir, "codex-start-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) // codex-start removes the file once read; the directory goes when the start ends
	file := filepath.Join(dir, "start.json")
	owner, _ := launch.(interface{ Kind() string })
	isolateHooks := owner != nil && owner.Kind() == host.Orca
	b, _ := json.Marshal(codexStartFile{Source: execution.Source, SourceHosts: sourceHostsFor(execution.Source), Argv: argv, Prompt: filePrompt, Agent: herdrAgentFor(launch, "codex"), IsolateHooks: isolateHooks, Dir: cwd, ReadonlyReportToken: reportToken})
	if err := os.WriteFile(file, b, 0o600); err != nil {
		return nil, err
	}
	ctx, err = n.prepareHerdrCoreProgram(ctx, launch, localInvocation(n.bin, shellQuote)+" codex-start "+localShellQuote(file), "")
	if err != nil {
		return nil, err
	}
	defer cleanupHerdrCoreStart(ctx)
	created, err := n.newTab(ctx, launch, cwd, ws, tabName, "") // retire.go
	if err != nil {
		return nil, err
	}
	pane := created.Pane.String()
	n.mu.Lock()
	if n.codexStarting == nil {
		n.codexStarting = map[string]bool{}
	}
	n.codexStarting[pane] = true // no guessing a thread for it meanwhile (setAgentsAt)
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		delete(n.codexStarting, pane)
		n.mu.Unlock()
	}()
	began := time.Now()
	if err := n.settleShell(ctx, pane); err != nil { // the fresh shell at rest first (shellsettle.go, #2570)
		return nil, n.startTabFailed(ctx, launch, created, ws, anchor, err)
	}
	shells := n.startPaneShells(ctx, launch, created)
	cmd := n.agentStartCommand(localInvocation(n.bin, shellQuote)+" codex-start "+localShellQuote(file), shellQuote, shells...) // agentenv.go
	typed, err := n.runAgentCommand(ctx, launch, created, ws, anchor, cmd, shells...)                                           // typedstart.go
	if err != nil {
		if adoptedPane(ctx) != nil && filePrompt != "" && n.codexMessageMayHaveGone(ctx, pane, file) {
			return nil, unconfirmedStart(err) // a switch's message may be in it (engine_switch.go)
		}
		return nil, err
	}
	defer typed.done()
	exited := paneStartExit{file: file}
	var id string
	if prepared != nil {
		id = prepared.raw
		err = n.waitCodexBox(ctx, pane, codexStartWait, &exited)
	} else if waiting {
		err = n.waitCodexBox(ctx, pane, codexStartWait, &exited)
		if errors.Is(err, errCodexBoxLate) && clearingSession(ctx) == nil {
			// Codex runs but its box has not come up yet: the row all the same, and its tab stays. Nothing is queued in it
			// that could run later; the first message waits for the box itself (codexBoxFor).
			n.logf("codex %s: its input box did not come within %s; offering the row anyway", pane, codexStartWait)
			err = nil
		}
	} else {
		id, err = n.waitCodexThread(ctx, pane, cwd, prompt, began, &exited)
	}
	if err != nil {
		shown, _ := n.readPane(ctx, pane, "recent-unwrapped", 30)
		if strings.TrimSpace(shown) == "" { // a screen Codex draws from the top of a tall pane: the bottom rows are blank
			shown, _ = n.readPane(ctx, pane, "visible", 30)
		}
		// Preserve the self-deleting start script and the pane at the failure before cleanup can close it (#21297).
		scriptName, scriptContent := typed.preserveScript()
		var failCode string
		var coded0 *rpc.Error
		if errors.As(err, &coded0) {
			failCode = coded0.Code
		}
		n.saveStartEvidence(startEvidenceRecord{
			Engine: "Codex", Pane: pane, Workspace: ws, Cwd: cwd, Launcher: launcher,
			Code: failCode, Error: err.Error(),
		}, scriptName, scriptContent, shown)
		if adoptedPane(ctx) != nil && filePrompt != "" && n.codexMessageMayHaveGone(ctx, pane, file) {
			// A switch's message (engine_switch.go) may be in the Codex the line started: no other start may get it too.
			return nil, unconfirmedStart(fmt.Errorf("%v\n%s", err, lastLines(shown, 12)))
		}
		start := codexAbandonedStart{launch: launch, created: created, workspace: ws}
		var cleanupErr error
		verifiedBackendClose := false
		// A pane it did not open (a switch from Claude Code, engine_switch.go) is the user's terminal and is never
		// closed: the switch quits what the start left in it (clearPane).
		if adoptedPane(ctx) == nil {
			if prepared == nil {
				identify, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				start.session = n.failedCodexSession(identify, pane, began)
				cancel()
			}
			_, isOrca := launch.(*orcaHost)
			if b := localws.LaunchFrom(ctx); b != nil && b.Fresh() && isOrca {
				verifiedBackendClose = n.closeRejectedBackendTab(ctx, launch, created, ws)
			}
			cleanupErr = n.closeFailedCodexStart(ctx, start)
			if cleanupErr == nil {
				if !isOrca {
					verifiedBackendClose = true
				}
			} else {
				verifiedBackendClose = false
			}
		}
		if prepared != nil && (cleanupErr != nil || adoptedPane(ctx) != nil) {
			prepared.path = "" // the pane may still be using it
		}
		if adoptedPane(ctx) == nil && cleanupErr == nil {
			rejectedID := start.session
			if prepared != nil {
				rejectedID = prepared.public
				prepared.discard()
				prepared = nil
			}
			if verifiedBackendClose {
				if b := localws.LaunchFrom(ctx); b != nil {
					if clearErr := b.ClearConfirmedClosedLaunch(rejectedID); clearErr != nil {
						n.logf("codex failed start pane %s: clear backend launch: %v", pane, clearErr)
					}
				}
			}
		}
		if cleanupErr != nil {
			n.mu.Lock()
			if n.codexAbandoned == nil {
				n.codexAbandoned = map[string][]codexAbandonedStart{}
			}
			n.codexAbandoned[key] = append(n.codexAbandoned[key], start)
			n.mu.Unlock()
		}
		message := fmt.Sprintf("%v\n%s", err, lastLines(shown, 12))
		var coded *rpc.Error
		if cleanupErr != nil {
			// A start that met Codex's sign-in screen stays that refusal: what stopped it is the launcher's sign-in,
			// whatever became of its tab (the cleanup's words follow).
			if errors.As(err, &coded) && coded.Code == proto.CodeCodexNotLoggedIn {
				return nil, &rpc.Error{Code: coded.Code, Message: message + "\n" + cleanupErr.Error(), Data: coded.Data}
			}
			return nil, &rpc.Error{Code: proto.CodeAgentStartStalled, Message: message + "\n" + cleanupErr.Error()}
		}
		if errors.As(err, &coded) {
			return nil, &rpc.Error{Code: coded.Code, Message: message, Data: coded.Data}
		}
		return nil, fmt.Errorf("%w\n%s", err, lastLines(shown, 12))
	}
	if waiting && prepared == nil {
		s := n.openCodexWait(ctx, pane, cwd, launcher, mode, execution, began, reportToken)
		keep = true
		return s, nil
	}
	if prepared != nil {
		id = prepared.public
	} else {
		defer n.unclaimCodexThread(id)
	}
	n.bindPane(pane, id)
	n.namePersonaTab(ctx, pane, id) // the tab was marked before the thread was known (personatab.go)
	st := sessionState{ModelSource: execution.Source, Pane: pane, Launcher: launcher, Cwd: cwd, StartedAt: began.UTC(), Model: execution.Model, ModelEffort: execution.Effort, CodexStartTier: execution.ServiceTier, DispatchReadonly: execution.EnforceReadonly, TaskInstructions: execution.TaskInstructions}
	if dedicatedInstructions {
		st.TaskInstructionChannel = "codex"
	}
	switch {
	case codexModeIsReadOnly(mode):
		st.AppMode, st.PlanThen = proto.ModePlan, proto.PlanAfterMode(execution.PlanThen)
	case mode == proto.ModeBypass:
		// Kept, so Clear Context restarts it the same way: the bypass flag is on Codex's command line
		// (codexBypassArgv). Any other mode leaves the launcher's own permissions, so none is kept, as on a resume.
		st.AppMode = mode
	}
	if legs, ok := engineHistoryOf(ctx); ok { // a switch from Claude Code starts it (engine_switch.go)
		st.EngineHistory = legs
	}
	n.putAgentState(ctx, launch, id, st)
	n.bindReadonlyReports(reportToken, pane, id)
	if reportToken != "" {
		keep = true
	}
	_ = n.refreshHosts(ctx)
	n.joinCodexPanes(ctx)
	if prepared != nil {
		keep = true
		// This route can still withhold the first message if the terminal is in
		// the wrong directory. Creation itself already produced a native thread.
		if b := localws.LaunchFrom(ctx); b != nil && host.ParsePane(pane).Kind == host.Orca {
			a := n.codexStartAgent(ctx, id, pane, cwd, proto.StatusWorking)
			if n.backendAgentCwd(ctx, a, true) != b.Root() {
				if err := b.RecordLaunchSession(id); err != nil {
					return nil, err
				}
				return nil, b.CwdMismatch()
			}
		}
		if prompt != "" {
			if err := n.sendCodex(ctx, id, prompt, nil); err != nil {
				return nil, err
			}
		}
	}
	a := n.codexStartAgent(ctx, id, pane, cwd, proto.StatusWorking)
	s := n.sessionFor(id, a)
	s.Agent = "codex"
	if host.ParsePane(pane).Kind != host.Botmux {
		s.CodexRoute, s.CodexRouteNote = n.codexRoute(id)
		n.codexPaneControls(s, n.metaOf(id))
	}
	return s, nil
}

func (n *Node) codexStartAgent(ctx context.Context, id, pane, cwd, status string) host.Agent {
	backendOrca := localws.LaunchFrom(ctx) != nil && host.ParsePane(pane).Kind == host.Orca
	if a, ok := n.agent(id); ok && (!backendOrca || a.PaneID == pane) {
		return a
	}
	if backendOrca {
		if a, err := n.paneAgent(ctx, pane); err == nil && a != nil && a.Agent == "codex" {
			return *a
		}
		cwd = "" // A requested directory cannot verify an unobserved backend launch.
	}
	return host.Agent{Agent: "codex", PaneID: pane, Cwd: cwd, AgentStatus: status}
}

// codexOnRemote: the launcher attaches to an app-server of its own (--remote).
func codexOnRemote(argv []string) bool { return codexstart.OnRemote(argv) }

// claimCodexThread reserves a matched public thread ID for pane. Another pane's binding or in-flight claim wins without
// making this waiter stop: it keeps scanning for the next matching rollout instead.
func (n *Node) claimCodexThread(pane, id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.codexThreadAvailableLocked(pane, id, n.panes) {
		return false
	}
	if n.codexClaims == nil {
		n.codexClaims = map[string]string{}
	}
	n.codexClaims[id] = pane
	return true
}

// codexThreadAvailableLocked checks both the caller's bindings and a start that has claimed the thread but has
// yet to bind its pane. The caller holds n.mu through the claim or binding.
func (n *Node) codexThreadAvailableLocked(pane, id string, bindings map[string]string) bool {
	for p, bound := range bindings {
		if bound == id && p != pane {
			return false
		}
	}
	owner, claimed := n.codexClaims[id]
	return !claimed || owner == pane
}

func (n *Node) unclaimCodexThread(id string) {
	n.mu.Lock()
	delete(n.codexClaims, id)
	n.mu.Unlock()
}

// waitCodexThread claims and returns the public ID of the thread a start made: a rollout in the directory (as given, or resolved: Codex records
// the shell's resolved working directory, or -C as given), begun after the launch, whose first user message is the
// prompt. Codex's own dialogs on the way are answered as the user would for a start they asked
// for: the folder is trusted (they chose it), an update is skipped. A launcher that fails ends the wait at once.
func (n *Node) waitCodexThread(ctx context.Context, pane, cwd, prompt string, began time.Time, exit ...*paneStartExit) (string, error) {
	poll := n.readinessPoll()
	return codexstart.WaitThread(ctx, pane, cwd, prompt, began, codexstart.ThreadWaitPorts{
		Poll:        poll,
		MaxWait:     codexStartWait,
		DialogPause: codexDialogPause,
		HomeBudget:  n.codexHomeListBudget,
		Homes:       n.codexRolloutHomes,
		Rollouts:    n.leafFirstMessageRollouts,
		ThreadStart: codexThreadStart,
		PublicID:    n.codexPublicID,
		Claim:       n.claimCodexThread,
		ReadPane: func(ctx context.Context, pane string) (string, error) {
			return n.readPane(ctx, pane, "visible", screen.DialogLines)
		},
		StartupFailure: func(ctx context.Context, pane, text string) error {
			return n.codexStartupFailure(ctx, pane, text, exit)
		},
		SendKeys:       n.sendKeys,
		SkipUpdateKeys: codexSkipUpdateKeys,
		Sleep:          sleepCtx,
		Now:            time.Now,
		EvalSymlinks:   filepath.EvalSymlinks,
		PaneIsCodex: func(ctx context.Context, pane string) bool {
			agent, err := n.paneAgent(ctx, pane)
			return err == nil && agent != nil && agent.Agent == "codex"
		},
		SignInError: codexNotLoggedIn(),
		StallError: func(message string) error {
			return &rpc.Error{Code: proto.CodeAgentStartStalled, Message: message}
		},
	})
}

func (n *Node) leafFirstMessageRollouts(home string, by time.Time) []codexstart.Rollout {
	rows := n.firstMessageRollouts(home, by)
	out := make([]codexstart.Rollout, 0, len(rows))
	for _, r := range rows {
		out = append(out, codexstart.Rollout{Path: r.path, ID: r.id, Cwd: r.cwd, Mtime: r.mtime})
	}
	return out
}

// codexTrustKeys are the keys that answer Codex's folder trust dialog by trusting the folder, nil when the screen does
// not show that dialog with its cursor. The dialog is known by its question asking about trust (0.163 and 0.167 "Trust
// this folder?", 0.153 "Do you trust the contents of this directory?"), and the option to pick by what it says
// ("Trust and continue", "Yes, continue"), not by its number or the other option's label: 0.167 has "2. Back to Agent
// Command Center" where 0.163 had "2. Quit". The cursor is walked to it and enter picks it. Only the question counts:
// an approval's command above its "Yes, proceed" may say trust too.
func codexTrustKeys(text string) []string { return codexstart.TrustKeys(text) }

// codexSignInScreen: the screen is Codex's sign-in screen, which it shows in place of its input box when it has no
// login on this computer. Nothing a start may answer (only a person can sign in) and nothing a wait outlasts, so a
// start ends on it at once (codexNotLoggedIn) instead of waiting out codexStartWait. Known by what it offers, not by
// its numbers, its heading or the other options: every version lists a "Sign in with …" choice ("Sign in with
// ChatGPT", later also "Sign in with Device Code"), next to "Provide your own API key" in older ones and "Sign in
// another way" in newer ones. Only a choice under the cursor counts, and never with the input box drawn: a message
// quoting those words in the conversation is no dialog.
func codexSignInScreen(text string) bool { return codexstart.SignInScreen(text) }

// codexNotLoggedIn is the refusal of a start that met Codex's sign-in screen (codexSignInScreen). Its code is what the
// hub words in the user's language and counts as the launcher's sign-in (launcher health's auth), never as a stalled
// start.
func codexNotLoggedIn() error {
	return refusal(proto.CodeCodexNotLoggedIn, i18n.T(i18n.Default, "node-codex-start.not_logged_in"), nil)
}

// codexThreadStart is when a rollout's thread began (its session_meta) and the text of its first user message ("" when
// there is none yet). The scanner core lives in codexstart; the node binds its
// zstd-aware rollout opener.
func codexThreadStart(path string) (time.Time, string) {
	return codexstart.ThreadStart(path, codexRolloutReader)
}

// codexStartError starts what `personad codex-start` prints when it cannot run the launcher. codexStartNote starts
// what it prints and goes on (the agent sandbox not wrapping the start): never read as a failure, since the Codex it
// then runs has the message.
const (
	codexStartError = codexstart.StartErrorPrefix
	codexStartNote  = codexstart.StartNotePrefix
)

// codexStartFile is the node name for the leaf start-file DTO. The underlying
// type is unexported in codexstart and exposed through this alias, so keyed
// literals and the white-box helper tests keep their shape without adding an
// app-exported-record count.
type codexStartFile = codexstart.StartFile

const codexStartMarker = codexstart.StartMarker

// CodexStart is `personad codex-start <file>`: it claims the file, changes to
// its directory and runs its words with the message after "--".
func CodexStart(args []string) error {
	if len(args) >= 2 && args[0] == "--herdr-resume" {
		f, err := herdrCodexRestore(args[1:])
		if err != nil {
			return err
		}
		return runStartFile(f, true)
	}
	return startFromFile(args, true)
}

// TabStart resumes a runtime-provided command, such as pi, in a new tab.
func TabStart(args []string) error {
	return startFromFile(args, false)
}

func startFromFile(args []string, codex bool) error {
	if len(args) != 1 {
		return errors.New(codexStartError + " usage: personad codex-start <file>")
	}
	b, err := claimCodexStartFile(args[0])
	var f codexStartFile
	if err == nil {
		f, err = codexstart.DecodeStartFile(b)
	}
	if err != nil {
		return fmt.Errorf("%s the first message is gone: %v", codexStartError, err)
	}
	return runStartFile(f, codex)
}

func runStartFile(f codexStartFile, codex bool) error {
	return codexstart.RunStartFile(f, codex, codexRunnerPorts())
}

// claimWait bounds how long codex-start tries again a claim another program holds up; claimRename renames and
// claimRetryable tells such a refusal (claimBusy), variables so a test can hold a claim up.
var (
	claimWait      = 2 * time.Second
	claimRename    = os.Rename
	claimRetryable = claimBusy
)

// claimCodexStartFile takes codex-start's file at path: renamed away first, then read and removed. A file the node
// withdrew first is gone: an error, and nothing of it runs.
func claimCodexStartFile(path string) ([]byte, error) {
	return codexstart.ClaimStartFile(path, codexstart.NewClaimPorts(claimRename, claimRetryable, claimWait))
}

func codexStartNotef(w io.Writer, format string, a ...any) {
	codexstart.StartNotef(w, format, a...)
}

// codexShellRestoreEnv is the node-owned restoration script; the leaf runner
// composes it with the op-guard snippet.
const codexShellRestoreEnv = codexstart.ShellRestoreEnv

func codexShellEnvCarriers(assignments []string) (args, env []string) {
	return codexstart.ShellEnvCarriers(assignments)
}

// codexNativeStartScript is the full POSIX script (restore env + op guard +
// model-source hook) the native start runs under the login shell. It stays a
// node constant because the op-guard snippet and the white-box script tests pin
// its exact text.
const codexNativeStartScript = `
builtin cd -- "$1" || exit
shift
` + codexShellRestoreEnv + opGuardShellRestorePathSnippet + `
if [[ -n "${PERSONA_MODEL_SOURCE_BIN-}" && -n "${PERSONA_MODEL_SOURCE_HOSTS-}" ]]; then
  function __persona_source_codex { "${PERSONA_MODEL_SOURCE_BIN}" model-source codex "$@"; }
  if [[ -n "${ZSH_VERSION-}" ]] && (( $+functions[codex] )); then
    functions[__persona_source_user_codex]=$functions[codex]
    function codex { __persona_source_user_codex "$@"; }
  elif [[ -n "${BASH_VERSION-}" ]] && builtin declare -F codex >/dev/null; then
    eval "$(builtin declare -f codex | sed '1s/codex/__persona_source_user_codex/')"
    function codex { __persona_source_user_codex "$@"; }
  else
    function codex { __persona_source_codex "$@"; }
  fi
  function command { if [[ "$1" == codex ]]; then shift; __persona_source_codex "$@"; else builtin command "$@"; fi; }
fi
"$@"
`

// codexStartExec is the sandbox-wrapping phase of the runner.
func codexStartExec(path string, argv, env, explicit []string) (string, []string, []string, sandbox.AgentStatus) {
	return codexstart.Exec(path, argv, env, explicit, codexRunnerPorts())
}

var codexProbeNoDaemon = probeCodexNoDaemon

func probeCodexNoDaemon(ctx context.Context, exe string, env []string) bool {
	return codexstart.ProbeNoDaemon(ctx, exe, env)
}

// ensureCodexNoSharedDaemon prevents Codex attaching to a shared/remote daemon
// while PERSONA_LAUNCH_EXEC_HOOK is active.
func ensureCodexNoSharedDaemon(ctx context.Context, exe string, argv, env []string) ([]string, error) {
	return codexstart.EnsureNoSharedDaemon(ctx, exe, argv, env, codexRunnerPorts())
}

// codexStartExecWithHook enforces the shared-daemon guard and runs the hook.
func codexStartExecWithHook(ctx context.Context, path string, argv, env, explicit []string) (string, []string, []string, sandbox.AgentStatus, error) {
	return codexstart.ExecWithHook(ctx, path, argv, env, explicit, codexRunnerPorts())
}

// withoutCodexDefaultModel removes UI placeholder model flags even for a legacy saved launcher.
func withoutCodexDefaultModel(argv []string) []string {
	return codexstart.WithoutDefaultModel(argv)
}

// codexRunnerPorts binds the node-owned process, sandbox, hook and environment
// boundaries the codexstart runner core calls. The runner entrypoints are
// package-level (the codex-start helper runs without a *Node), so the binder is
// a free function over the package-level node helpers.
func codexRunnerPorts() codexstart.RunnerPorts {
	return codexstart.RunnerPorts{
		StartProgram:           codexStartProgram,
		ShellProgram:           codexStartShellProgram,
		ShellFlag:              shellFlag,
		NativeScript:           codexNativeStartScript,
		OpGuardActive:          opGuardActive,
		OpGuardEnv:             withOpGuardEnv,
		OpGuardList:            opGuardEnvList,
		OpGuardCarrier:         func() string { return opGuardBinCarrierEnv },
		OpGuardBinDir:          opGuardBinDir,
		NodeDataDir:            nodeclient.DataDir,
		ModelSourceEnv:         modelSourceEnvironment,
		AdoptSourceHosts:       adoptSourceHosts,
		EnvNames:               envNames,
		CodexModelSource:       codexModelSource,
		GuardSymlinks:          guardCodexWritableSymlinks,
		IdentityDataDir:        identity.DataDir,
		InnerSandboxReason:     codexInnerReason,
		WrapAgent:              wrapAgent,
		HookConfigured:         launchhook.Configured,
		HookApply:              launchhook.Apply,
		HookEnvVar:             launchhook.EnvVar,
		ProbeNoDaemon:          codexProbeNoDaemonLeaf,
		CommandLineCheck:       codexStartCommandLine,
		HasReadOnlyNetworkArgs: codexHasReadOnlyNetworkArgs,
		HerdrNativeExecutable:  herdrCoreNativeExecutable,
		HerdrFallbackArgv:      herdrCoreFallbackArgv,
		AgentEnvName:           func() string { return herdrAgentEnv },
		Exec:                   osproc.Exec,
	}
}

func codexProbeNoDaemonLeaf(ctx context.Context, exe string, env []string) bool {
	return codexProbeNoDaemon(ctx, exe, env)
}
