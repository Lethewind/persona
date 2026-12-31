package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexwrapper"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// A prepared thread needs one turn/start. An ordinary CLI takes the prompt as
// one native argument through a private start file. Neither path types it.
// See docs/integrations/codex.md for the startup and recovery protocol.

// Fresh terminal starts wait for the composer or for the first message to appear in the thread:
// PERSONA_CODEX_START_WAIT, a positive Go duration such as "90s" or "4m" on the node.
var codexStartWait = codexstart.WaitFromEnv(logf)

// logf is the package-level node logger used by environment parsing helpers.
func logf(format string, args ...any) { log.Printf(format, args...) }

// codexArgv is how a Codex launcher runs: plain codex, or an alias's words; ok false when the launcher is not Codex's.
func (n *Node) codexArgv(launcher string) ([]string, bool) {
	words, ok := mprobe.DefaultDiscovery.CodexArgv(launcher)
	if ok {
		return words, true
	}
	if m, ok := n.managed.Launcher(launcher); ok && m.AgentType() == "codex" {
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
	if !mprobe.DefaultDiscovery.Loaded() && launcher != "claude" {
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
	if _, managed := n.managed.Launcher(launcher); managed {
		return nil
	}
	if _, ok := n.codexArgv(launcher); ok {
		return nil
	}
	var d proto.LauncherDetail
	if probe {
		d, _ = n.launcherProbeCached(ctx, launcher)
	} else {
		if cached, ok := mprobe.DefaultLauncherCache.FreshDetail(launcher, 10*time.Minute); ok {
			d = cached
		}
	}
	if d.Error != "" {
		return fmt.Errorf("launcher %q probe did not answer; refusing to start a session: %s", launcher, d.Error)
	}
	if d.Agent == "codex" {
		return refusal("codex_launcher", "启动器「"+launcher+"」是个跑 Codex 的 shell 函数：从手机新建 Codex 会话只支持 codex 本身和直接跑 codex 的 alias，换一个启动器再试。", nil)
	}
	return nil
}

// A managed launcher's -- can precede every caller argument. Defer injection until Launch has assembled its argv.
const codexBypassEnv = "PERSONA_CODEX_BYPASS_PERMISSIONS"

// codexBypassArgv is launcher's words argv with the flag that runs Codex without approvals or sandbox, for a start in
// bypassPermissions: a managed launcher whose own arguments end in "--" gets it through Launch (codexBypassEnv).
func (n *Node) codexBypassArgv(launcher string, argv []string) []string {
	if managed, ok := n.managed.Launcher(launcher); ok && len(argv) >= 3 && slices.Equal(argv[:3], []string{n.bin, "launch", launcher}) {
		// Only this wrapper executes managed Args; a same-name shell alias takes precedence.
		args := append(slices.Clone(managed.Args), argv[3:]...)
		if len(codexstart.BypassArgs(args, codexstart.ValueFlags)) == len(args) {
			return argv
		}
		if slices.Contains(managed.Args, "--") {
			return append([]string{codexBypassEnv + "=1"}, argv...)
		}
	}
	return codexstart.BypassArgs(argv, codexstart.ValueFlags)
}

// codexExecutionArgs is a Codex launcher's words argv running model execution e: its model in place of any the words
// name, and its effort, which as the purpose's explicit choice takes precedence over the launcher's defaults.
func codexExecutionArgs(argv []string, e modelExecution) []string {
	return codexstart.ExecutionArgs(argv, e.Model, e.Effort, e.ServiceTier, agentexec.WithoutModelArgs)
}

// startCodex owns the original command, pane and prepared thread until the
// first turn is confirmed. A switch retains ownership of its adopted pane.
func (n *Node) startCodex(ctx context.Context, launch host.Launcher, cwd, launcher string, argv []string, execution modelExecution, prompt, ws, tabName, mode string) (*proto.Session, error) {
	startedAt, remote, hookActive := time.Now(), codexOnRemote(argv), launchhook.Configured(os.Environ())
	doubt, script := n.codexWrapperDoubt(launcher, argv, false)
	if runtime.GOOS == "windows" && codexModeIsReadOnly(mode) && (remote || doubt != "") {
		return nil, fmt.Errorf("%s", i18n.T(i18n.From(ctx), "node-codex-start.readonly_remote"))
	}
	if hookActive && remote {
		return nil, fmt.Errorf("codex --remote connects to an external app-server and cannot run while %s is active", launchhook.EnvVar)
	}
	if err := codexwrapper.CodexWrapperStartRefusal(doubt, script, hookActive, codexModeIsReadOnly(mode) || execution.EnforceReadonly || execution.Visitor); err != nil {
		return nil, err
	}
	if execution.Source.Role == "" {
		execution.Source.Role = "task_agent"
	}
	execution.Source.Session = "" // a fresh Codex thread has no Persona session ID yet
	if execution.Model == "" && !remote && !codexstart.HasModelOrProfile(argv, codexstart.ValueFlags) {
		if codexHome, ok := codexstart.ConfigHomeForArgv(argv, n.home, n.codexHome()); ok {
			if err := validateCodexConfigModel(codexHome); err != nil {
				return nil, err
			}
		}
	}
	waiting := strings.TrimSpace(prompt) == ""
	if execution.Visitor {
		given := sessionassistant.NewIDFrom(ctx)
		if given == "" || waiting || codexOnRemote(argv) || !codexModeIsReadOnly(mode) || n.state == nil {
			return nil, nodekit.ErrVisitorMismatch
		}
		argv = codexstart.InsertBeforeDashDash(argv, agentexec.VisitorCodexArgs(n.bin, n.dir, given, false))
		// Discovery matches the first message. Distinguish even a simultaneous
		// owner start in the same directory with identical user text.
		prompt = "[Visitor task " + randHex(12) + "]\n" + prompt
	}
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
	if execution.Visitor {
		key += "\x00visitor"
	}
	if err := n.closeAbandonedCodex(ctx, key); err != nil {
		return nil, err
	}
	runs := n.codexOwnEffort(ctx, argv, codexPaneEnv(launch), cwd, execution)
	readOnly := codexModeIsReadOnly(mode) || execution.EnforceReadonly
	reason := n.readonlyReportsReasonOn(runtime.GOOS, launcher, argv, mode, execution.EnforceReadonly)
	if reason != "" && readOnly {
		n.logf("codex %s: local read-only reporting channel unavailable: %s", launcher, reason)
	}
	localReports := !execution.Visitor && reason == ""
	keep := false
	reportKeep := false
	var reportToken string
	if localReports {
		var err error
		if reportToken, err = n.issueReadonlyReports(); err != nil {
			return nil, err
		}
		defer func() {
			if !reportKeep {
				n.readonlyReports.Make().Revoke(reportToken)
			}
		}()
	}
	var prepared *codexPreparedThread
	// Read-only Windows tools authenticate against the local Codex process.
	// A prepared shared thread would put its tool descendants under a daemon.
	// When an external launch-exec hook is active, skip prepared shared threads for the same reason.
	dedicatedInstructions := execution.TaskInstructions != "" && slices.Contains(argv, codexTaskConfig(execution.TaskInstructions))
	// A visitor must start with its own process configuration, never a
	// thread prepared on the shared daemon.
	if execution.Visitor || execution.CodexEffortFallback == proto.CodexFallbackAnnounced {
		runs.Effort = execution.Effort
	} else if !hookActive && !(runtime.GOOS == "windows" && readOnly && !remote) && (clearingSession(ctx) != nil || execution.CompactHandoffID != "" || shouldPrepareCodexThread(argv, cwd, runs, dedicatedInstructions)) {
		var err error
		prepared, err = n.prepareCodexEffort(ctx, launch, argv, cwd, execution, reportToken)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			if prepared != nil {
				prepared.discard()
			}
			return nil, err
		}
		if prepared == nil && runs.Effort != "" && execution.CodexEffortFallback == proto.CodexFallbackNotify && !remote {
			return nil, refusal(proto.CodeCodexEffortTerminal, i18n.T(i18n.From(ctx), "assistant-tasks.codex_effort_terminal"), nil)
		}
	}
	if runtime.GOOS == "windows" {
		prompt = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(inertControls(prompt))
	}
	filePrompt := prompt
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
			argv = codexstart.InsertBeforeDashDash(argv, readonlyreport.Args(n.bin))
		}
		if n.codexOnSharedDaemon(argv) && !hookActive {
			home, _ := codexstart.ConfigHomeForArgv(argv, n.home, n.codexHome())
			if err := n.healCodexDaemonSocket(ctx, firstNonEmpty(home, n.codexHome())); err != nil {
				return nil, err // a new tab would only show Codex failing to connect after the startup wait
			}
		}
		if remote {
			// A launcher on an explicit app-server (--remote) sends no directory unless told one.
			argv = append(argv, "-C", cwd)
		}
	}
	deferPrompt := false
	if prepared == nil && !waiting {
		prompt, filePrompt, deferPrompt = codexstart.PlanPromptDelivery(runtime.GOOS, argv, prompt, inertControls)
	}
	// A prepared thread carries the token in its thread/start MCP config, not the TUI environment.
	fileReportToken := reportToken
	if prepared != nil {
		fileReportToken = ""
	}
	dir, err := os.MkdirTemp(n.dir, "codex-start-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) // codex-start removes the file once read; the directory goes when the start ends
	file := filepath.Join(dir, "start.json")
	owner, _ := launch.(interface{ Kind() string })
	isolateHooks := owner != nil && owner.Kind() == host.Orca
	b, _ := json.Marshal(codexStartFile{Visitor: execution.Visitor, Source: execution.Source, SourceHosts: modelswitch.SourceHostsFor(execution.Source), Argv: argv, Prompt: filePrompt, Agent: herdrAgentFor(launch, "codex"), IsolateHooks: isolateHooks, Dir: cwd, ReadonlyReportToken: fileReportToken})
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
	opening := n.panes.MarkStarting(pane) // no guessing a thread for it meanwhile (setAgentsAt)
	defer n.panes.EndStarting(opening)    // of the node that opened it: a review may hand the start to its successor
	began := time.Now()
	if err := n.settleShell(ctx, pane); err != nil { // the fresh shell at rest first (shellsettle.go, #2570)
		return nil, n.startTabFailed(ctx, launch, created, ws, anchor, err)
	}
	shells := n.startPaneShells(ctx, launch, created)
	cmd := n.agentStartCommand(localInvocation(n.bin, shellQuote)+" codex-start "+localShellQuote(file), shellQuote, shells...) // agentenv.go
	typed, err := n.runAgentCommand(ctx, launch, created, ws, anchor, cmd, shells...)                                           // typedstart.go
	if err != nil {
		if adoptedPane(ctx) != nil && filePrompt != "" && n.codexMessageMayHaveGone(ctx, pane, file) {
			return nil, modelswitch.UnconfirmedStart(err) // a switch's message may be in it (sessionexec/switchflow/move.go)
		}
		return nil, err
	}
	defer typed.done()
	exited := paneStartExit{file: file}
	var id string
	if prepared != nil || waiting || deferPrompt {
		err = n.waitCodexBox(ctx, pane, codexStartWait, &exited)
		if prepared != nil {
			id = prepared.raw
		} else if waiting && errors.Is(err, codexstart.ErrBoxLate) && clearingSession(ctx) == nil {
			// Codex runs but its box has not come up yet: the row all the same, and its tab stays. Nothing is queued in it
			// that could run later; the first message waits for the box itself (codexBoxFor).
			n.logf("codex %s: its input box did not come within %s; offering the row anyway", pane, codexStartWait)
			err = nil
		}
	} else {
		id, err = n.waitCodexThread(ctx, pane, cwd, prompt, began, &exited)
	}
	var review *codexstart.Review
	if errors.As(err, &review) && n.peer != nil && adoptedPane(ctx) == nil && !execution.Visitor && clearingSession(ctx) == nil {
		h, _, hostErr := n.paneHost(pane)
		if hostErr != nil {
			keep = true
			return nil, startreceipt.UnknownOutcome()
		}
		ref, _ := ctx.Value(startOwnerKey{}).(*startOwnerRef)
		var cancel context.CancelFunc
		ctx, cancel = codexstart.ReviewContext(ctx, n.peer, ref != nil && n.handsOn != nil)
		defer cancel()
		p := codexstart.ReviewPorts{Host: h, Created: created, Session: anchor, RawThread: id, CardID: randHex(16), Wait: n.codexStartWait(pane, codexStartPoll, codexStartWait),
			Ask: n.askCodexReview, Connected: func() bool { return n.reviewSeat().connected() },
			Owners: func() map[string]string { return n.codexHeldThreads().owner }, MatchesThread: n.codexSessionMatchesThread}
		id, err = review.Wait(ctx, p, cwd, filePrompt, began)
		if err != nil && review.Uncertain(filePrompt != "") {
			keep = true
			return nil, failure(proto.CodeStartOutcomeUnknown, i18n.T(i18n.From(ctx), "node-codex-start.review_unknown"), map[string]any{"delivered": deliveredUnknown})
		}
		if err == nil {
			startedAt = time.Now()
			if seat := n.reviewSeat(); ref != nil && seat.connected() && seat != (reviewSeat{n}) {
				claimed := prepared == nil && id != ""
				if claimed {
					defer n.panes.Unclaim(id)
				}
				next, err := seat.takeStart(ref, pane, id, claimed)
				if err != nil {
					return nil, err
				}
				n = next
			}
		}
	}
	var promptSent bool
	if err == nil && deferPrompt {
		id, promptSent, err = codexstart.DeliverDeferredStart(ctx, pane, cwd, prompt, startedAt, began, n.codexFirstInputPorts(ctx, 0),
			n.codexStartWait(pane, n.readinessPoll(), codexStartWait, &exited))
	}
	if err != nil {
		shown := codexstart.FailureScreen(ctx, pane, isCodexHooksReviewRefusal(err), n.readPane)
		// Preserve the self-deleting start script and the pane at the failure before cleanup can close it (#21297).
		scriptName, scriptContent := typed.preserveScript()
		n.saveStartEvidence(startEvidenceRecord{
			Engine: "Codex", Pane: pane, Workspace: ws, Cwd: cwd, Launcher: launcher,
			Code: rpcCode(err), Error: err.Error(),
		}, scriptName, scriptContent, shown)
		if adoptedPane(ctx) != nil && (filePrompt != "" && n.codexMessageMayHaveGone(ctx, pane, file) || promptSent) {
			// A switch's message (sessionexec/switchflow/move.go) may be in the Codex the line started: no other start may get it too.
			return nil, modelswitch.UnconfirmedStart(fmt.Errorf("%v\n%s", err, lastLines(shown, 12)))
		}
		var cleanupErr error
		// A pane it did not open (a switch from Claude Code, sessionexec/switchflow/move.go) is the user's terminal and is never
		// closed: the switch quits what the start left in it (switchflow.Terminal.Clear).
		if adoptedPane(ctx) == nil {
			start := codexAbandonedStart{launch: launch, created: created, workspace: ws}
			if prepared == nil {
				identify, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				start.session = n.failedCodexSession(identify, pane, began)
				cancel()
			}
			if cleanupErr = n.dropCodexStart(ctx, key, start, prepared); cleanupErr == nil {
				prepared = nil
			}
		}
		if prepared != nil {
			prepared.path = "" // the pane may still be using it
		}
		return nil, codexstart.StartFailure(err, cleanupErr, lastLines(shown, 12))
	}
	if waiting && prepared == nil {
		s := n.openCodexWait(ctx, pane, cwd, launcher, mode, execution, began, reportToken)
		keep, reportKeep = true, true
		if readOnly && !execution.Visitor && readonlyreport.SupportedPlatform(runtime.GOOS) {
			readonlyreport.RecordStartChannel(ctx, reportToken != "" && n.readonlyReports.Make().Verified(reportToken))
		}
		return s, nil
	}
	if prepared != nil {
		id = prepared.public
	} else {
		defer n.panes.Unclaim(id)
	}
	if execution.Visitor && !n.state.ReserveVisitor(id, recordwire.VisitorStart{Launcher: launcher, Cwd: cwd}) {
		return nil, n.startTabFailed(ctx, launch, created, ws, "", nodekit.ErrVisitorMismatch)
	}
	n.bindPaneSeen(pane, id, time.Now)
	n.namePersonaTab(ctx, pane, id) // the tab was marked before the thread was known (personatab.go)
	n.state.StartCodex(id, n.resolveAlias, startPlaceOf(ctx, launch, pane, id), launcher, cwd, execution.terminal(), execution.Source, codexStartFacts(mode, execution, began, dedicatedInstructions))
	n.panes.BindGrant(n.paneGrants(), reportToken, pane, id, 0)
	reportKeep = reportToken != "" && prepared == nil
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
			if review != nil {
				if n != prepared.server.n {
					previous := prepared.server.spec
					prepared.server = n.readyStartRemote(previous.Home, previous.Endpoint)
				}
				if prepared.server == nil || codexstart.HasTurn(prepared.raw, prepared.server.wire.Call) || !review.Ready(ctx) {
					return nil, startreceipt.UnknownOutcome()
				}
			}
			if err := prepared.sendFirst(ctx, prompt, startedAt); err != nil {
				return nil, n.firstMessageFailed(ctx, key, codexAbandonedStart{launch: launch, created: created, workspace: ws, session: prepared.public, thread: prepared}, prepared, err)
			}
		}
		// Commit the grant only after every prepared-start check and first send succeeds; failures revoke.
		reportKeep = reportToken != ""
		if reportKeep {
			n.readonlyReports.Make().MarkVerified(reportToken)
		}
	}
	if readOnly && !execution.Visitor && readonlyreport.SupportedPlatform(runtime.GOOS) {
		readonlyreport.RecordStartChannel(ctx, reportKeep && (prepared != nil || n.readonlyReports.Make().Verified(reportToken)))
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

// codexScriptRemote reports whether launcher (or an absolute script path in argv) is a
// wrapper script that passes remote flags or contains an invocation that cannot be statically audited.
func (n *Node) codexScriptRemote(launcher string, argv []string) bool {
	doubt, _ := n.codexWrapperDoubt(launcher, argv, false)
	return doubt != ""
}

func (n *Node) codexWrapperDoubt(launcher string, argv []string, readOnly bool) (reason, where string) {
	if _, managed := n.managed.Launcher(launcher); managed {
		return "", ""
	}
	return codexwrapper.CodexWrapperDoubt(launcher, argv, n.bin, n.home, scriptMaxSize, readOnly, codexdiscovery.IsCLIExecutable,
		func(p string) (bool, bool, bool, bool) { return codexScriptStaticAudit(p, n.home) },
		n.codexScriptProgram, mprobe.DefaultDiscovery.ScriptPath(launcher), n.codexCanonicalBin())
}

func (n *Node) codexScriptProgram(path string) (string, string, bool) {
	sp, err := scriptProbeIn(path, n.home, nil)
	return sp.Agent, sp.Program, err == nil
}

// waitCodexThread matches the CLI argument against a fresh rollout in the launch directory.
func (n *Node) waitCodexThread(ctx context.Context, pane, cwd, prompt string, began time.Time, exit ...*paneStartExit) (string, error) {
	return n.codexStartWait(pane, n.readinessPoll(), codexStartWait, exit...).Thread(ctx, cwd, prompt, began)
}

// codexStartWait looks at pane, the terminal a start opened, every poll until limit.
func (n *Node) codexStartWait(pane string, poll, limit time.Duration, exit ...*paneStartExit) codexstart.Wait {
	return codexstart.NewWait(codexStartTerminal{n: n, pane: pane, exit: exit}, poll, limit, codexDialogPause)
}

// codexStartTerminal is the terminal one start opened (codexstart.Terminal).
type codexStartTerminal struct {
	n    *Node
	pane string
	exit []*paneStartExit
}

func (t codexStartTerminal) Read(ctx context.Context) (string, error) {
	return t.n.readPane(ctx, t.pane, "visible", screen.DialogLines)
}

func (t codexStartTerminal) SendKeys(ctx context.Context, keys ...string) error {
	return t.n.sendKeys(ctx, t.pane, keys...)
}

func (t codexStartTerminal) Failure(ctx context.Context, text string) error {
	return t.n.codexStartupFailure(ctx, t.pane, text, t.exit)
}

func (t codexStartTerminal) RunsCodex(ctx context.Context) bool {
	agent, err := t.n.paneAgent(ctx, t.pane)
	return err == nil && agent != nil && agent.Agent == "codex"
}

func (t codexStartTerminal) Threads() iter.Seq[codexask.LazyThread] {
	return t.n.recentCodexThreads(t.pane)
}

func (t codexStartTerminal) Claim(thread string) bool { return t.n.panes.Claim(t.pane, thread) }

func isCodexHooksReviewRefusal(err error) bool {
	var coded *rpc.Error
	return errors.As(err, &coded) && coded.Code == proto.CodeAgentStartStalled && rawMap(coded.Data)["reason"] == proto.StartReasonHooksReview
}

// codexThreadStart is when a rollout's thread began (its session_meta) and the text of its first user message ("" when
// there is none yet). The scanner core lives in codexstart; the node binds its
// zstd-aware rollout opener.
func codexThreadStart(path string) (time.Time, string) {
	return codexstart.ThreadStart(path, codexRolloutReader)
}

// codexStartError starts what `personad codex-start` prints when it cannot run the launcher. What it prints after
// codexstart.StartNotePrefix is never read as a failure, since the Codex it then runs has the message.
const codexStartError = codexstart.StartErrorPrefix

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

// claimWait bounds how long codex-start tries again a claim another program holds up; claimRename renames and
// claimRetryable tells such a refusal (claimBusy), variables so a test can hold a claim up.
var (
	claimWait      = 2 * time.Second
	claimRename    = os.Rename
	claimRetryable = codextakeover.ClaimBusy
)

// claimCodexStartFile takes codex-start's file at path: renamed away first, then read and removed. A file the node
// withdrew first is gone: an error, and nothing of it runs.
func claimCodexStartFile(path string) ([]byte, error) {
	return codexstart.ClaimStartFile(path, codexstart.NewClaimPorts(claimRename, claimRetryable, claimWait))
}

// runStartFile changes this process into what f starts: each step changes one launch, and the last replaces the process.
func runStartFile(f codexStartFile, isCodex bool) error {
	l, err := codexstart.Enter(f, isCodex, herdrAgentEnv)
	if err != nil {
		return err
	}
	if f.Source.Role != "" {
		bin, _ := os.Executable()
		l.SetEnv(modelswitch.ModelSourceEnvironment(f.Source, bin)...)
		if hosts := modelswitch.AdoptSourceHosts(f.SourceHosts); hosts != "" {
			l.SetEnv(hosts)
		}
	}
	if err := l.TakeAssignments(); err != nil {
		return err
	}
	if dir := nodeclient.DataDir(); secgate.OpGuardActive(dir) {
		l.Guard(func(env []string) []string { return secgate.WithOpGuardEnv(env, dir) },
			append(secgate.OpGuardEnvList(dir), secgate.OpGuardBinCarrierEnv+"="+secgate.OpGuardBinDir(dir))...)
	}
	shell := codexLoginShell()
	if err := l.Resolve(shell, herdrCoreNativeExecutable); err != nil {
		return err
	}
	l.KeepOwnProcess(func(argv []string) bool { return codex.HasReadOnlyNetworkArgs(argv, codexstart.ValueFlags) })
	l.TakeSource(modelswitch.CodexModelSource)
	if err := l.AddMessage(guardCodexWritableSymlinks); err != nil {
		return err
	}
	path, argv, env, err := l.Command(shell, codexBoundary{}, codexstart.CheckCommandLine, herdrCoreFallbackArgv)
	if err != nil {
		return err
	}
	return osproc.Exec(path, argv, env)
}

func codexLoginShell() codexstart.LoginShell {
	return codexstart.NewLoginShell(codexStartShellProgram(), shellFlag, secgate.OpGuardShellRestorePathSnippet)
}

// codexBoundary starts a stock Codex inside the launch-exec hook or the agent sandbox (codexstart.Boundary).
type codexBoundary struct{}

func (codexBoundary) HookVar(env []string) string {
	if launchhook.Configured(env) {
		return launchhook.EnvVar
	}
	return ""
}

func (codexBoundary) Hook(ctx context.Context, exe string, argv, env []string) (string, []string, []string, bool, error) {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	return launchhook.Apply(ctx, "codex-start", "codex", "", exe, argv, env, cwd, home, identity.DataDir(home))
}

func (codexBoundary) Sandbox(argv, run, env []string) ([]string, []string, sandbox.AgentStatus) {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	inner := func() *sandbox.StatusReason { return codexInnerReason(argv, env, cwd, home) }
	return wrapAgent("codex-start", home, identity.DataDir(home), cwd, nil, inner, run, env,
		func(format string, a ...any) { codexstart.StartNotef(os.Stderr, format, a...) })
}
