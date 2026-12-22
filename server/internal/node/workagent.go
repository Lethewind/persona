package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// Work agents (docs/integrations/launchers.md "Work agents"): pi, the Cursor CLI (cursor-agent) and the Antigravity
// CLI (agy). They are Agents the user works with, started in a herdr pane the way Claude and Codex are, with a model
// the start names (`--model`) and a first message. agy also takes an explicit `--effort` and its start's permission
// mode (agyModeFlags), Allow all when the start names none. The mode is fixed at the start: the apps cannot switch it
// in the pane (session.modes is refused), and ultracode is unsupported. The first message is never typed into the pane.
// pi's goes through its Persona extension (session.send); cursor-agent's and agy's go through herdr's agent.prompt,
// which only reaches an agent herdr detects.

const (
	cursorAgent             = "cursor"
	agyAgent                = "agy"
	workAgentPaneLockPrefix = "run-agent-in-pane:"
	// agyRemoteCLILauncher runs the interactive Antigravity CLI with `--remote-agent` in a herdr pane: the
	// conversations run in a hosted remote project (agy's own default; a wrapper or alias names another with --project).
	// It is not the ACP companion's `agy-remote` launcher (integrations/antigravity/lib/remote-agent.js), which stays
	// fail-closed until `agy acp` takes --remote-agent; the two never share a name, a process or a config directory.
	agyRemoteCLILauncher    = "agy-remote-cli"
	agyRemoteCLIDisplayName = "Antigravity CLI (remote)"
	agyRemoteAgentFlag      = "--remote-agent"
)

// isAgyRemoteCLIRow: l is the node's own agy-remote-cli row (mergeLaunchers), not a launcher of the user's that took
// the name. Only that row is turned into `agy --remote-agent`.
func isAgyRemoteCLIRow(l proto.Launcher) bool {
	return l.Name == agyRemoteCLILauncher && l.Agent == agyAgent && l.Source == "zshrc" && l.RemoteAgent &&
		l.DisplayName == agyRemoteCLIDisplayName
}

// isAgyRemoteCLI: name runs as the built-in remote row. Never for a managed or external launcher of that name, nor
// when the listed row of that name is the user's own. Before the first listing (a herdr resume right after the node
// started) a pane line (discover) reads the list first, so a user's own launcher of that name keeps its words; when
// the list cannot be read, the name is the built-in row's, the only one Persona lists by default.
func (n *Node) isAgyRemoteCLI(name string, discover bool) bool {
	if name != agyRemoteCLILauncher || proto.IsExternalLauncher(name) {
		return false
	}
	if _, ok := n.managedLauncher(name); ok {
		return false
	}
	launcherCache.Lock()
	list := launcherCache.list
	launcherCache.Unlock()
	if list == nil {
		if !discover {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		read, err := n.launchers(ctx)
		if err != nil {
			return true
		}
		list = read
	}
	return slices.ContainsFunc(list, isAgyRemoteCLIRow)
}

// launcherRemoteAgent: the listed launcher name runs agy on remote agents (proto.Launcher.RemoteAgent). A launcher
// managed in Persona is listed by the hub, not this discovery, and is never one, whatever a row of its name says.
func (n *Node) launcherRemoteAgent(name string) bool {
	if _, ok := n.managedLauncher(name); ok {
		return false
	}
	launcherCache.Lock()
	defer launcherCache.Unlock()
	return slices.ContainsFunc(launcherCache.list, func(l proto.Launcher) bool { return l.Name == name && l.RemoteAgent })
}

// agyPaneLauncherQ is what an agy pane's start and herdr resume line begins with: `agy --remote-agent` for the
// built-in remote row, else the launcher's own command (launcherCommandQ). The row is no command of its own, so model
// lists and sign-in checks run plain agy for it (launcherCommandQ); agy 1.5.22 lists the same models either way.
func (n *Node) agyPaneLauncherQ(name string, q func(string) string) string {
	if n.isAgyRemoteCLI(name, true) {
		return agyAgent + " " + agyRemoteAgentFlag
	}
	return n.launcherCommandQ(name, q)
}

var agyRemoteProjectRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// workAgent is one such agent: its herdr name, and the program a start types when the launcher is the agent itself.
// The closed family rule lives in agentexec so the start path and the read-only resolver share one classification.
func workAgent(kind string) (herdrName, program string, ok bool) {
	w, ok := agentexec.WorkAgentForFamily(agentexec.Family(kind))
	return string(w.Herdr), w.Program, ok
}

// workAgentKind is the work agent a launcher starts: the agent the hub named, else the launcher's own name when that
// name is the agent (pi, cursor, agy). "" for a launcher that starts Claude, Codex or another agent.
func workAgentKind(launcher, agentType string) string {
	if _, _, ok := workAgent(agentType); ok {
		return agentType
	}
	if agentType == "" {
		if _, _, ok := workAgent(launcher); ok {
			return launcher
		}
	}
	return ""
}

// workAgentCommand is what a start types into the pane: the launcher (the program, for the agent's own name) with the
// model when one was picked, and for agy the effort when picked and the flags of its permission mode (agyModeFlags).
// The first message is delivered once the agent is up.
// pi also gets --approve: in a directory with project-local resources (.agents/, AGENTS.md, .pi/) it otherwise stops at
// its Trust prompt, which nobody at the pane answers, and the start is abandoned (#9462). The flag trusts the directory
// the start chose for this run only; it writes nothing to ~/.pi/agent/trust.json, so a pi the user runs keeps asking.
func workAgentCommand(launcher, program, model, effort, mode string) string {
	return workAgentCommandWithSettings(launcher, program, model, effort, mode, "")
}

func workAgentCommandWithSettings(launcher, program, model, effort, mode, settingsJSON string) string {
	// The command/mode rules are the shared pure agentexec policy; the node
	// injects its login-shell-aware quoting.
	return agentexec.WorkAgentCommand(launcher, program, model, effort, mode, settingsJSON, localShellQuote)
}

// A suffixed model is a concrete native variant. Select the sibling variant
// for an explicit effort so the two CLI options agree, including on restore.
func agyEffortModel(model, effort string) string {
	resolved, _ := proto.ResolveEffortVariantModel(model, effort)
	return resolved
}

func (n *Node) agyPaneStartModel(ctx context.Context, launcher, model, effort string) (string, error) {
	model = strings.TrimSpace(model)
	effort = strings.TrimSpace(effort)
	if model == "" && effort != "" && !shellLauncherNames()[launcher] {
		if managed, ok := n.managedLauncher(launcher); ok {
			model = strings.TrimSpace(managed.Model)
		}
	}
	if model == "" {
		return model, nil
	}
	_, suffix, hasSuffix := proto.SplitModelEffortSuffix(proto.TrimModelWindow(model))
	verify := hasSuffix && effort != "" && !strings.EqualFold(effort, "auto") && !strings.EqualFold(suffix, effort)
	rows := n.agyCatalogModels(launcher)
	if verify || len(rows) == 0 && !hasSuffix {
		catalog, err := n.launcherModels(ctx, launcher, agyAgent, false)
		if err != nil && verify {
			return "", fmt.Errorf("verify Antigravity model %q at effort %q: %w", model, effort, err)
		}
		rows = catalog.Models
	}
	match := proto.ResolveCatalogModelEffort(rows, model, effort, proto.CatalogResolveOptions{AllowDefaultEffort: true})
	if match.Matched {
		return match.ConcreteModel, nil
	}
	if verify || match.EffortUnsupported {
		return "", fmt.Errorf("Antigravity model %q does not offer effort %q", model, effort)
	}
	return model, nil
}

// cursorPaneStartModel resolves a folded Cursor model row and optional effort into the concrete `--model` ID
// `cursor-agent` accepts, while passing direct concrete IDs through unchanged.
func (n *Node) cursorPaneStartModel(ctx context.Context, launcher, model, effort string) (string, error) {
	if model == "" {
		return "", nil
	}
	name := cmp.Or(launcher, cursorAgent)
	key := n.home + "\x00" + name + "\x00" + cursorAgent + "\x00" + n.catalogFingerprint(name)
	launcherModelsCache.Lock()
	cached, ok := launcherModelsCache.got[key]
	launcherModelsCache.Unlock()
	if !ok {
		c, err := n.launcherModels(ctx, name, cursorAgent, false)
		if err != nil {
			if effort == "" {
				return model, nil
			}
			return "", fmt.Errorf("verify Cursor model %q at effort %q: %w", model, effort, err)
		}
		cached = c
	}
	for _, m := range cached.Models {
		if m.ID != model || (len(m.EffortOptions) == 0 && len(m.EffortModels) == 0) {
			continue
		}
		want := cmp.Or(effort, m.DefaultEffort)
		if concrete := cursorEffortModel(m, want); concrete != "" {
			return concrete, nil
		}
		if effort != "" {
			return "", fmt.Errorf("Cursor model %q does not offer effort %q", model, effort)
		}
		for _, level := range []string{"high", "medium", "xhigh", "max", "low", "minimal", "none"} {
			if concrete := cursorEffortModel(m, level); concrete != "" {
				return concrete, nil
			}
		}
	}
	return model, nil
}

func cursorEffortModel(m proto.AgentModel, level string) string {
	if level == "" {
		return ""
	}
	for _, opt := range m.EffortOptions {
		if string(opt.ID) == level && opt.Model != "" {
			return opt.Model
		}
	}
	return m.EffortModels[level]
}

// cursorProgram is the Cursor CLI's program, as a start types it. The literal's
// single source is the shared interactive rule in agentexec.
const cursorProgram = agentexec.CursorProgram

// cursorStartMode is the permission mode a Cursor start runs in: the one it names, else Allow all, as Persona starts
// Claude Code and agy.
func cursorStartMode(mode string) string { return cmp.Or(mode, proto.ModeBypass) }

// cursorModeFlags are cursor-agent's own flags for a permission mode (cursor-agent --help): Allow all is --force (Run
// Everything), read-only is --mode plan (it writes nothing in the workspace and ends at its own "Ready to build?"
// question, as Claude Code's plan mode does). Any other mode keeps Cursor's own approvals and allowlist, whose
// questions reach the phone as cards (cursorask.go). Every start also gets --trust (workAgentCommandWithSettings):
// nobody at the pane answers the workspace trust question, as pi's --approve.
func cursorModeFlags(mode string) string { return agentexec.CursorModeFlags(mode) }

// agyStartMode is the permission mode an agy start runs in: the one it names, else Allow all, as Persona starts Claude
// Code. A new terminal start with plan runs --mode plan unless EnforceReadonly is requested or the launcher conflicts.
func agyStartMode(mode string) string { return cmp.Or(mode, proto.ModeBypass) }

// agyAutoModeUnavailable reports whether this node's connected Antigravity runtime has advertised a restricted
// permission_modes set that omits "auto".
func (n *Node) agyAutoModeUnavailable(launcher string) bool {
	if n.runtimes == nil {
		return false
	}
	name := cmp.Or(launcher, agyAgent)
	h := n.runtimes.launcherRuntime(name)
	if h == nil && name != agyAgent {
		h = n.runtimes.launcherRuntime(agyAgent)
	}
	if h == nil {
		return false
	}
	l, ok := h.launcherNamed(name)
	if !ok && name != agyAgent {
		l, ok = h.launcherNamed(agyAgent)
	}
	return ok && l.PermissionModes != 0 && !slices.Contains(l.PermissionModes.List(), "auto")
}

// agyModeFlags are agy's own flags for a permission mode (agy --help: --dangerously-skip-permissions, --mode
// accept-edits|auto|plan). default is agy's own approval, and "" (a record from before modes were kept) is no flag.
func agyModeFlags(mode string) string { return agentexec.AgyModeFlags(mode) }

// workAgentResume is how herdr resumes one Persona started: the same command with the session it was, when the agent
// has a session id Persona can hand back. Pi uses the session file reported by herdr's pi integration. Agy uses a
// verified native conversation ID when available. Cursor uses `--resume <uuid>` once linked to a native conversation
// (`cursor-cli-<uuid>` or `<uuid>`). Without a linked conversation, agy and Cursor start fresh.
func workAgentResume(kind, cmd, id string) string {
	if kind == piAgent && id != "" {
		return cmd + " --session " + dquote(id)
	}
	if kind == agyAgent && uuidRe.MatchString(id) {
		return cmd + " --conversation " + id
	}
	if kind == cursorAgent {
		if native, ok := cursor.ECursorNativeID(id); ok {
			return cmd + " --resume " + native
		}
		if cursor.ECursorUUID.MatchString(id) {
			return cmd + " --resume " + strings.ToLower(id)
		}
	}
	return cmd
}

// startWorkAgent opens a tab in ws and runs the work agent there, then delivers the first message: to pi through the
// extension that lists the session (finishPiStart), to cursor-agent and agy through herdr's agent.prompt once herdr
// reports the agent, checked until the agent takes it (workAgentFirst). A pi whose extension never lists the session is
// quit; its tab stays at the shell, and typing the message into pi is refused.
func (n *Node) startWorkAgent(ctx context.Context, launch host.Launcher, cwd, launcher, kind, model, effort, mode, prompt, ws, tabName string) (*proto.Session, error) {
	return n.startWorkAgentWithResume(ctx, launch, cwd, launcher, kind, model, effort, mode, prompt, ws, tabName, "")
}

// startWorkAgentWithResume is startWorkAgent with an optional native Antigravity conversation UUID to resume
// (`agy --conversation <uuid>`), used when switching back to a parked Antigravity stretch (engine_switch.go).
func (n *Node) startWorkAgentWithResume(ctx context.Context, launch host.Launcher, cwd, launcher, kind, model, effort, mode, prompt, ws, tabName, resumeConv string) (*proto.Session, error) {
	return n.startWorkAgentWithConfig(ctx, launch, cwd, launcher, kind, model, effort, mode, prompt, ws, tabName, resumeConv, nil)
}

func (n *Node) startWorkAgentWithConfig(ctx context.Context, launch host.Launcher, cwd, launcher, kind, model, effort, mode, prompt, ws, tabName, resumeConv string, orch *proto.OrchestratorConfig) (*proto.Session, error) {
	herdrName, program, ok := workAgent(kind)
	if !ok {
		return nil, unsupportedAgentTypeError(kind)
	}
	if err := orch.Validate(); err != nil {
		return nil, refusal("invalid_orchestrator_model", err.Error(), nil)
	}
	settingsJSON := ""
	autoDegraded := false
	if kind == agyAgent {
		var err error
		model, err = n.agyPaneStartModel(ctx, launcher, model, effort)
		if err != nil {
			return nil, err
		}
		if orchNorm := orch.Normalized(); orchNorm != nil {
			if model != "" && !proto.IsOrchestratorModelID(model) {
				return nil, refusal("orchestrator_requires_orchestrator_model", "Orchestrator planner and executor settings require an Orchestrator model", nil)
			}
			var catalogModels []proto.AgentModel
			if c, err := n.launcherModels(ctx, launcher, agyAgent, false); err == nil {
				catalogModels = c.Models
			} else if c, ok := n.agyRuntimeModels(); ok {
				catalogModels = c.Models
			}
			_, _, provider, _ := n.agyManagedChannel(ctx, launcher)
			settingsJSON = agyLaunchSettingsJSON(provider, orchNorm, catalogModels)
		}
		mode = agyStartMode(mode)
		if mode == "auto" && n.agyAutoModeUnavailable(launcher) {
			mode = proto.ModeBypass
			autoDegraded = true
		}
		n.ensureAgyHooksForLaunch() // agyhooks.go (#13950): ensure hooks exist before agy starts
	} else {
		if !orch.Empty() {
			return nil, fmt.Errorf("orchestrator settings are only supported for Antigravity starts")
		}
		if kind == cursorAgent {
			var err error
			model, err = n.cursorPaneStartModel(ctx, launcher, model, effort)
			if err != nil {
				return nil, err
			}
			mode = cmp.Or(mode, n.cursorDefaultPermissionMode())
			n.ensureCursorHooksForLaunch() // cursorhooks.go: the pane reports its conversation from the first event
		} else {
			mode = ""
		}
		effort = ""
	}
	created, err := n.newTab(ctx, launch, cwd, ws, tabName, "")
	if err != nil {
		return nil, err
	}
	pane := created.Pane.String()
	if adoptedPane(ctx) == nil {
		// Keep another start from taking this pane while its command or cleanup is still in flight. The adopted caller
		// holds the same lock (runAgentInPane); acquiring it again here would deadlock.
		unlock := n.execution().Writes().Take(workAgentPaneLockPrefix + pane)
		defer unlock()
		// The tab may have been claimed or adopted before the lock was acquired. Recheck instead of typing over its agent,
		// using only this pane's host: a successful answer from another host cannot prove this pane is empty.
		h := n.hosts.Get(host.ParsePane(pane).Kind)
		if h == nil {
			return nil, fmt.Errorf("host %s is unavailable", host.ParsePane(pane).Kind)
		}
		if err := n.refreshHosts(ctx, h); err != nil {
			return nil, err
		}
		if id := n.sessionOfPane(pane); id != "" {
			return nil, fmt.Errorf("pane %s already runs agent session %s", pane, id)
		}
	}
	if err := n.settleShell(ctx, pane); err != nil { // the fresh shell at rest first (shellsettle.go, #2570)
		return nil, err
	}
	if kind == cursorAgent {
		n.noteCursorLaunch(pane, cwd, time.Now()) // before the command: only what this Cursor reports counts (cursor_pane.go)
	}
	shells := n.startPaneShells(ctx, launch, created)
	command := launcher
	if kind == agyAgent {
		command = n.agyPaneLauncherQ(launcher, localShellQuote)
	}
	rawCmd := workAgentCommandWithSettings(command, program, model, effort, mode, settingsJSON)
	if kind == agyAgent && uuidRe.MatchString(resumeConv) {
		n.mu.Lock()
		n.removeAgyClearedLocked(pane, resumeConv)
		n.mu.Unlock()
		rawCmd = workAgentResume(agyAgent, rawCmd, resumeConv)
	}
	cmd := withHerdrAgent(typedHerdrAgent(launch, herdrName, shells...), rawCmd)
	cmd = n.workAgentStartCommand(ctx, launch, kind, command, cmd, shells...)
	if cdFirst(ctx) {
		cmd = cdThen(cwd, cmd, shells...)
	}
	if kind == agyAgent {
		// Mark this pane before typing agy so its immediate MCP initialize/tools/list sees Persona ownership (#36744).
		defer n.agyStarting.Begin(pane)()
	}
	// The command goes through the start file, so a line break in it cannot meet a shell that runs each line on its
	// own (typedstart.go).
	typed, err := n.typeStartMode(ctx, launch, created, ws, "", cmd, false, shells...)
	if err != nil {
		if typed == nil {
			return nil, err
		}
		typed.done()
		return nil, n.abandonStart(ctx, created, kind, err)
	}
	done := typed.done
	defer done()
	if kind == piAgent {
		return n.finishPiStart(ctx, launch, created, cwd, launcher, model, prompt, done)
	}
	exited := &paneStartExit{file: typed.path}
	var welcome agyWelcomeWatch
	id, agent, err := n.waitWorkAgent(ctx, pane, herdrName, exited, &welcome)
	if err != nil {
		done()
		if rpcCode(err) == proto.CodeAgyStartTimeout {
			// The bound expired after the fresh tab's command was typed and no agent registered. This is a definitive
			// post-dispatch failure with no in-tab remedy (not a shell question or a stalled screen someone answers):
			// apply the default failed-start tab policy (startTabFailed) and close the fresh tab, releasing the backend
			// workspace launch receipt on confirmed close. Leaving it open would let a retry open a second agy tab
			// beside the abandoned one (#24107 review). The coded refusal with its reason and pane tail is returned
			// unchanged; a pane the user adopted is left untouched by the close policy.
			return nil, n.startTabFailed(ctx, launch, created, ws, "", err)
		}
		return nil, n.abandonStart(ctx, created, kind, err)
	}
	if kind == agyAgent {
		// In a folder agy has not trusted (a new worktree), its trust dialog holds the input box (agytrust.go, #11424).
		if err := n.agyTrustFolder(ctx, pane, exited, &welcome); err != nil {
			done()
			return nil, n.abandonStart(ctx, created, kind, err)
		}
	}
	n.noteWorkAgent(ctx, launch, pane, id, cwd, launcher, kind, model, effort, mode, promptTitle(prompt))
	if autoDegraded {
		n.setAutoDegraded(id, true)
	}
	if prompt != "" {
		if herdrName == cursorAgent {
			n.waitCursorReady(ctx, pane) // its input box first (workagent_first.go)
		}
		// Typed once, then checked in the background until the agent is seen taking it (workagent_first.go, #11345).
		if err := n.workAgentFirst(ctx, pane, id, herdrName, prompt); err != nil {
			if _, ok := engineHistoryOf(ctx); ok && !maybeDelivered(err) {
				n.state.setEngineHistory(id, nil)
			}
			return nil, fmt.Errorf("send first message: %w", err)
		}
	}
	session := n.sessionFor(id, agent)
	session.Agent = herdrName
	if autoDegraded {
		session.AutoDegraded = true
	}
	return session, nil
}

// A resident terminal server has its own environment. The plain CLI gets the
// companion's validated system default only in a private POSIX start script.
// Never copy node credentials into the pane, persist a proxy in a resume line,
// or replace a managed command, shell function or alias with a direct exec.
func (n *Node) workAgentStartCommand(ctx context.Context, launch host.Launcher, kind, command, cmd string, shells ...string) string {
	prepare := func(line string) string { return n.agentStartCommand(line, localShellQuote, shells...) }
	if kind != agyAgent || command != agyAgent || !n.typesStartFile(launch, shells...) || !takesAssign(shells...) {
		return prepare(cmd)
	}
	for _, sh := range shells {
		if strings.TrimPrefix(filepath.Base(sh), "-") == "fish" {
			return prepare(cmd)
		}
	}
	return netdiag.PaneProxyCommand(command, cmd, detectSystemProxy(ctx), prepare)
}

// finishPiStart waits for the extension in the pi just started to list its session, then sends the first message
// through it. The agent is quit and its tab is kept when the extension never lists it: the message is not typed into pi.
func (n *Node) finishPiStart(ctx context.Context, launch host.Launcher, created *host.Created, cwd, launcher, model, prompt string, done func()) (*proto.Session, error) {
	pane := created.Pane.String()
	deadline := time.Now().Add(piResumeWait)
	for {
		if id := n.runtimes.sessionInPane(pane, n.ownPane); id != "" {
			if err := n.refreshHosts(ctx); err != nil {
				return nil, err
			}
			n.noteWorkAgent(ctx, launch, pane, id, cwd, launcher, piAgent, model, "", "")
			if prompt != "" {
				if err := n.sendToPi(ctx, id, prompt); err != nil {
					return nil, fmt.Errorf("send first message: %w", err)
				}
			}
			a, _ := n.agent(id)
			if a.Agent == "" {
				a = host.Agent{Agent: piAgent, PaneID: pane}
			}
			session := n.sessionFor(id, a)
			session.Agent = piAgent
			return session, nil
		}
		if time.Now().After(deadline) {
			screen, _ := n.readPane(ctx, pane, "recent-unwrapped", 30)
			err := refusal("pi_no_extension", fmt.Sprintf("pi 起来了，但 %d 秒内没有 Persona 扩展报这个会话，首条消息没有发送。装上扩展（pi install）再开。\n%s",
				int(piResumeWait.Seconds()), lastLines(screen, 12)), nil)
			return nil, n.abandonStartAfterDone(ctx, created, piAgent, done, err)
		}
		select {
		case <-ctx.Done():
			return nil, n.abandonStartAfterDone(ctx, created, piAgent, done, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// noteWorkAgent records the session as Persona's, bound to its pane, so herdr resumes it the way it was started. An agy's
// mode is its row's permission_mode (AppMode, modes.go currentModes): the mode its flags started it in.
func (n *Node) noteWorkAgent(ctx context.Context, launch host.Launcher, pane, id, cwd, launcher, kind, model, effort, mode string, startTitle ...string) {
	title := ""
	if len(startTitle) > 0 {
		title = startTitle[0]
	}
	st := sessionState{Pane: pane, Launcher: launcher, Cwd: cwd, Model: model, ModelEffort: effort, AppMode: mode, StartTitle: title, StartedAt: time.Now().UTC()}
	if legs, ok := engineHistoryOf(ctx); ok {
		st.EngineHistory = legs
	}
	n.putAgentState(ctx, launch, id, st)
	n.bindPane(pane, id)
	n.namePersonaTab(ctx, pane, id) // the tab was marked before the session was known (personatab.go)
	n.holdResume(ctx, launch, pane, id, agentLaunch{Agent: kind, Launcher: launcher, Model: model, Effort: effort, Mode: mode, ID: id})
}

// sendToPi delivers text to a pi session through the extension that serves it. Refused, with nothing typed, when no
// extension does.
func (n *Node) sendToPi(ctx context.Context, id, text string) error {
	if _, _, ok := n.runtimes.rowOf(id); !ok {
		return refusal("pi_no_extension", piNoExtension+"。这次没有发送。", nil)
	}
	owner := n.runtimes.ownerOf(id)
	if owner == nil {
		return refusal("pi_no_extension", piNoExtension+"。这次没有发送。", nil)
	}
	params, _ := json.Marshal(map[string]any{"session_id": id, "text": text})
	_, err, _ := n.runtimeHandle(ctx, owner, "session.send", params)
	return err
}

// workAgentRegisterWait bounds how long a start waits for herdr to report the work agent in its pane. A slow Windows
// cold start still registers within it; when the agy runtime package is missing or the companion never comes up, the
// wait must end as a failed start instead of polling forever: the hub deadline does not cancel the node handler for
// session.start, so an unbounded loop pinned the RPC, held the reload active slot and blocked node drain, and left the
// task dispatching with no failed start for task_retry (#24107). A variable so tests shorten the bound.
var workAgentRegisterWait = 90 * time.Second

// waitWorkAgent waits until herdr reports an agent of herdrName in pane, and answers its session id (its own when it
// names one, else the pane's terminal row).
func (n *Node) waitWorkAgent(ctx context.Context, pane, herdrName string, exited *paneStartExit, welcome *agyWelcomeWatch) (string, host.Agent, error) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	registerDeadline := time.NewTimer(workAgentRegisterWait)
	defer registerDeadline.Stop()
	for {
		select {
		case <-ctx.Done():
			screen, _ := n.readPane(context.Background(), pane, "recent-unwrapped", 30)
			return "", host.Agent{}, fmt.Errorf("wait for %s: %w\n%s", herdrName, ctx.Err(), lastLines(screen, 12))
		case <-registerDeadline.C:
			screen, _ := n.readPane(context.Background(), pane, "recent-unwrapped", 30)
			detail := lastLines(screen, 12)
			if herdrName == agyAgent {
				// Post-dispatch registration timeout (#24107): the tab was opened and the start command typed, so this is
				// not the pre-dispatch agy_companion_offline refusal ("Nothing ran", node/starthost.go). The dedicated
				// agy_start_timeout code lets the hub word the failure accurately and render the bridge's deterministic
				// reason as last_error; the recent pane lines stay in the node message as the detail.
				reason := n.agyBridgeLastError()
				msg := i18n.T(i18n.Default, "rpc-errors."+proto.CodeAgyStartTimeout)
				if reason != "" {
					msg += "\n" + reason
				}
				if detail != "" {
					msg += "\n" + detail
				}
				data := map[string]any{}
				if reason != "" {
					data["last_error"] = reason
				}
				return "", host.Agent{}, refusal(proto.CodeAgyStartTimeout, msg, data)
			}
			return "", host.Agent{}, fmt.Errorf("wait for %s: timed out after %s waiting for the agent to register\n%s",
				herdrName, workAgentRegisterWait, detail)
		case <-ticker.C:
		}
		if herdrName == agyAgent {
			shown, _ := n.readPane(ctx, pane, "visible", 40)
			if err := n.checkAgyStartup(ctx, pane, shown, exited, welcome); err != nil {
				return "", host.Agent{}, err
			}
		}
		if err := n.refreshHosts(ctx); err != nil {
			continue
		}
		n.mu.Lock()
		var found host.Agent
		var id string
		for candidate, a := range n.agents {
			if a.PaneID == pane && a.Agent == herdrName {
				found, id = a, candidate
				break
			}
		}
		n.mu.Unlock()
		if id != "" {
			return id, found, nil
		}
	}
}

// abandonStartWait is how long each cleanup discovery window waits for herdr to report a slow-starting agent.
// It is a variable so tests can shorten the no-agent path.
var abandonStartWait = time.Second

func (n *Node) abandonStartAfterDone(ctx context.Context, created *host.Created, kind string, done func(), err error) error {
	if done != nil {
		done()
	}
	return n.abandonStart(ctx, created, kind, err)
}

// abandonStart gives a slow-starting agent a bounded chance to appear and quits its reported session through quitAgent,
// keeping the terminal for the user. A user-picked pane is left untouched because pane and kind do not prove which
// start owns its foreground process. Discovery failure or ambiguity never sends keys. After each quit, fresh discovery
// runs again so a pi that moved from its pane-derived fallback ID to its real session ID is not mistaken for an exit.
func (n *Node) abandonStart(ctx context.Context, created *host.Created, kind string, err error) error {
	if created == nil || adoptedPane(ctx) != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	pane := created.Pane.String()
	for {
		id, ambiguous, discoverErr := n.waitForAbandonedWorkAgent(cctx, pane, kind)
		if discoverErr != nil {
			log.Printf("abandon start in pane %s: discover %s: %v", pane, kind, discoverErr)
			return err
		}
		if ambiguous {
			log.Printf("abandon start in pane %s: more than one %s agent is reported; leaving them for the user", pane, kind)
			return err
		}
		if id == "" {
			return err
		}
		h := n.hosts.Get(host.ParsePane(pane).Kind)
		if h == nil {
			return err
		}
		stopped, quitErr := n.quitAgentRound(cctx, id, pane, h, true, nil)
		if quitErr != nil {
			log.Printf("abandon start in pane %s: quit %s: %v", pane, kind, quitErr)
			return err
		}
		if !stopped {
			// The agent is still present. Only another fresh discovery may authorize another Ctrl+C pair.
			continue
		}
	}
}

// waitForAbandonedWorkAgent polls fresh host snapshots for one unambiguous work agent in pane. A stale in-memory row
// is never used as proof: only a successful refresh lets reportedWorkAgent inspect n.agents.
func (n *Node) waitForAbandonedWorkAgent(ctx context.Context, pane, kind string) (id string, ambiguous bool, refreshErr error) {
	hostKind := host.ParsePane(pane).Kind
	h := n.hosts.Get(hostKind)
	if h == nil {
		return "", false, fmt.Errorf("host %s is unavailable", hostKind)
	}
	deadline := time.Now().Add(abandonStartWait)
	for {
		if err := n.refreshHosts(ctx, h); err != nil {
			refreshErr = err
		} else {
			refreshErr = nil
			if id, ambiguous = n.reportedWorkAgent(pane, kind); id != "" || ambiguous {
				return id, ambiguous, nil
			}
		}
		if time.Now().After(deadline) {
			return "", false, refreshErr
		}
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// reportedWorkAgent returns the only matching n.agents key. It first counts the raw rows from the latest answered
// host snapshot: duplicate Cursor/agy rows collapse into one n.agents entry, so checking only the merged map would hide
// an unsafe ambiguity. A stale in-memory row alone is never used as proof.
func (n *Node) reportedWorkAgent(pane, kind string) (id string, ambiguous bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	raw := 0
	for _, a := range n.hostAgents[host.ParsePane(pane).Kind] {
		if a.PaneID == pane && a.Agent == kind {
			raw++
		}
	}
	if raw > 1 {
		return "", true
	}
	if raw == 0 {
		return "", false
	}
	for candidate, a := range n.agents {
		if a.PaneID != pane || a.Agent != kind {
			continue
		}
		if id != "" {
			return "", true
		}
		id = candidate
	}
	return id, false
}

// paneMessage is the message content already decoded by the node's request dispatcher.
type paneMessage struct {
	Text   string
	Images []proto.Image
	Source *proto.MessageSource
}

// workAgentCalls serves a hub call for a Cursor or agy session herdr runs. A message goes through herdr's
// agent.prompt (never typed blind), and Persona interrupts by sending Esc through herdr. Agy reads the
// verified pane conversation when available, Cursor its linked one (cursor_pane.go). The pane's own calls
// (keys, screen, close) fall through to the node.
func (n *Node) workAgentCalls(ctx context.Context, method, id string, a host.Agent, params json.RawMessage, msg paneMessage) (any, error, bool) {
	if a.Agent == agyAgent {
		if res, err, handled := n.agyPaneCall(ctx, method, id, a.PaneID, params); handled {
			return res, err, true
		}
	}
	if a.Agent == cursorAgent { // its linked conversation's transcript (cursor_pane.go)
		if res, err, handled := n.cursorPaneCall(ctx, method, id, a, params); handled {
			return res, err, true
		}
	}
	switch method {
	case "session.items":
		notice := i18n.T(i18n.From(ctx), "node-cursor.pane_unread", i18n.Args{"agent": a.Agent})
		return map[string]any{"items": []proto.Item{{ID: a.Agent + "#0", Seq: 1, Role: "system", Kind: "notice", Text: notice,
			TS: time.Now().UTC()}}, "has_more": false, "history": a.Agent + "-pane:" + id, "to_seq": 1}, nil, true
	case "session.item", "session.image", "session.visualization":
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true // 404, not a gateway failure (#13470)
	case "session.watch", "session.unwatch":
		return okResult(nil), nil, true
	case "session.send":
		// After the check of a start's first message (workAgentFirst): a message typed meanwhile could meet the first
		// one typed again.
		unlock := n.execution().Writes().Take(id)
		defer unlock()
		var opts sendOpts
		_ = json.Unmarshal(params, &opts)
		if a.Agent == agyAgent && opts.ApplySwitch {
			_ = n.state.loaded(ctx)
			if ps := n.pendingSwitch(id); ps != nil && ps.Agent != "" {
				if handled, err := n.applyEngineSwitch(ctx, id, a.PaneID, agyAgent, *ps, msg.Text, msg.Images, opts); handled {
					return okResult(nil), err, true
				}
			}
		}
		rawText, imageCount := msg.Text, len(msg.Images)
		var queued bool
		sendFn := func() error {
			text := rawText
			if len(msg.Images) > 0 {
				paths, err := n.saveImages(msg.Images)
				if err != nil {
					return err
				}
				text = strings.TrimSpace(attachImages(text, paths))
			}
			if opts.Steer {
				if err := n.steerPane(ctx, id, a.PaneID, a.Agent); err != nil {
					return err
				}
			}
			typedAt := time.Now()
			var delivery *agySendWatch
			beforeQueued := -1
			var beforeScreen string
			if a.Agent == agyAgent {
				delivery = n.watchAgySend(id, a.PaneID, text, typedAt)
				if a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked || n.workSent.recent(a.PaneID, typedAt) {
					if screen, err := n.readPane(ctx, a.PaneID, "visible", 80); err == nil {
						beforeScreen = screen
						beforeQueued = len(nodekit.ParseAgyQueuedLines(screen))
					}
				}
			}
			if err := n.hostPrompt(ctx, a.PaneID, text); err != nil {
				if r := deliveryRefusal(err); r != nil {
					if (errors.Is(err, host.ErrDialogOpen) || errors.Is(err, host.ErrAgentBlocked)) && beforeScreen != "" && screen.Choosing(beforeScreen) {
						r = dialogRefusalOf(beforeScreen, false)
					}
					log.Printf("send %s: the host refused it, nothing typed: %v", id, err)
					return r
				}
				return fmt.Errorf("send: %w", err)
			}
			if a.Agent == agyAgent {
				var err error
				queued, err = n.confirmAgySend(ctx, id, a.PaneID, text, typedAt, delivery, beforeQueued)
				if err != nil {
					return err
				}
			}
			return nil
		}
		var err error
		if a.Agent == agyAgent && opts.ClientMsgID != "" && !isSyntheticSegmentMsgID(opts.ClientMsgID) {
			after := n.agyEchoBase(id, a.PaneID)
			err = n.sendWithEcho(id, opts.ClientMsgID, rawText, imageCount, after, msg.Source, nil, sendFn)
		} else {
			err = sendFn()
		}
		if err != nil {
			return nil, err, true
		}
		n.lostFirst.clear(id) // the message the start could not deliver went in now, or another one
		// Working until herdr shows the turn, so an interrupt right after the send stops it (worksent.go, #11437).
		n.workSent.mark(a.PaneID, time.Now())
		n.notifySessionsSoon()
		time.AfterFunc(workSentGrace+100*time.Millisecond, func() { n.notifySessionsSoon() })
		res := map[string]any{"ok": true}
		if queued {
			res["queued"] = true
		}
		return res, nil, true
	case "session.interrupt":
		return okResult(n.sendKeys(ctx, a.PaneID, "escape")), nil, true
	case "session.modes":
		if a.Agent == agyAgent {
			err := n.agyPaneModesCall(ctx, id, a, params)
			return okResult(err), err, true
		}
		// Cursor's mode, model and effort are fixed at start; left to the Claude Code path, shift+tab would be
		// pressed at a TUI that is not Claude Code's and fail as a 502. A launcher switch is taken before (node.go).
		return nil, refusal(proto.CodeModesUnsupported, i18n.T(i18n.Default, "rpc-errors.modes_unsupported"), nil), true
	default:
		return nil, nil, false
	}
}
